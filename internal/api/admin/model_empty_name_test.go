package admin_test

import (
	"net/http"
	"strings"
	"testing"
)

// Create and update refuse an empty name and a name of only spaces alike, for
// models and deployments. A PATCH without a name leaves it unchanged.
func TestModelAndDeploymentNameMustNotBeEmpty(t *testing.T) {
	t.Parallel()

	app, _, keyCache := setupModelTestApp(t, "file:model_empty_name?mode=memory&cache=private")
	key := addTestKey(t, keyCache, "system_admin", "")
	create := func(path, body string) string {
		t.Helper()
		status, raw := patCall(t, app, http.MethodPost, path, key, body)
		if status != http.StatusCreated {
			t.Fatalf("create %s: status %d: %s", path, status, raw)
		}
		var out map[string]any
		decodeBody(t, strings.NewReader(raw), &out)
		return out["id"].(string)
	}
	modelID := create("/api/v1/models", `{"name":"lb-model","strategy":"round-robin"}`)
	deployments := "/api/v1/models/" + modelID + "/deployments"
	depID := create(deployments, `{"name":"dep-a","provider":"vllm","base_url":"http://127.0.0.1:1/v1"}`)

	for _, blank := range []string{`""`, `"   "`, `"\t\n"`} {
		for _, call := range []struct{ method, path, body string }{
			{http.MethodPost, "/api/v1/models", `{"name":` + blank + `,"provider":"vllm","base_url":"http://127.0.0.1:1/v1"}`},
			{http.MethodPatch, "/api/v1/models/" + modelID, `{"name":` + blank + `}`},
			{http.MethodPost, deployments, `{"name":` + blank + `,"provider":"vllm","base_url":"http://127.0.0.1:1/v1"}`},
			{http.MethodPatch, deployments + "/" + depID, `{"name":` + blank + `}`},
		} {
			status, raw := patCall(t, app, call.method, call.path, key, call.body)
			if status != http.StatusBadRequest || !strings.Contains(raw, "name is required") {
				t.Errorf("%s %s %s: status %d, body %s", call.method, call.path, blank, status, raw)
			}
		}
	}

	for path, name := range map[string]string{
		"/api/v1/models/" + modelID: "lb-model",
		deployments + "/" + depID:   "dep-a",
	} {
		status, raw := patCall(t, app, http.MethodPatch, path, key, `{"weight":2}`)
		if status != http.StatusOK || !strings.Contains(raw, `"name":"`+name+`"`) {
			t.Errorf("PATCH %s without name: status %d, body %s", path, status, raw)
		}
	}
}
