package admin_test

import (
	"context"
	"io"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/db"
)

// callNoLimit sends a JSON request without a time limit.
func callNoLimit(t *testing.T, app *fiber.App, method, url, key string, body any) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, url, bodyJSON(t, body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(raw)
}

func TestUpdateDeployment_PathChangeLeavesSiblingKeys(t *testing.T) {
	t.Parallel()

	const base = "https://api.example.com/v1"
	ctx := context.Background()
	env := newDestEnv(t)
	m, err := env.db.CreateModel(ctx, db.CreateModelParams{
		Name: "siblings", Provider: "openai", BaseURL: base, Strategy: ptr("round-robin"), Source: "api",
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	if _, err := env.db.UpdateModel(ctx, m.ID, db.UpdateModelParams{
		APIKeyEncrypted: sealKey(t, "model-key", "model:"+m.ID),
	}); err != nil {
		t.Fatalf("store model key: %v", err)
	}
	var ids []string
	for _, name := range []string{"changed", "sibling"} {
		d, err := env.db.CreateDeployment(ctx, db.CreateDeploymentParams{
			ModelID: m.ID, Name: name, Provider: "openai", BaseURL: base,
		})
		if err != nil {
			t.Fatalf("CreateDeployment: %v", err)
		}
		if _, err := env.db.UpdateDeployment(ctx, d.ID, db.UpdateDeploymentParams{
			APIKeyEncrypted: sealKey(t, name+"-key", "deployment:"+d.ID),
		}); err != nil {
			t.Fatalf("store deployment key: %v", err)
		}
		ids = append(ids, d.ID)
	}
	others := func() (db.Model, db.Deployment) {
		model, err := env.db.GetModel(ctx, m.ID)
		if err != nil {
			t.Fatalf("GetModel: %v", err)
		}
		sibling, err := env.db.GetDeployment(ctx, ids[1])
		if err != nil {
			t.Fatalf("GetDeployment: %v", err)
		}
		return *model, *sibling
	}
	modelBefore, siblingBefore := others()
	url := deploymentItemURL(m.ID, ids[0])

	steps := []struct {
		name  string
		patch map[string]any
		want  int
		key   string
	}{
		{"path without a key", map[string]any{"base_url": base + "/x"}, fiber.StatusBadRequest, "changed-key"},
		{"path with a new key", map[string]any{"base_url": base + "/x", "api_key": "new"}, fiber.StatusOK, "new"},
		{"path with an empty key", map[string]any{"base_url": base + "/y", "api_key": ""}, fiber.StatusOK, ""},
	}
	for _, step := range steps {
		status, body := callNoLimit(t, env.app, "PATCH", url, env.token, step.patch)
		if status != step.want {
			t.Fatalf("%s: status = %d, want %d; body: %s", step.name, status, step.want, body)
		}
		changed, err := env.db.GetDeployment(ctx, ids[0])
		if err != nil {
			t.Fatalf("GetDeployment: %v", err)
		}
		if got := storedState(t, *changed).key; got != step.key {
			t.Errorf("%s: key = %q, want %q", step.name, got, step.key)
		}
		model, sibling := others()
		if !reflect.DeepEqual(model, modelBefore) || !reflect.DeepEqual(sibling, siblingBefore) {
			t.Errorf("%s: model or sibling changed", step.name)
		}
	}
}

func TestUpstreamPathFields_RejectPathCharacters(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newDestEnv(t)
	const base = "https://res.openai.azure.com"
	// The stored values were accepted before the fields were checked.
	m, err := env.db.CreateModel(ctx, db.CreateModelParams{
		Name: "stored", Provider: "azure", BaseURL: base, AzureDeployment: "old/dep", Source: "api",
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	parent, err := env.db.CreateModel(ctx, db.CreateModelParams{Name: "parent", Strategy: ptr("round-robin"), Source: "api"})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	d, err := env.db.CreateDeployment(ctx, db.CreateDeploymentParams{
		ModelID: parent.ID, Name: "stored", Provider: "azure", BaseURL: base, AzureDeployment: "old/dep",
	})
	if err != nil {
		t.Fatalf("CreateDeployment: %v", err)
	}

	azure := func(extra map[string]any) map[string]any {
		body := map[string]any{"name": "new", "provider": "azure", "base_url": base, "azure_deployment": "dep"}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}
	endpoints := []struct {
		name, method, url string
		body              func(field, value string) map[string]any
	}{
		{"create model", "POST", "/api/v1/models",
			func(f, v string) map[string]any { return azure(map[string]any{f: v}) }},
		{"update model", "PATCH", modelItemURL(m.ID),
			func(f, v string) map[string]any { return map[string]any{f: v} }},
		{"create deployment", "POST", modelItemURL(parent.ID) + "/deployments",
			func(f, v string) map[string]any { return azure(map[string]any{f: v}) }},
		{"update deployment", "PATCH", deploymentItemURL(parent.ID, d.ID),
			func(f, v string) map[string]any { return map[string]any{f: v} }},
		{"test connection", "POST", "/api/v1/models/test-connection",
			func(f, v string) map[string]any { return azure(map[string]any{f: v}) }},
	}
	values := []struct{ field, value string }{
		{"azure_deployment", "a/b"},
		{"azure_deployment", `a\b`},
		{"azure_deployment", "a?b"},
		{"azure_deployment", "a#b"},
		{"azure_deployment", "a%2Fb"},
		{"azure_deployment", ".."},
		{"azure_deployment", "."},
		{"gcp_project", "."},
		{"gcp_location", "."},
		{"azure_deployment", "a\x00b"},
		{"gcp_project", "a\nb"},
		{"gcp_location", "a\x7fb"},
		{"gcp_project", "a/b"},
		{"gcp_location", "a/b"},
	}
	for _, e := range endpoints {
		for _, v := range values {
			status, body := callNoLimit(t, env.app, e.method, e.url, env.token, e.body(v.field, v.value))
			if status != fiber.StatusBadRequest || !strings.Contains(body, v.field+" must not contain") {
				t.Errorf("%s %s=%q: status = %d, body = %s", e.name, v.field, v.value, status, body)
			}
		}
	}

	// A request that does not send the field leaves the stored value alone.
	for url, patch := range map[string]map[string]any{
		modelItemURL(m.ID):                 {"name": "renamed"},
		deploymentItemURL(parent.ID, d.ID): {"name": "renamed"},
	} {
		if status, body := callNoLimit(t, env.app, "PATCH", url, env.token, patch); status != fiber.StatusOK {
			t.Errorf("rename %s: status = %d, body = %s", url, status, body)
		}
	}
}

func TestUpdateModel_RenameUpdatesFallbackOfOthers(t *testing.T) {
	t.Parallel()

	e := newDropParamsEnv(t)
	create := func(body map[string]any) string {
		body["provider"], body["base_url"] = "openai", "https://api.openai.com/v1"
		status, resp := callNoLimit(t, e.app, "POST", "/api/v1/models", e.key, body)
		if status != fiber.StatusCreated {
			t.Fatalf("create: status = %d, body = %s", status, resp)
		}
		m, err := e.db.GetModelByName(context.Background(), body["name"].(string))
		if err != nil {
			t.Fatalf("GetModelByName: %v", err)
		}
		return modelItemURL(m.ID)
	}
	target := create(map[string]any{"name": "target"})
	create(map[string]any{"name": "main", "fallback_model_name": "target"})

	steps := []struct {
		name, method, url string
		body              any
		want              string
	}{
		{"rename", "PATCH", target, map[string]any{"name": "renamed"}, "renamed"},
		{"deactivate", "PATCH", target + "/deactivate", nil, ""},
		{"activate", "PATCH", target + "/activate", nil, "renamed"},
		{"delete", "DELETE", target, nil, ""},
	}
	for _, step := range steps {
		status, resp := callNoLimit(t, e.app, step.method, step.url, e.key, step.body)
		if status >= 300 {
			t.Fatalf("%s: status = %d, body = %s", step.name, status, resp)
		}
		main, ok := e.reg.Entry("main")
		if !ok {
			t.Fatalf("%s: main is gone", step.name)
		}
		if main.FallbackModelName != step.want {
			t.Errorf("%s: fallback = %q, want %q", step.name, main.FallbackModelName, step.want)
		}
	}
}
