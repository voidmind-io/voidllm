package admin_test

import (
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/pricing"
)

func catalogIDs(body map[string]any) []string {
	var out []string
	data, _ := body["data"].([]any)
	for _, raw := range data {
		id, _ := raw.(map[string]any)["model_id"].(string)
		out = append(out, id)
	}
	return out
}

// TestSearchPricingCatalog_Matrix compares the endpoint with the embedded
// catalog for every provider filter combination.
func TestSearchPricingCatalog_Matrix(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:catalog_search_matrix?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Acme", "acme-catalog-matrix")
	orgAdmin := addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID)
	cat, err := pricing.Embedded()
	if err != nil {
		t.Fatal(err)
	}

	expected := func(provider, q, kind string, limit int) []string {
		var out []string
		for _, l := range cat.Listings(provider) {
			if len(out) >= limit {
				break
			}
			if q = strings.TrimSpace(q); q != "" && !strings.Contains(strings.ToLower(l.ModelID), strings.ToLower(q)) {
				continue
			}
			if kind != "" && l.Entry.Kind() != kind {
				continue
			}
			out = append(out, l.ModelID)
		}
		return out
	}

	tests := []struct {
		name     string
		provider string
		q        string
		kind     string
		limit    string
		wantLen  int // limit used for the expectation
	}{
		{"default limit", "openai", "", "", "", 50},
		{"limit 1 lower bound", "openai", "", "", "1", 1},
		{"limit 500 upper bound", "openai", "", "", "500", 500},
		{"q lowercase", "anthropic", "claude", "", "500", 500},
		{"q uppercase", "anthropic", "CLAUDE", "", "500", 500},
		{"q mixed case", "anthropic", "ClAuDe", "", "500", 500},
		{"q is trimmed", "anthropic", "  claude ", "", "500", 500},
		{"q substring in the middle", "openai", "mini", "", "500", 500},
		{"type chat", "openai", "", "chat", "500", 500},
		{"type embedding", "openai", "", "embedding", "500", 500},
		{"type and q", "openai", "gpt", "chat", "500", 500},
		{"vertex", "vertex", "gemini", "", "500", 500},
		{"unknown type is empty not an error", "openai", "", "nonexistenttype", "", 50},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := url.Values{"provider": {tc.provider}}
			if tc.q != "" {
				v.Set("q", tc.q)
			}
			if tc.kind != "" {
				v.Set("type", tc.kind)
			}
			if tc.limit != "" {
				v.Set("limit", tc.limit)
			}
			status, body := pricingGet(t, app, orgAdmin, "/api/v1/pricing/catalog/models?"+v.Encode())
			if status != http.StatusOK {
				t.Fatalf("status = %d, body %v", status, body)
			}
			want := expected(tc.provider, tc.q, tc.kind, tc.wantLen)
			got := catalogIDs(body)
			if len(want) == 0 && len(got) == 0 {
				return
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("ids = %v\nwant %v", got, want)
			}
			if tc.limit != "" {
				n, _ := strconv.Atoi(tc.limit)
				if len(got) > n {
					t.Errorf("%d results exceed limit %d", len(got), n)
				}
			}
		})
	}
}

func TestSearchPricingCatalog_SortOrderAndTypes(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:catalog_search_sort?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Acme", "acme-catalog-sort")
	orgAdmin := addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID)

	for _, provider := range []string{"openai", "anthropic", "gemini", "mistral"} {
		status, body := pricingGet(t, app, orgAdmin, "/api/v1/pricing/catalog/models?limit=500&provider="+provider)
		if status != http.StatusOK {
			t.Fatalf("%s: status = %d", provider, status)
		}
		data, _ := body["data"].([]any)
		if len(data) == 0 {
			t.Fatalf("%s: no models", provider)
		}
		sawUndated := false
		var prev map[string]any
		for _, raw := range data {
			m := raw.(map[string]any)
			date, _ := m["release_date"].(string)
			if date == "" {
				sawUndated = true
			} else if sawUndated {
				t.Errorf("%s: dated model %v after an undated one", provider, m["model_id"])
			}
			if prev != nil {
				pd, _ := prev["release_date"].(string)
				switch {
				case pd != "" && date != "" && date > pd:
					t.Errorf("%s: %v (%s) listed after %v (%s)", provider, m["model_id"], date, prev["model_id"], pd)
				case pd == date && m["model_id"].(string) < prev["model_id"].(string):
					t.Errorf("%s: ties not ordered by id: %v after %v", provider, m["model_id"], prev["model_id"])
				}
			}
			if typ, _ := m["type"].(string); typ == "" {
				t.Errorf("%s: %v has no type", provider, m["model_id"])
			}
			prev = m
		}
	}
}

func TestSearchPricingCatalog_ValidationAndRBAC(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:catalog_search_validation?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Acme", "acme-catalog-validation")
	keys := map[string]string{
		"system_admin": addTestKey(t, keyCache, auth.RoleSystemAdmin, ""),
		"org_admin":    addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID),
		"team_admin":   addTestKey(t, keyCache, auth.RoleTeamAdmin, org.ID),
		"member":       addTestKey(t, keyCache, auth.RoleMember, org.ID),
		"none":         "",
	}
	wantStatus := map[string]int{
		"system_admin": 200, "org_admin": 200, "team_admin": http.StatusForbidden, "member": http.StatusForbidden, "none": http.StatusUnauthorized,
	}
	for role, key := range keys {
		if status, _ := pricingGet(t, app, key, "/api/v1/pricing/catalog/models?provider=openai"); status != wantStatus[role] {
			t.Errorf("%s: status = %d, want %d", role, status, wantStatus[role])
		}
	}

	tests := []struct {
		name     string
		query    string
		wantCode string
	}{
		{"missing provider", "", "provider_required"},
		{"empty provider", "provider=", "provider_required"},
		{"self-hosted provider", "provider=vllm", "invalid_provider"},
		{"unknown provider", "provider=nope", "invalid_provider"},
		{"provider is case sensitive", "provider=OpenAI", "invalid_provider"},
		{"uppercase type", "provider=openai&type=Chat", "invalid_type"},
		{"punctuation in type", "provider=openai&type=chat!", "invalid_type"},
		{"type too long", "provider=openai&type=" + strings.Repeat("a", 33), "invalid_type"},
		{"limit zero", "provider=openai&limit=0", "invalid_limit"},
		{"limit negative", "provider=openai&limit=-1", "invalid_limit"},
		{"limit above max", "provider=openai&limit=501", "invalid_limit"},
		{"limit not a number", "provider=openai&limit=many", "invalid_limit"},
		{"q too long", "provider=openai&q=" + strings.Repeat("a", 129), "invalid_query"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, body := pricingGet(t, app, keys["org_admin"], "/api/v1/pricing/catalog/models?"+tc.query)
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", status)
			}
			errObj, _ := body["error"].(map[string]any)
			if errObj["code"] != tc.wantCode {
				t.Errorf("code = %v, want %s", errObj["code"], tc.wantCode)
			}
			if msg, _ := errObj["message"].(string); msg == "" {
				t.Error("empty error message")
			}
		})
	}

	// A q of exactly the maximum length is accepted.
	if status, _ := pricingGet(t, app, keys["org_admin"], "/api/v1/pricing/catalog/models?provider=openai&q="+strings.Repeat("a", 128)); status != 200 {
		t.Errorf("q of 128 characters: status = %d, want 200", status)
	}
}
