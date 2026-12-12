package admin_test

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/auth"
)

// probeRequest sends a JSON request and returns the decoded object response.
func probeRequest(t *testing.T, app *fiber.App, method, url, key, rawBody string, wantStatus int) map[string]any {
	t.Helper()
	req := httptest.NewRequest(method, url, strings.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()
	if resp.StatusCode != wantStatus {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s status = %d, want %d; body: %s", method, url, resp.StatusCode, wantStatus, body)
	}
	var got map[string]any
	decodeBody(t, resp.Body, &got)
	return got
}

func TestModelFunctionalProbe_CreateUpdateClear(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupModelTestApp(t, "file:TestModelFunctionalProbe?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")

	created := probeRequest(t, app, "POST", modelURL(), key,
		`{"name":"fp-api-model","provider":"openai","base_url":"https://api.openai.com/v1","functional_probe":false}`,
		fiber.StatusCreated)
	if created["functional_probe"] != false {
		t.Fatalf("create response functional_probe = %v, want false", created["functional_probe"])
	}
	id, _ := created["id"].(string)

	dbValue := func() *int64 {
		t.Helper()
		var v *int64
		row := database.SQL().QueryRowContext(context.Background(),
			"SELECT functional_probe FROM models WHERE id = ?", id)
		if err := row.Scan(&v); err != nil {
			t.Fatalf("scan functional_probe: %v", err)
		}
		return v
	}
	if v := dbValue(); v == nil || *v != 0 {
		t.Fatalf("after create DB functional_probe = %v, want 0", v)
	}

	resp := probeRequest(t, app, "PATCH", modelItemURL(id), key, `{"functional_probe": true}`, fiber.StatusOK)
	if resp["functional_probe"] != true {
		t.Errorf("response functional_probe = %v, want true", resp["functional_probe"])
	}
	if v := dbValue(); v == nil || *v != 1 {
		t.Errorf("DB functional_probe = %v, want 1", v)
	}

	probeRequest(t, app, "PATCH", modelItemURL(id), key, `{"max_context_tokens": 4096}`, fiber.StatusOK)
	if v := dbValue(); v == nil || *v != 1 {
		t.Errorf("absent key changed DB functional_probe to %v, want 1", v)
	}

	resp = probeRequest(t, app, "PATCH", modelItemURL(id), key, `{"functional_probe": null}`, fiber.StatusOK)
	if v, present := resp["functional_probe"]; present && v != nil {
		t.Errorf("response functional_probe = %v, want absent or null", v)
	}
	if v := dbValue(); v != nil {
		t.Errorf("DB functional_probe = %d, want NULL", *v)
	}
}

func TestDeploymentFunctionalProbe_CreateUpdateClear(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestAppWithEncKey(t, "file:TestDeploymentFunctionalProbe?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
	m := mustCreateModelForDeployment(t, database, "fp-api-dep-model")

	created := probeRequest(t, app, "POST", deploymentURL(m.ID), key,
		`{"name":"d1","provider":"openai","base_url":"https://api.openai.com/v1","weight":1,"functional_probe":true}`,
		fiber.StatusCreated)
	if created["functional_probe"] != true {
		t.Fatalf("create response functional_probe = %v, want true", created["functional_probe"])
	}
	id, _ := created["id"].(string)

	dbValue := func() *int64 {
		t.Helper()
		var v *int64
		row := database.SQL().QueryRowContext(context.Background(),
			"SELECT functional_probe FROM model_deployments WHERE id = ?", id)
		if err := row.Scan(&v); err != nil {
			t.Fatalf("scan functional_probe: %v", err)
		}
		return v
	}
	if v := dbValue(); v == nil || *v != 1 {
		t.Fatalf("after create DB functional_probe = %v, want 1", v)
	}

	resp := probeRequest(t, app, "PATCH", deploymentItemURL(m.ID, id), key, `{"functional_probe": false}`, fiber.StatusOK)
	if resp["functional_probe"] != false {
		t.Errorf("response functional_probe = %v, want false", resp["functional_probe"])
	}
	if v := dbValue(); v == nil || *v != 0 {
		t.Errorf("DB functional_probe = %v, want 0", v)
	}

	probeRequest(t, app, "PATCH", deploymentItemURL(m.ID, id), key, `{"weight": 2}`, fiber.StatusOK)
	if v := dbValue(); v == nil || *v != 0 {
		t.Errorf("absent key changed DB functional_probe to %v, want 0", v)
	}

	resp = probeRequest(t, app, "PATCH", deploymentItemURL(m.ID, id), key, `{"functional_probe": null}`, fiber.StatusOK)
	if v, present := resp["functional_probe"]; present && v != nil {
		t.Errorf("response functional_probe = %v, want absent or null", v)
	}
	if v := dbValue(); v != nil {
		t.Errorf("DB functional_probe = %d, want NULL", *v)
	}
}
