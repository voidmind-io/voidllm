package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

const createKey = "sk-upstream-0123456789"

// createParent stores a load balanced model without a key and returns its ID.
func createParent(t *testing.T, env *destEnv, name string) string {
	t.Helper()
	m, err := env.db.CreateModel(context.Background(), db.CreateModelParams{
		Name: name, Strategy: ptr("round-robin"), Source: "api",
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	return m.ID
}

func createBody(name, key string) map[string]any {
	body := map[string]any{"name": name, "provider": "openai", "base_url": "https://api.example.com/v1"}
	if key != "" {
		body["api_key"] = key
	}
	return body
}

// TestCreate_WithKeyIsAtomic checks that a create request whose key cannot be
// encrypted or stored leaves no row, so that it can simply be repeated.
func TestCreate_WithKeyIsAtomic(t *testing.T) {
	t.Parallel()

	// The triggers reject a key however it is written, by insert or by update.
	breakStore := func(t *testing.T, env *destEnv, table string) func() {
		t.Helper()
		for name, event := range map[string]string{"reject_insert": "INSERT", "reject_update": "UPDATE"} {
			if _, err := env.db.SQL().Exec("CREATE TRIGGER " + name + " BEFORE " + event + " ON " + table +
				" WHEN NEW.api_key_encrypted IS NOT NULL BEGIN SELECT RAISE(ABORT, 'disk full'); END"); err != nil {
				t.Fatalf("create trigger: %v", err)
			}
		}
		return func() {
			for _, name := range []string{"reject_insert", "reject_update"} {
				if _, err := env.db.SQL().Exec("DROP TRIGGER " + name); err != nil {
					t.Fatalf("drop trigger: %v", err)
				}
			}
		}
	}
	breakEncryption := func(_ *testing.T, env *destEnv, _ string) func() {
		good := env.handler.EncryptionKey
		env.handler.EncryptionKey = []byte("short")
		return func() { env.handler.EncryptionKey = good }
	}

	failures := []struct {
		name  string
		apply func(t *testing.T, env *destEnv, table string) (restore func())
	}{
		{"store", breakStore},
		{"encryption", breakEncryption},
	}
	for _, failure := range failures {
		t.Run("model "+failure.name, func(t *testing.T) {
			t.Parallel()
			env := newDestEnv(t)
			restore := failure.apply(t, env, "models")

			status, body := doJSONBody(t, env.app, "POST", "/api/v1/models", env.token, createBody("atomic", createKey))
			if status != fiber.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body: %s", status, body)
			}
			if _, err := env.db.GetModelByName(context.Background(), "atomic"); !errors.Is(err, db.ErrNotFound) {
				t.Fatalf("model left behind: err = %v", err)
			}

			restore()
			status, body = doJSONBody(t, env.app, "POST", "/api/v1/models", env.token, createBody("atomic", createKey))
			if status != fiber.StatusCreated {
				t.Fatalf("retry status = %d, want 201; body: %s", status, body)
			}
		})
		t.Run("deployment "+failure.name, func(t *testing.T) {
			t.Parallel()
			env := newDestEnv(t)
			modelID := createParent(t, env, "parent")
			url := modelItemURL(modelID) + "/deployments"
			restore := failure.apply(t, env, "model_deployments")

			status, body := doJSONBody(t, env.app, "POST", url, env.token, createBody("atomic", createKey))
			if status != fiber.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body: %s", status, body)
			}
			if deps, err := env.db.ListDeployments(context.Background(), modelID); err != nil || len(deps) != 0 {
				t.Fatalf("deployments = %d, err = %v, want none", len(deps), err)
			}

			restore()
			status, body = doJSONBody(t, env.app, "POST", url, env.token, createBody("atomic", createKey))
			if status != fiber.StatusCreated {
				t.Fatalf("retry status = %d, want 201; body: %s", status, body)
			}
		})
	}
}

// keyFlags collects the has_api_key value of every model and deployment object
// in a response body, by name. It fails on a missing flag.
func keyFlags(t *testing.T, body []byte) map[string]bool {
	t.Helper()
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	flags := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch node := v.(type) {
		case []any:
			for _, item := range node {
				walk(item)
			}
		case map[string]any:
			if name, ok := node["name"].(string); ok {
				flag, ok := node["has_api_key"].(bool)
				if !ok {
					t.Fatalf("%s: no boolean has_api_key in %s", name, body)
				}
				flags[name] = flag
			}
			walk(node["data"])
			walk(node["deployments"])
		}
	}
	walk(doc)
	return flags
}

func TestModelResponses_HasAPIKey(t *testing.T) {
	t.Parallel()

	env := newDestEnv(t)
	ctx := context.Background()

	// call performs a request, checks that the response carries no key
	// material and compares the flags of the objects it contains.
	call := func(method, url string, body any, wantStatus int, want map[string]bool) []byte {
		t.Helper()
		status, resp := doJSONBody(t, env.app, method, url, env.token, body)
		if status != wantStatus {
			t.Fatalf("%s %s: status = %d, want %d; body: %s", method, url, status, wantStatus, resp)
		}
		banned := []string{"sk-upstream", "0123456789", `"api_key"`, "api_key_encrypted"}
		models, err := env.db.ListModels(ctx, "", 100, true)
		if err != nil {
			t.Fatalf("ListModels: %v", err)
		}
		for _, m := range models {
			if m.APIKeyEncrypted != nil {
				banned = append(banned, *m.APIKeyEncrypted)
			}
			deps, err := env.db.ListDeployments(ctx, m.ID)
			if err != nil {
				t.Fatalf("ListDeployments: %v", err)
			}
			for _, d := range deps {
				if d.APIKeyEncrypted != nil {
					banned = append(banned, *d.APIKeyEncrypted)
				}
			}
		}
		for _, s := range banned {
			if strings.Contains(string(resp), s) {
				t.Errorf("%s %s: response contains key material: %s", method, url, resp)
			}
		}
		got := keyFlags(t, resp)
		for name, flag := range want {
			if v, ok := got[name]; !ok || v != flag {
				t.Errorf("%s %s: has_api_key of %q = %v (present %v), want %v", method, url, name, v, ok, flag)
			}
		}
		return resp
	}
	id := func(body []byte) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out.ID
	}

	with := modelItemURL(id(call("POST", "/api/v1/models", createBody("with", createKey),
		fiber.StatusCreated, map[string]bool{"with": true})))
	call("POST", "/api/v1/models", createBody("without", ""), fiber.StatusCreated, map[string]bool{"without": false})
	deps := with + "/deployments"
	dep := deps + "/" + id(call("POST", deps, createBody("dep-with", createKey),
		fiber.StatusCreated, map[string]bool{"dep-with": true}))
	call("POST", deps, createBody("dep-without", ""), fiber.StatusCreated, map[string]bool{"dep-without": false})

	all := map[string]bool{"with": true, "without": false, "dep-with": true, "dep-without": false}
	depFlags := map[string]bool{"dep-with": true, "dep-without": false}
	call("GET", "/api/v1/models", nil, fiber.StatusOK, all)
	call("GET", with, nil, fiber.StatusOK, map[string]bool{"with": true, "dep-with": true, "dep-without": false})
	call("GET", deps, nil, fiber.StatusOK, depFlags)
	call("PATCH", with+"/deactivate", nil, fiber.StatusOK, map[string]bool{"with": true})
	call("PATCH", with+"/activate", nil, fiber.StatusOK, map[string]bool{"with": true})

	// The keys were stored with their rows and load into the registry.
	registry, err := proxy.NewRegistry(nil)
	if err != nil {
		t.Fatalf("proxy.NewRegistry: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := proxy.LoadDBModels(ctx, env.db, testEncryptionKey, registry, log, true); err != nil {
		t.Fatalf("LoadDBModels: %v", err)
	}
	loaded, err := registry.Resolve("with")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	keys := map[string]string{"with": loaded.APIKey}
	for _, d := range loaded.Deployments {
		keys[d.Name] = d.APIKey
	}
	for name, want := range map[string]string{"with": createKey, "dep-with": createKey, "dep-without": ""} {
		if keys[name] != want {
			t.Errorf("loaded key of %q is wrong", name)
		}
	}

	call("PATCH", with, map[string]any{"api_key": ""}, fiber.StatusOK, map[string]bool{"with": false})
	call("PATCH", with, map[string]any{"api_key": createKey}, fiber.StatusOK, map[string]bool{"with": true})
	call("PATCH", dep, map[string]any{"api_key": ""}, fiber.StatusOK, map[string]bool{"dep-with": false})
	call("PATCH", dep, map[string]any{"api_key": createKey}, fiber.StatusOK, map[string]bool{"dep-with": true})
}

// TestLoadDBModels_KeyStoredByUpdate covers rows whose key was written after
// the insert, as earlier versions did: the binding to the row ID is the same.
func TestLoadDBModels_KeyStoredByUpdate(t *testing.T) {
	t.Parallel()

	env := newDestEnv(t)
	destTargets[0].create(t, env, "earlier", destRow{provider: "openai", baseURL: "https://a.example.com", key: createKey})

	registry, err := proxy.NewRegistry(nil)
	if err != nil {
		t.Fatalf("proxy.NewRegistry: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := proxy.LoadDBModels(context.Background(), env.db, testEncryptionKey, registry, log, true); err != nil {
		t.Fatalf("LoadDBModels: %v", err)
	}
	loaded, err := registry.Resolve("earlier")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if loaded.APIKey != createKey {
		t.Error("loaded key is wrong")
	}
}

// TestUpdate_UpstreamKeyLegacyBaseURL covers stored base URLs without a scheme.
func TestUpdate_UpstreamKeyLegacyBaseURL(t *testing.T) {
	t.Parallel()

	const legacy, fixed = "api.example.com/v1", "https://api.example.com/v1"
	row := destRow{provider: "openai", baseURL: legacy, key: "old"}

	for i, target := range destTargets {
		t.Run(target.name, func(t *testing.T) {
			t.Parallel()
			env := newDestEnv(t)
			url, read := target.create(t, env, "legacy", row)

			status, body := doJSONBody(t, env.app, "PATCH", url, env.token, map[string]any{"base_url": fixed})
			if status != fiber.StatusBadRequest || !strings.Contains(string(body), `"api_key_required"`) {
				t.Fatalf("adding a scheme: status = %d, body = %s, want 400 api_key_required", status, body)
			}
			if got := storedState(t, read()); got != row {
				t.Fatalf("stored = %+v, want %+v", got, row)
			}

			// A model accepts the stored value again; a deployment validates
			// the scheme of the merged base url on every update.
			wantUnchanged := fiber.StatusOK
			if i == 1 {
				wantUnchanged = fiber.StatusBadRequest
			}
			status, body = doJSONBody(t, env.app, "PATCH", url, env.token, map[string]any{"name": "legacy-renamed"})
			if status != wantUnchanged {
				t.Fatalf("rename: status = %d, want %d; body: %s", status, wantUnchanged, body)
			}
			if got := storedState(t, read()); got != row {
				t.Fatalf("stored = %+v, want %+v", got, row)
			}

			status, body = doJSONBody(t, env.app, "PATCH", url, env.token,
				map[string]any{"base_url": fixed, "api_key": "new"})
			if status != fiber.StatusOK {
				t.Fatalf("scheme and key: status = %d, want 200; body: %s", status, body)
			}
			want := destRow{provider: "openai", baseURL: fixed, key: "new"}
			if got := storedState(t, read()); got != want {
				t.Fatalf("stored = %+v, want %+v", got, want)
			}
		})
	}
}
