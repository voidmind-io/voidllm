package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/pricing"
)

func pricingGet(t *testing.T, app *fiber.App, key, path string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("request %s: %v", path, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestPricingEndpoints_RBAC(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:pricing_rbac?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Acme", "acme-pricing")

	keys := map[string]string{
		"system_admin": addTestKey(t, keyCache, auth.RoleSystemAdmin, ""),
		"org_admin":    addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID),
		"team_admin":   addTestKey(t, keyCache, auth.RoleTeamAdmin, org.ID),
		"member":       addTestKey(t, keyCache, auth.RoleMember, org.ID),
		"none":         "",
	}
	lookup := "/api/v1/pricing/catalog/lookup?provider=openai&name=gpt-5.5"
	tests := []struct {
		path string
		want map[string]int
	}{
		{lookup, map[string]int{"system_admin": 200, "org_admin": 200, "team_admin": 403, "member": 403, "none": 401}},
		{"/api/v1/pricing/catalog/info", map[string]int{"system_admin": 200, "org_admin": 200, "team_admin": 403, "member": 403, "none": 401}},
		{"/api/v1/pricing/suggestions", map[string]int{"system_admin": 200, "org_admin": 403, "team_admin": 403, "member": 403, "none": 401}},
	}
	for _, tt := range tests {
		for role, want := range tt.want {
			status, _ := pricingGet(t, app, keys[role], tt.path)
			if status != want {
				t.Errorf("%s as %s = %d, want %d", tt.path, role, status, want)
			}
		}
	}
}

func TestLookupPricing(t *testing.T) {
	t.Parallel()
	app, _, keyCache := setupTestApp(t, "file:pricing_lookup?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")

	t.Run("match", func(t *testing.T) {
		status, body := pricingGet(t, app, key, "/api/v1/pricing/catalog/lookup?provider=anthropic&name=claude-opus-4-7")
		if status != 200 {
			t.Fatalf("status = %d", status)
		}
		m, _ := body["match"].(map[string]any)
		if m["model_id"] != "claude-opus-4-7" || m["approximate"] != false {
			t.Errorf("match = %v", m)
		}
		for _, f := range []string{"input_price_per_1m", "output_price_per_1m", "cached_input_price_per_1m", "cache_write_price_per_1m", "canonical_id"} {
			if _, ok := m[f]; !ok {
				t.Errorf("match misses %s", f)
			}
		}
		if _, ok := m["input_price_per_1m"].(float64); !ok {
			t.Errorf("price is not a number: %T", m["input_price_per_1m"])
		}
		if body["source"] != "models.dev" || body["snapshot_date"] == "" {
			t.Errorf("source/snapshot = %v/%v", body["source"], body["snapshot_date"])
		}
	})
	t.Run("azure is approximate", func(t *testing.T) {
		_, body := pricingGet(t, app, key, "/api/v1/pricing/catalog/lookup?provider=azure&name=gpt-4o-2024-08-06")
		m, _ := body["match"].(map[string]any)
		if m["approximate"] != true {
			t.Errorf("match = %v", m)
		}
	})
	t.Run("bedrock with prefixed id", func(t *testing.T) {
		status, _ := pricingGet(t, app, key, "/api/v1/pricing/catalog/lookup?provider=bedrock&name=x&bedrock_model_id=eu.anthropic.claude-opus-4-7")
		if status != 200 {
			t.Errorf("status = %d", status)
		}
	})
	for _, q := range []string{
		"provider=vllm&name=gpt-5.5",
		"provider=custom&name=claude-opus-4-7",
		"provider=openai&name=does-not-exist",
	} {
		if status, _ := pricingGet(t, app, key, "/api/v1/pricing/catalog/lookup?"+q); status != 404 {
			t.Errorf("%s = %d, want 404", q, status)
		}
	}
	for _, q := range []string{"name=gpt-5.5", "provider=openai"} {
		if status, _ := pricingGet(t, app, key, "/api/v1/pricing/catalog/lookup?"+q); status != 400 {
			t.Errorf("%s = %d, want 400", q, status)
		}
	}
}

func TestPricingInfo(t *testing.T) {
	t.Parallel()
	app, _, keyCache := setupTestApp(t, "file:pricing_info?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleOrgAdmin, "")
	status, body := pricingGet(t, app, key, "/api/v1/pricing/catalog/info")
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	emb, err := pricing.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if body["source"] != "models.dev" || body["license"] != "MIT" || body["snapshot_date"] != emb.SnapshotDate {
		t.Errorf("body = %v", body)
	}
	if body["refresh_enabled"] != false || body["last_refresh_at"] != nil || body["last_refresh_error_code"] != "" {
		t.Errorf("refresh state = %v", body)
	}
	if int(body["entries"].(float64)) != emb.Entries() {
		t.Errorf("entries = %v, want %d", body["entries"], emb.Entries())
	}
}

func TestPricingSuggestions(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:pricing_suggestions?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
	ctx := context.Background()

	emb, err := pricing.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	opus, ok := emb.Lookup("anthropic", "claude-opus-4-7", "")
	if !ok {
		t.Fatal("embedded catalog misses claude-opus-4-7")
	}
	gpt, ok := emb.Lookup("openai", "gpt-5.5", "")
	if !ok {
		t.Fatal("embedded catalog misses gpt-5.5")
	}

	mk := func(p db.CreateModelParams) *db.Model {
		t.Helper()
		if p.BaseURL == "" {
			p.BaseURL = "https://example.invalid/v1"
		}
		if p.Source == "" {
			p.Source = "api"
		}
		m, err := database.CreateModel(ctx, p)
		if err != nil {
			t.Fatalf("CreateModel %s: %v", p.Name, err)
		}
		return m
	}
	unpriced := mk(db.CreateModelParams{Name: "claude-opus-4-7", Provider: "anthropic", Source: "yaml"})
	same := mk(db.CreateModelParams{
		Name: "gpt-5.5", Provider: "openai",
		InputPricePer1M: gpt.Entry.Input, OutputPricePer1M: gpt.Entry.OutputOrZero(),
		CachedInputPricePer1M: gpt.Entry.CachedInputOrZero(),
	})
	_ = mk(db.CreateModelParams{Name: "gpt-4o", Provider: "vllm"})
	_ = mk(db.CreateModelParams{Name: "my-custom", Provider: "custom"})
	bedrock := mk(db.CreateModelParams{
		Name: "my-claude", Provider: "bedrock", Region: "eu-central-1",
		BedrockModelID: "eu.anthropic.claude-opus-4-7",
	})
	azure := mk(db.CreateModelParams{Name: "gpt-4.1", Provider: "azure"})

	status, body := pricingGet(t, app, key, "/api/v1/pricing/suggestions")
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	if body["source"] != "models.dev" || body["snapshot_date"] != emb.SnapshotDate {
		t.Errorf("source/snapshot = %v/%v", body["source"], body["snapshot_date"])
	}
	data, _ := body["data"].([]any)
	byID := map[string]map[string]any{}
	for _, d := range data {
		m := d.(map[string]any)
		byID[m["model_id"].(string)] = m
	}

	if len(byID) != 3 {
		t.Fatalf("got %d suggestions, want 3 (unpriced yaml, bedrock, azure): %v", len(byID), byID)
	}
	u := byID[unpriced.ID]
	if u == nil || u["reason"] != "unpriced" || u["read_only"] != true || u["provider"] != "anthropic" {
		t.Fatalf("unpriced suggestion = %v", u)
	}
	list := u["list"].(map[string]any)
	if list["input_price_per_1m"] != opus.Entry.Input || list["output_price_per_1m"] != opus.Entry.OutputOrZero() || list["approximate"] != false {
		t.Errorf("list = %v", list)
	}
	cur := u["current"].(map[string]any)
	if cur["input_price_per_1m"] != float64(0) {
		t.Errorf("current = %v", cur)
	}
	if b := byID[bedrock.ID]; b == nil || b["read_only"] != false || b["reason"] != "unpriced" {
		t.Errorf("bedrock suggestion = %v", b)
	}
	if a := byID[azure.ID]; a == nil {
		t.Errorf("azure suggestion missing")
	}
	if got := body["unpriced_count"]; got != float64(3) {
		t.Errorf("unpriced_count = %v, want 3", got)
	}
	if got := body["differs_count"]; got != float64(0) {
		t.Errorf("differs_count = %v, want 0", got)
	}
	if body["currency"] != "USD" {
		t.Errorf("currency = %v", body["currency"])
	}
	if _, ok := byID[same.ID]; ok {
		t.Error("model with the list price was suggested")
	}
}

func TestPricingSuggestions_DiffersAndPaging(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:pricing_differs?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
	m, err := database.CreateModel(context.Background(), db.CreateModelParams{
		Name: "gpt-5.5", Provider: "openai", BaseURL: "https://api.openai.com/v1",
		InputPricePer1M: 1, OutputPricePer1M: 2, Source: "api",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, body := pricingGet(t, app, key, "/api/v1/pricing/suggestions")
	data := body["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("suggestions = %v", data)
	}
	s := data[0].(map[string]any)
	if s["model_id"] != m.ID || s["reason"] != "differs" || s["read_only"] != false {
		t.Errorf("suggestion = %v", s)
	}
}

func TestPricingSuggestions_PartialListPriceDoesNotDiffer(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:pricing_partial?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
	emb, err := pricing.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	// gpt-4.1 lists no cache write price: a stored cache write price is
	// neither compared nor a reason to suggest.
	m, ok := emb.Lookup("azure", "gpt-4.1-nano", "")
	if !ok || m.Entry.CacheWrite != nil {
		t.Fatalf("precondition: %+v %v", m, ok)
	}
	if _, err := database.CreateModel(context.Background(), db.CreateModelParams{
		Name: "gpt-4.1-nano", Provider: "azure", BaseURL: "https://x.invalid", Source: "api",
		InputPricePer1M: m.Entry.Input, OutputPricePer1M: m.Entry.OutputOrZero(),
		CachedInputPricePer1M: m.Entry.CachedInputOrZero(), CacheWritePricePer1M: 9,
	}); err != nil {
		t.Fatal(err)
	}
	_, body := pricingGet(t, app, key, "/api/v1/pricing/suggestions")
	if data := body["data"].([]any); len(data) != 0 {
		t.Fatalf("suggestions = %v", data)
	}
}

func TestPricingLookup_RealIDs(t *testing.T) {
	t.Parallel()
	app, _, keyCache := setupTestApp(t, "file:pricing_real?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleOrgAdmin, "")
	emb, err := pricing.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	sameRegion, ok := emb.Providers["bedrock"]["global.anthropic.claude-opus-4-7"]
	if !ok {
		t.Fatal("global bedrock entry missing")
	}
	azureSol, ok := emb.Providers["azure"]["gpt-5.6-sol"]
	if !ok {
		t.Fatal("azure gpt-5.6-sol missing")
	}
	tests := []struct {
		query       string
		wantInput   float64
		approximate bool
	}{
		{"provider=bedrock&name=x&bedrock_model_id=global.anthropic.claude-opus-4-7-v1:0", sameRegion.Input, true},
		{"provider=azure&name=gpt-5.6-sol", azureSol.Input, false},
	}
	for _, tt := range tests {
		status, body := pricingGet(t, app, key, "/api/v1/pricing/catalog/lookup?"+tt.query)
		if status != 200 {
			t.Fatalf("%s = %d", tt.query, status)
		}
		m := body["match"].(map[string]any)
		if m["input_price_per_1m"] != tt.wantInput || m["approximate"] != tt.approximate {
			t.Errorf("%s: match = %v", tt.query, m)
		}
	}
	if emb.Providers["azure"]["gpt-4.1-nano"].Input == 0 {
		t.Error("azure gpt-4.1-nano missing")
	}
}

func TestPricingSuggestions_NullableAndUnpriced(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:pricing_nullable?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
	ctx := context.Background()
	emb, err := pricing.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	g, ok := emb.Lookup("azure", "gpt-4.1-nano", "")
	if !ok || g.Entry.CacheWrite != nil {
		t.Fatalf("precondition: %+v %v", g, ok)
	}
	// Only a cache price stored: not unpriced, and compared like any other price.
	cacheOnly, err := database.CreateModel(ctx, db.CreateModelParams{
		Name: "gpt-4.1-nano", Provider: "azure", BaseURL: "https://x.invalid", Source: "api",
		CachedInputPricePer1M: g.Entry.CachedInputOrZero(),
	})
	if err != nil {
		t.Fatal(err)
	}
	// All four prices zero: unpriced.
	zero, err := database.CreateModel(ctx, db.CreateModelParams{
		Name: "gpt-5.5", Provider: "openai", BaseURL: "https://x.invalid", Source: "api",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, body := pricingGet(t, app, key, "/api/v1/pricing/suggestions")
	by := map[string]map[string]any{}
	for _, d := range body["data"].([]any) {
		m := d.(map[string]any)
		by[m["model_id"].(string)] = m
	}
	if by[zero.ID]["reason"] != "unpriced" {
		t.Errorf("zero model = %v", by[zero.ID])
	}
	if by[cacheOnly.ID]["reason"] != "differs" {
		t.Errorf("cache-only model = %v", by[cacheOnly.ID])
	}
	if body["unpriced_count"] != float64(1) || body["differs_count"] != float64(1) {
		t.Errorf("counts = %v/%v", body["unpriced_count"], body["differs_count"])
	}
	list := by[cacheOnly.ID]["list"].(map[string]any)
	if v, present := list["cache_write_price_per_1m"]; !present || v != nil {
		t.Errorf("absent cache write must be null, got %v (present=%v)", v, present)
	}
	if list["output_price_per_1m"] == nil {
		t.Errorf("output must be a number: %v", list)
	}

	// Lookup: an absent price is null too.
	status, lk := pricingGet(t, app, key, "/api/v1/pricing/catalog/lookup?provider=azure&name=gpt-4.1-nano")
	if status != 200 {
		t.Fatalf("lookup = %d", status)
	}
	match := lk["match"].(map[string]any)
	if v, present := match["cache_write_price_per_1m"]; !present || v != nil {
		t.Errorf("lookup cache write = %v (present=%v)", v, present)
	}
}

// A pattern entry is priced per request by the providers of the deployments
// that serve it, so the suggestion must look at them and not at the provider of
// the entry itself.
func TestPricingSuggestions_PatternUsesServingDeployments(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:pricing_pattern_deployments?mode=memory&cache=private")
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")
	ctx := context.Background()

	mk := func(name, providerName string, deploymentProviders ...string) string {
		t.Helper()
		params := db.CreateModelParams{Name: name, Provider: providerName, MatchPrefix: true, Source: "api"}
		if len(deploymentProviders) > 0 {
			strategy := "round-robin"
			params.Strategy = &strategy
		}
		m, err := database.CreateModel(ctx, params)
		if err != nil {
			t.Fatalf("CreateModel %s: %v", name, err)
		}
		for i, p := range deploymentProviders {
			if _, err := database.CreateDeployment(ctx, db.CreateDeploymentParams{
				ModelID: m.ID, Name: fmt.Sprintf("%s-%d", name, i), Provider: p,
				BaseURL: "https://example.invalid/v1", Weight: 1,
			}); err != nil {
				t.Fatalf("CreateDeployment %s: %v", name, err)
			}
		}
		return m.ID
	}
	// Priced from the catalog through its deployments: nothing to suggest.
	mk("claude-*", "", "anthropic", "anthropic")
	// Names openai itself but self-hosted deployments serve it: unpriced.
	selfHosted := mk("gpt-*", "openai", "vllm")
	// No deployments and a self-hosted provider: unpriced as before.
	plain := mk("llama-*", "vllm")

	status, body := pricingGet(t, app, key, "/api/v1/pricing/suggestions")
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	got := map[string]bool{}
	for _, d := range body["data"].([]any) {
		got[d.(map[string]any)["model_id"].(string)] = true
	}
	if len(got) != 2 || !got[selfHosted] || !got[plain] {
		t.Errorf("suggested = %v, want %s and %s", got, selfHosted, plain)
	}
}
