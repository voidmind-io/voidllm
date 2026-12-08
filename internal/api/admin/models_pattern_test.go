package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// mustCreateModelRow inserts a model row with a default base URL.
func mustCreateModelRow(t *testing.T, database *db.DB, p db.CreateModelParams) *db.Model {
	t.Helper()
	if p.BaseURL == "" {
		p.BaseURL = "https://example.invalid/v1"
	}
	m, err := database.CreateModel(context.Background(), p)
	if err != nil {
		t.Fatalf("CreateModel %s: %v", p.Name, err)
	}
	return m
}

// patCall sends an authenticated JSON request and returns the status and body.
func patCall(t *testing.T, app *fiber.App, method, url, key, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(b)
}

func TestModelPattern_CreateValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		body       string
		wantStatus int
		wantIn     string
	}{
		{"valid pattern", `{"name":"claude-*","match_prefix":true,"provider":"anthropic","base_url":"https://api.anthropic.com","probe_model":"claude-haiku-4-5"}`, 201, `"is_pattern":true`},
		{"valid catch-all", `{"name":"*","match_prefix":true,"provider":"openai","base_url":"https://api.openai.com/v1"}`, 201, `"is_pattern":true`},
		{"exact entry is not a pattern", `{"name":"gpt-4o","provider":"openai","base_url":"https://api.openai.com/v1"}`, 201, `"is_pattern":false`},
		{"wildcard in the middle", `{"name":"cl*ude","provider":"anthropic","base_url":"https://api.anthropic.com"}`, 400, "match_prefix"},
		{"double wildcard", `{"name":"claude-**","match_prefix":true,"provider":"anthropic","base_url":"https://api.anthropic.com"}`, 400, "single"},
		{"bedrock rejected", `{"name":"claude-*","match_prefix":true,"provider":"bedrock","region":"eu-central-1","bedrock_model_id":"eu.anthropic.claude-sonnet-4-5-20250929-v1:0"}`, 400, "cannot back a pattern"},
		{"azure rejected", `{"name":"gpt-*","match_prefix":true,"provider":"azure","base_url":"https://x.openai.azure.com","azure_deployment":"d"}`, 400, "cannot back a pattern"},
		{"aliases rejected", `{"name":"claude-*","match_prefix":true,"provider":"anthropic","base_url":"https://api.anthropic.com","aliases":["claude"]}`, 400, "aliases"},
		{"probe model must match", `{"name":"claude-*","match_prefix":true,"provider":"anthropic","base_url":"https://api.anthropic.com","probe_model":"gpt-4o"}`, 400, "probe_model"},
		{"probe model on exact entry", `{"name":"claude-x","provider":"anthropic","base_url":"https://api.anthropic.com","probe_model":"claude-x"}`, 400, "probe_model"},
		{"alias with wildcard", `{"name":"plain","provider":"openai","base_url":"https://api.openai.com/v1","aliases":["a*"]}`, 400, "alias"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, _, keyCache := setupModelTestApp(t, fmt.Sprintf("file:modelpat_create_%s?mode=memory&cache=private", strings.ReplaceAll(tc.name, " ", "_")))
			key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
			status, body := patCall(t, app, "POST", modelURL(), key, tc.body)
			if status != tc.wantStatus || !strings.Contains(body, tc.wantIn) {
				t.Errorf("status %d body %s, want %d containing %q", status, body, tc.wantStatus, tc.wantIn)
			}
		})
	}
}

func TestModelPattern_RegistryAndFallbackAndDeployments(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)

	status, body := patCallEnv(env, "POST", "/api/v1/models", `{"name":"claude-*","match_prefix":true,"provider":"anthropic","base_url":"https://api.anthropic.com"}`)
	if status != 201 {
		t.Fatalf("create pattern: %d %s", status, body)
	}
	if m, err := env.reg.Resolve("claude-future-9"); err != nil || m.UpstreamID() != "claude-future-9" {
		t.Fatalf("registry did not pick up the pattern: %v %q", err, m.UpstreamID())
	}

	// A pattern entry cannot be a fallback target.
	status, body = patCallEnv(env, "POST", "/api/v1/models", `{"name":"exact","provider":"openai","base_url":"https://api.openai.com/v1","fallback_model_name":"claude-*"}`)
	if status != 400 || !strings.Contains(body, "fallback target") {
		t.Errorf("fallback to pattern: %d %s, want 400 fallback target", status, body)
	}

	// An exact entry cannot take aliases that collide with a model a pattern serves... but may take plain ones.
	status, body = patCallEnv(env, "POST", "/api/v1/models", `{"name":"claude-opus","provider":"anthropic","base_url":"https://api.anthropic.com","aliases":["claude-short"]}`)
	if status != 201 {
		t.Fatalf("exact entry beside a pattern: %d %s", status, body)
	}
	if m, err := env.reg.Resolve("claude-short"); err != nil || m.Name != "claude-opus" {
		t.Errorf("alias resolved to %q, %v; want the exact entry", m.Name, err)
	}

	// Deployments of a pattern entry must be on allowed providers.
	id := patID(t, env, "claude-*")
	status, body = patCallEnv(env, "POST", "/api/v1/models/"+id+"/deployments",
		`{"name":"az","provider":"azure","base_url":"https://x.openai.azure.com","azure_deployment":"d"}`)
	if status != 400 || !strings.Contains(body, "cannot back a pattern") {
		t.Errorf("azure deployment: %d %s, want 400", status, body)
	}
	status, body = patCallEnv(env, "POST", "/api/v1/models/"+id+"/deployments",
		`{"name":"ok","provider":"anthropic","base_url":"https://api.anthropic.com"}`)
	if status != 201 {
		t.Errorf("anthropic deployment: %d %s, want 201", status, body)
	}
}

func TestModelPattern_UpdateValidation(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)
	if status, body := patCallEnv(env, "POST", "/api/v1/models", `{"name":"plain","provider":"openai","base_url":"https://api.openai.com/v1","aliases":["p"]}`); status != 201 {
		t.Fatalf("create: %d %s", status, body)
	}
	if status, body := patCallEnv(env, "POST", "/api/v1/models", `{"name":"gpt-*","match_prefix":true,"provider":"openai","base_url":"https://api.openai.com/v1"}`); status != 201 {
		t.Fatalf("create pattern: %d %s", status, body)
	}
	plainID := patID(t, env, "plain")
	patternID := patID(t, env, "gpt-*")

	// Renaming an entry that has aliases into a pattern is rejected.
	if status, body := patCallEnv(env, "PATCH", "/api/v1/models/"+plainID, `{"name":"plain-*","match_prefix":true}`); status != 400 || !strings.Contains(body, "aliases") {
		t.Errorf("rename with aliases: %d %s, want 400", status, body)
	}
	// Moving a pattern entry to bedrock is rejected.
	if status, body := patCallEnv(env, "PATCH", "/api/v1/models/"+patternID, `{"provider":"bedrock","region":"eu-central-1","bedrock_model_id":"eu.anthropic.claude-sonnet-4-5-20250929-v1:0"}`); status != 400 {
		t.Errorf("bedrock switch: %d %s, want 400", status, body)
	}
	// probe_model is set, validated and cleared.
	if status, body := patCallEnv(env, "PATCH", "/api/v1/models/"+patternID, `{"probe_model":"gpt-4o-mini"}`); status != 200 || !strings.Contains(body, `"probe_model":"gpt-4o-mini"`) {
		t.Errorf("set probe: %d %s", status, body)
	}
	if m, _ := env.reg.Entry("gpt-*"); m.ProbeModel != "gpt-4o-mini" {
		t.Errorf("registry ProbeModel = %q", m.ProbeModel)
	}
	if status, body := patCallEnv(env, "PATCH", "/api/v1/models/"+patternID, `{"probe_model":"claude-1"}`); status != 400 {
		t.Errorf("mismatching probe: %d %s, want 400", status, body)
	}
	if status, body := patCallEnv(env, "PATCH", "/api/v1/models/"+patternID, `{"probe_model":""}`); status != 200 || strings.Contains(body, "probe_model") {
		t.Errorf("clear probe: %d %s", status, body)
	}
	if status, body := patCallEnv(env, "PATCH", "/api/v1/models/"+plainID, `{"probe_model":"x"}`); status != 400 {
		t.Errorf("probe on exact entry: %d %s, want 400", status, body)
	}
}

func patCallEnv(env *dropParamsEnv, method, url, body string) (int, string) {
	env.t.Helper()
	return patCall(env.t, env.app, method, url, env.key, body)
}

// patID returns the id of the model with the given name via the list endpoint.
func patID(t *testing.T, env *dropParamsEnv, name string) string {
	t.Helper()
	_, body := patCallEnv(env, "GET", "/api/v1/models?limit=100", "")
	idx := strings.Index(body, fmt.Sprintf(`"name":%q`, name))
	if idx < 0 {
		t.Fatalf("model %q not in list: %s", name, body)
	}
	head := body[:idx]
	start := strings.LastIndex(head, `"id":"`)
	if start < 0 {
		t.Fatalf("no id before %q: %s", name, body)
	}
	rest := head[start+len(`"id":"`):]
	return rest[:strings.Index(rest, `"`)]
}

func TestModelPattern_AccessNamesAndSubsets(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		orgModels  []string
		teamModels []string
		wantOrg    int
		wantTeam   int
	}{
		{"org accepts a pattern entry name", []string{"claude-*"}, nil, 200, 0},
		{"org accepts pattern and exact entries", []string{"claude-*", "gpt-4o"}, nil, 200, 0},
		{"org accepts a concrete id a pattern serves", []string{"claude-opus-9"}, nil, 200, 0},
		{"org rejects an id no entry serves", []string{"llama-3"}, nil, 400, 0},
		{"team concrete id within org pattern", []string{"claude-*"}, []string{"claude-opus-9"}, 200, 200},
		{"team pattern equal to org pattern", []string{"claude-*"}, []string{"claude-*"}, 200, 200},
		{"team narrower pattern within org pattern", []string{"claude-*"}, []string{"claude-opus-*"}, 200, 200},
		{"team broader pattern than org pattern", []string{"claude-opus-*"}, []string{"claude-*"}, 200, 400},
		{"team exact entry outside org pattern", []string{"claude-*"}, []string{"gpt-4o"}, 200, 400},
		{"team pattern outside concrete org list", []string{"claude-opus-9"}, []string{"claude-*"}, 200, 400},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, database, keyCache := setupModelTestApp(t, fmt.Sprintf("file:modelpat_access_%d?mode=memory&cache=private", i))
			sys := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
			for _, m := range []string{
				`{"name":"claude-*","match_prefix":true,"provider":"anthropic","base_url":"https://api.anthropic.com"}`,
				`{"name":"claude-opus-*","match_prefix":true,"provider":"anthropic","base_url":"https://api.anthropic.com"}`,
				`{"name":"gpt-4o","provider":"openai","base_url":"https://api.openai.com/v1"}`,
			} {
				if status, body := patCall(t, app, "POST", modelURL(), sys, m); status != 201 {
					t.Fatalf("create: %d %s", status, body)
				}
			}
			org := mustCreateOrg(t, database, "Pattern Org", fmt.Sprintf("pattern-access-org-%d", i))
			team := mustCreateTeam(t, database, org.ID, "Pattern Team", fmt.Sprintf("pattern-access-team-%d", i))
			orgAdmin := addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID)

			put := func(url string, models []string) int {
				quoted := make([]string, len(models))
				for j, m := range models {
					quoted[j] = fmt.Sprintf("%q", m)
				}
				status, _ := patCall(t, app, "PUT", url, orgAdmin, `{"models":[`+strings.Join(quoted, ",")+`]}`)
				return status
			}
			if got := put(orgModelAccessURL(org.ID), tc.orgModels); got != tc.wantOrg {
				t.Fatalf("org PUT status %d, want %d", got, tc.wantOrg)
			}
			if tc.teamModels != nil {
				if got := put(teamModelAccessURL(org.ID, team.ID), tc.teamModels); got != tc.wantTeam {
					t.Errorf("team PUT status %d, want %d", got, tc.wantTeam)
				}
			}
		})
	}
}

func TestModelPattern_PricingSuggestionSkipsCatalogPricedPattern(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:modelpat_suggestions?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
	_ = mustCreateModelRow(t, database, db.CreateModelParams{Name: "claude-*", MatchPrefix: true, Provider: "anthropic", Source: "api"})
	unpriced := mustCreateModelRow(t, database, db.CreateModelParams{Name: "local-*", MatchPrefix: true, Provider: "vllm", Source: "api"})
	_ = mustCreateModelRow(t, database, db.CreateModelParams{Name: "gpt-*", MatchPrefix: true, Provider: "openai", Source: "api", InputPricePer1M: 1, OutputPricePer1M: 2})

	status, body := pricingGet(t, app, key, "/api/v1/pricing/suggestions")
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	data, _ := body["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("suggestions = %v, want only the self-hosted pattern entry (claude-* is priced from the catalog)", data)
	}
	s := data[0].(map[string]any)
	if s["model_id"] != unpriced.ID || s["reason"] != "unpriced" || s["pattern"] != true {
		t.Errorf("suggestion = %v", s)
	}
}

func TestModelPattern_BudgetCatalogPricedModelsListsPattern(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	models := []config.ModelConfig{
		{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
		{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: "http://localhost:1", Pricing: config.PricingConfig{InputPer1M: 1, OutputPer1M: 2}},
		{Name: "local-*", Match: "prefix", Provider: "vllm", BaseURL: "http://localhost:1"},
	}
	f := newBudgetFixture(t, "BudgetPatternUnpriced", true, now, models)
	got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "pm", UserID: f.userB.ID}))
	if !equalStrings(got.UnpricedModels, []string{"local-*"}) {
		t.Errorf("unpriced_models = %v, want [local-*]", got.UnpricedModels)
	}
	if !equalStrings(got.CatalogPricedModels, []string{"claude-*"}) {
		t.Errorf("catalog_priced_models = %v, want [claude-*]", got.CatalogPricedModels)
	}
}

func TestModelPattern_AvailableModelsFlagsPatterns(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)
	for _, m := range []string{
		`{"name":"claude-*","match_prefix":true,"provider":"anthropic","base_url":"https://api.anthropic.com"}`,
		`{"name":"gpt-4o","provider":"openai","base_url":"https://api.openai.com/v1"}`,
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
			Name    string `json:"name"`
			Pattern bool   `json:"pattern"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := map[string]bool{}
	for _, m := range out.Models {
		got[m.Name] = m.Pattern
	}
	if len(got) != 2 || !got["claude-*"] || got["gpt-4o"] {
		t.Errorf("available models = %v, want claude-* flagged as pattern and gpt-4o not", got)
	}
}

func TestModelPattern_RenameIntoPatternRejectedForFallbackTarget(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)
	for _, m := range []string{
		`{"name":"backup","provider":"openai","base_url":"https://api.openai.com/v1"}`,
		`{"name":"main","provider":"openai","base_url":"https://api.openai.com/v1","fallback_model_name":"backup"}`,
		`{"name":"free","provider":"openai","base_url":"https://api.openai.com/v1"}`,
	} {
		if status, body := patCallEnv(env, "POST", "/api/v1/models", m); status != 201 {
			t.Fatalf("create: %d %s", status, body)
		}
	}
	status, body := patCallEnv(env, "PATCH", "/api/v1/models/"+patID(t, env, "backup"), `{"name":"backup-*","match_prefix":true}`)
	if status != 409 || !strings.Contains(body, "fallback target") {
		t.Errorf("rename fallback target into pattern: %d %s, want 409", status, body)
	}
	if status, body := patCallEnv(env, "PATCH", "/api/v1/models/"+patID(t, env, "free"), `{"name":"free-*","match_prefix":true}`); status != 200 || !strings.Contains(body, `"is_pattern":true`) {
		t.Errorf("rename a free model into a pattern: %d %s, want 200", status, body)
	}
}

func TestModelPattern_BackToExactClearsProbeModel(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)
	if status, body := patCallEnv(env, "POST", "/api/v1/models", `{"name":"gpt-*","match_prefix":true,"provider":"openai","base_url":"https://api.openai.com/v1","probe_model":"gpt-4o-mini"}`); status != 201 {
		t.Fatalf("create: %d %s", status, body)
	}
	id := patID(t, env, "gpt-*")
	status, body := patCallEnv(env, "PATCH", "/api/v1/models/"+id, `{"name":"gpt-exact","match_prefix":false}`)
	if status != 200 || strings.Contains(body, "probe_model") || !strings.Contains(body, `"is_pattern":false`) {
		t.Errorf("back to exact: %d %s, want 200 without probe_model", status, body)
	}
	if m, ok := env.reg.Entry("gpt-exact"); !ok || m.ProbeModel != "" || m.IsPattern() {
		t.Errorf("registry entry = %+v, %v", m, ok)
	}
}

func TestModelPattern_LegacyWildcardNameIsExactAndEditable(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)
	legacy := mustCreateModelRow(t, env.db, db.CreateModelParams{Name: "foo-*", Provider: "openai", Source: "api"})
	if legacy.MatchPrefix {
		t.Fatal("a row created without the flag is a pattern")
	}
	// Editing other fields of a legacy exact name keeps working.
	if status, body := patCallEnv(env, "PATCH", "/api/v1/models/"+legacy.ID, `{"max_context_tokens":1000}`); status != 200 || !strings.Contains(body, `"is_pattern":false`) {
		t.Errorf("update legacy: %d %s", status, body)
	}
	// A new name with * needs the flag.
	if status, _ := patCallEnv(env, "POST", "/api/v1/models", `{"name":"bar-*","provider":"openai","base_url":"https://api.openai.com/v1"}`); status != 400 {
		t.Errorf("create bar-* without match_prefix: %d, want 400", status)
	}
}

func TestModelPattern_DeploymentsMustShareOneProvider(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)
	if status, body := patCallEnv(env, "POST", "/api/v1/models", `{"name":"gpt-*","match_prefix":true,"provider":"openai","strategy":"round-robin"}`); status != 201 {
		t.Fatalf("create: %d %s", status, body)
	}
	id := patID(t, env, "gpt-*")
	if status, body := patCallEnv(env, "POST", "/api/v1/models/"+id+"/deployments", `{"name":"a","provider":"openai","base_url":"https://api.openai.com/v1"}`); status != 201 {
		t.Fatalf("first deployment: %d %s", status, body)
	}
	status, body := patCallEnv(env, "POST", "/api/v1/models/"+id+"/deployments", `{"name":"b","provider":"vllm","base_url":"http://vllm:8000/v1"}`)
	if status != 400 || !strings.Contains(body, "same provider") {
		t.Errorf("second deployment on another provider: %d %s, want 400", status, body)
	}
	if status, body := patCallEnv(env, "POST", "/api/v1/models/"+id+"/deployments", `{"name":"c","provider":"openai","base_url":"https://eu.api.openai.com/v1"}`); status != 201 {
		t.Errorf("second deployment on the same provider: %d %s, want 201", status, body)
	}
}

func TestModelPattern_AliasCreationNotBlockedByCatchAll(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)
	for _, m := range []string{
		`{"name":"*","match_prefix":true,"provider":"openai","base_url":"https://api.openai.com/v1"}`,
		`{"name":"gpt-4o","provider":"openai","base_url":"https://api.openai.com/v1"}`,
	} {
		if status, body := patCallEnv(env, "POST", "/api/v1/models", m); status != 201 {
			t.Fatalf("create: %d %s", status, body)
		}
	}
	// An alias on an exact model, and an org alias, are accepted although the
	// catch-all pattern would match their names.
	if status, body := patCallEnv(env, "POST", "/api/v1/models", `{"name":"o3","provider":"openai","base_url":"https://api.openai.com/v1","aliases":["smart"]}`); status != 201 {
		t.Errorf("model alias beside a catch-all: %d %s", status, body)
	}
	org := mustCreateOrg(t, env.db, "Alias Org", "pattern-alias-org")
	user := mustCreateUser(t, env.db, "alias-owner@example.com", "Owner")
	orgAdmin := addRegistryTestKey(t, env.keys, auth.RoleOrgAdmin, org.ID, user.ID)
	status, body := patCall(t, env.app, "POST", orgAliasURL(org.ID), orgAdmin, `{"alias":"fast","model_name":"gpt-4o"}`)
	if status != 201 {
		t.Errorf("org alias beside a catch-all: %d %s", status, body)
	}
}

func TestModelPattern_AllowlistStoresCanonicalNames(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)
	if status, body := patCallEnv(env, "POST", "/api/v1/models", `{"name":"gpt-4o","provider":"openai","base_url":"https://api.openai.com/v1","aliases":["smart"]}`); status != 201 {
		t.Fatalf("create: %d %s", status, body)
	}
	org := mustCreateOrg(t, env.db, "Canon Org", "pattern-canon-org")
	status, body := patCallEnv(env, "PUT", orgModelAccessURL(org.ID), `{"models":["smart"]}`)
	if status != 200 || !strings.Contains(body, `"gpt-4o"`) || strings.Contains(body, "smart") {
		t.Errorf("alias in allowlist: %d %s, want the canonical name stored", status, body)
	}
}

func TestModelPattern_AvailableModelsListsConcreteGrants(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)
	for _, m := range []string{
		`{"name":"claude-*","match_prefix":true,"provider":"anthropic","base_url":"https://api.anthropic.com"}`,
		`{"name":"gpt-4o","provider":"openai","base_url":"https://api.openai.com/v1"}`,
	} {
		if status, body := patCallEnv(env, "POST", "/api/v1/models", m); status != 201 {
			t.Fatalf("create: %d %s", status, body)
		}
	}
	// The system admin test key has no org, so its org scope is "".
	env.access.Load(map[string][]string{"": {"claude-opus-9", "gpt-4o"}}, nil, nil)
	status, body := patCallEnv(env, "GET", "/api/v1/me/available-models", "")
	if status != 200 {
		t.Fatalf("status %d %s", status, body)
	}
	var out struct {
		Models []struct {
			Name    string `json:"name"`
			Pattern bool   `json:"pattern"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range out.Models {
		got[m.Name] = m.Pattern
	}
	pattern, ok := got["claude-opus-9"]
	if len(got) != 2 || !ok || pattern {
		t.Errorf("available models = %v, want gpt-4o and claude-opus-9 (not flagged as pattern)", got)
	}
}

func TestModelPattern_PatternBecomesExactKeepingTheLiteralName(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)
	if status, body := patCallEnv(env, "POST", "/api/v1/models", `{"name":"gpt-*","match_prefix":true,"provider":"openai","base_url":"https://api.openai.com/v1","probe_model":"gpt-4o-mini"}`); status != 201 {
		t.Fatalf("create: %d %s", status, body)
	}
	status, body := patCallEnv(env, "PATCH", "/api/v1/models/"+patID(t, env, "gpt-*"), `{"match_prefix":false}`)
	if status != 200 || strings.Contains(body, "probe_model") || !strings.Contains(body, `"is_pattern":false`) || !strings.Contains(body, `"name":"gpt-*"`) {
		t.Errorf("pattern to exact with the same name: %d %s", status, body)
	}
	if _, err := env.reg.Resolve("gpt-4o"); err == nil {
		t.Error("the exact gpt-* still serves other ids")
	}
}

func TestModelPattern_MalformedFlaggedNameRejected(t *testing.T) {
	t.Parallel()

	env := newDropParamsEnv(t)
	if status, _ := patCallEnv(env, "POST", "/api/v1/models", `{"name":"foo**","match_prefix":true,"provider":"openai","base_url":"https://api.openai.com/v1"}`); status != 400 {
		t.Errorf("flagged foo**: status %d, want 400", status)
	}
}
