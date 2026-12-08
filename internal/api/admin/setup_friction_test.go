package admin_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
)

func TestSearchPricingCatalog(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:catalog_search?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Acme", "acme-catalog-search")
	orgAdmin := addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID)
	member := addTestKey(t, keyCache, auth.RoleMember, org.ID)

	status, body := pricingGet(t, app, orgAdmin, "/api/v1/pricing/catalog/models?provider=anthropic&q=CLAUDE&limit=3")
	if status != http.StatusOK {
		t.Fatalf("status = %d, body %v", status, body)
	}
	data, _ := body["data"].([]any)
	if len(data) == 0 || len(data) > 3 {
		t.Fatalf("data = %v, want 1 to 3 entries", data)
	}
	var lastDate string
	for i, raw := range data {
		m := raw.(map[string]any)
		id, _ := m["model_id"].(string)
		if !strings.Contains(strings.ToLower(id), "claude") {
			t.Errorf("model %q does not match q", id)
		}
		if m["type"] != "chat" {
			t.Errorf("type = %v, want chat", m["type"])
		}
		date, _ := m["release_date"].(string)
		if i > 0 && date != "" && lastDate != "" && date > lastDate {
			t.Errorf("not newest first: %q after %q", date, lastDate)
		}
		lastDate = date
		for _, k := range []string{"canonical_id", "input_price_per_1m", "output_price_per_1m", "cached_input_price_per_1m", "cache_write_price_per_1m"} {
			if _, ok := m[k]; !ok {
				t.Errorf("missing field %s in %v", k, m)
			}
		}
	}
	if body["source"] == "" || body["snapshot_date"] == "" {
		t.Errorf("source or snapshot_date missing: %v", body)
	}

	status, body = pricingGet(t, app, orgAdmin, "/api/v1/pricing/catalog/models?provider=openai&type=embedding")
	if status != http.StatusOK {
		t.Fatalf("embedding status = %d", status)
	}
	for _, raw := range body["data"].([]any) {
		if raw.(map[string]any)["type"] != "embedding" {
			t.Errorf("non embedding entry: %v", raw)
		}
	}

	status, body = pricingGet(t, app, orgAdmin, "/api/v1/pricing/catalog/models?provider=openai&q=zzzz-no-such-model")
	if status != http.StatusOK {
		t.Fatalf("no match status = %d", status)
	}
	if d, ok := body["data"].([]any); !ok || len(d) != 0 {
		t.Errorf("no match data = %v, want empty array", body["data"])
	}

	if status, _ := pricingGet(t, app, member, "/api/v1/pricing/catalog/models?provider=openai"); status != http.StatusForbidden {
		t.Errorf("member status = %d, want 403", status)
	}
	if status, _ := pricingGet(t, app, "", "/api/v1/pricing/catalog/models?provider=openai"); status != http.StatusUnauthorized {
		t.Errorf("anonymous status = %d, want 401", status)
	}

	bad := map[string]string{
		"provider_required": "/api/v1/pricing/catalog/models",
		"invalid_provider":  "/api/v1/pricing/catalog/models?provider=vllm",
		"invalid_type":      "/api/v1/pricing/catalog/models?provider=openai&type=Chat!",
		"invalid_limit":     "/api/v1/pricing/catalog/models?provider=openai&limit=501",
		"invalid_query":     "/api/v1/pricing/catalog/models?provider=openai&q=" + strings.Repeat("a", 129),
	}
	for code, path := range bad {
		status, body := pricingGet(t, app, orgAdmin, path)
		if status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", code, status)
			continue
		}
		errObj, _ := body["error"].(map[string]any)
		if errObj["code"] != code {
			t.Errorf("%s: error = %v", code, body["error"])
		}
	}
	if status, _ := pricingGet(t, app, orgAdmin, "/api/v1/pricing/catalog/models?provider=openai&limit=0"); status != http.StatusBadRequest {
		t.Errorf("limit=0 status = %d, want 400", status)
	}
}

func TestTestConnection_ReturnsSortedModelIDs(t *testing.T) {
	t.Parallel()

	var payload strings.Builder
	payload.WriteString(`{"data":[{"id":"zeta"},{"id":"alpha"},{"id":"alpha"},{"id":""}`)
	// More than 64 KB and more than 500 ids.
	for i := 0; i < 1500; i++ {
		fmt.Fprintf(&payload, `,{"id":"model-%04d-%s"}`, i, strings.Repeat("x", 40))
	}
	payload.WriteString(`]}`)
	if payload.Len() < 64*1024 {
		t.Fatalf("payload is only %d bytes", payload.Len())
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload.String()))
	}))
	t.Cleanup(upstream.Close)

	app, _, keyCache := setupModelTestApp(t, "file:TestTestConnection_ModelIDs?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
	status, raw := patCall(t, app, "POST", modelTestConnectionURL(), key,
		fmt.Sprintf(`{"provider":"openai","base_url":%q}`, upstream.URL))
	if status != http.StatusOK {
		t.Fatalf("status = %d, body %s", status, raw)
	}
	var got struct {
		Success bool     `json:"success"`
		Models  []string `json:"models"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Success {
		t.Fatalf("success = false: %s", raw)
	}
	if len(got.Models) != 500 {
		t.Fatalf("models = %d entries, want 500", len(got.Models))
	}
	if got.Models[0] != "alpha" {
		t.Errorf("first model = %q, want alpha (sorted, deduplicated)", got.Models[0])
	}
	for i := 1; i < len(got.Models); i++ {
		if got.Models[i-1] >= got.Models[i] {
			t.Fatalf("models not strictly sorted at %d: %q, %q", i, got.Models[i-1], got.Models[i])
		}
	}
}

func TestCreateUser_EchoesMembership(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:create_user_echo?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Acme", "acme-user-echo")
	orgAdmin := addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID)

	status, raw := patCall(t, app, "POST", "/api/v1/users", orgAdmin,
		fmt.Sprintf(`{"email":"echo@example.com","display_name":"Echo","password":"correct-horse","org_id":%q,"role":"team_admin"}`, org.ID))
	if status != http.StatusCreated {
		t.Fatalf("status = %d, body %s", status, raw)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got["org_id"] != org.ID || got["org_role"] != "team_admin" {
		t.Errorf("org_id/org_role = %v/%v, want %s/team_admin", got["org_id"], got["org_role"], org.ID)
	}
	if got["email"] != "echo@example.com" || got["id"] == "" {
		t.Errorf("user fields missing: %v", got)
	}
	created, _ := got["created_at"].(string)
	if len(created) != len("2006-01-02T15:04:05Z") || !strings.HasSuffix(created, "Z") || created[10] != 'T' {
		t.Errorf("created_at = %q, want RFC 3339 UTC", created)
	}
}

func TestAvailableModels_ExamplesForPatterns(t *testing.T) {
	t.Parallel()
	env := newDropParamsEnv(t)
	for _, m := range []string{
		`{"name":"claude-*","match_prefix":true,"provider":"anthropic","base_url":"https://api.anthropic.com"}`,
		`{"name":"local-*","match_prefix":true,"provider":"vllm","base_url":"http://localhost:8000"}`,
	} {
		if status, body := patCallEnv(env, "POST", "/api/v1/models", m); status != 201 {
			t.Fatalf("create: %d %s", status, body)
		}
	}
	status, body := patCallEnv(env, "GET", "/api/v1/me/available-models", "")
	if status != 200 {
		t.Fatalf("status %d %s", status, body)
	}
	var out struct {
		Models []struct {
			Name     string   `json:"name"`
			Pattern  bool     `json:"pattern"`
			Examples []string `json:"examples"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, m := range out.Models {
		seen[m.Name] = len(m.Examples)
		if m.Name == "claude-*" {
			if !m.Pattern {
				t.Error("claude-* is not flagged as pattern")
			}
			for _, id := range m.Examples {
				if !strings.HasPrefix(id, "claude-") {
					t.Errorf("example %q does not match the pattern", id)
				}
			}
		}
	}
	if seen["claude-*"] == 0 {
		t.Error("claude-* has no examples from the catalog")
	}
	if n, ok := seen["local-*"]; !ok || n != 0 {
		t.Errorf("local-* examples = %d (listed %v), want 0", n, ok)
	}
	if strings.Contains(body, `"examples":null`) {
		t.Errorf("examples must be omitted when empty: %s", body)
	}
}
