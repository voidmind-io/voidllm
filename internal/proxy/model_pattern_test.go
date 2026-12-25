package proxy_test

// model_pattern_test.go exercises wildcard model entries (names ending with
// "*") end to end: resolution, the upstream model id, access control, usage
// event names, metric label cardinality, pricing and the fail-closed budget
// rule. Upstream providers are httptest servers.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pricing"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// bodyModel returns the "model" field of a JSON request body.
func bodyModel(t *testing.T, body string) string {
	t.Helper()
	var doc struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("upstream body is not JSON: %v: %s", err, body)
	}
	return doc.Model
}

func patternModel(name, provider, url string) config.ModelConfig {
	m := config.ModelConfig{Name: name, Provider: provider, BaseURL: url, APIKey: upstreamSecret}
	if strings.HasSuffix(name, "*") {
		m.Match = config.MatchPrefix
	}
	return m
}

func TestPattern_OpenAIUpstreamModelAndUsageNames(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, ceChatJSON(4, 5))
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{patternModel("gpt-*", "openai", up.srv.URL)}})

	status, body := env.post(t, "/v1/chat/completions", ceChatBody("gpt-9-turbo-new", false))
	if status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	if got := bodyModel(t, up.lastReq().Body); got != "gpt-9-turbo-new" {
		t.Errorf("upstream model = %q, want the requested id", got)
	}

	rows := env.waitRows(t, 1)
	if rows[0].model != "gpt-9-turbo-new" || rows[0].requested != "gpt-9-turbo-new" {
		t.Errorf("usage names = %q / %q, want the concrete id for both", rows[0].model, rows[0].requested)
	}
}

func TestPattern_AnthropicChatTranslationUsesRequestedID(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, messagesJSON(3, 4))
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{patternModel("claude-*", "anthropic", up.srv.URL)}})

	status, body := env.post(t, "/v1/chat/completions", ceChatBody("claude-future-7", false))
	if status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	last := up.lastReq()
	if last.Path != "/v1/messages" {
		t.Errorf("upstream path = %q, want /v1/messages", last.Path)
	}
	if got := bodyModel(t, last.Body); got != "claude-future-7" {
		t.Errorf("upstream model = %q, want claude-future-7", got)
	}
}

func TestPattern_NativeMessagesForwardsRequestedID(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, messagesJSON(3, 4))
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{patternModel("claude-*", "anthropic", up.srv.URL)}})

	status, body := env.post(t, "/v1/messages", messagesBody("claude-sonnet-99", false))
	if status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	if got := bodyModel(t, up.lastReq().Body); got != "claude-sonnet-99" {
		t.Errorf("upstream model = %q, want claude-sonnet-99", got)
	}
	rows := env.waitRows(t, 1)
	if rows[0].model != "claude-sonnet-99" {
		t.Errorf("usage model = %q, want claude-sonnet-99", rows[0].model)
	}
}

func TestPattern_GeminiURLUsesRequestedID(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4,"totalTokenCount":7}}`)
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{patternModel("gemini-*", "gemini", up.srv.URL)}})

	status, body := env.post(t, "/v1/chat/completions", ceChatBody("gemini-9-pro", false))
	if status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	if got := up.lastReq().Path; got != "/v1beta/models/gemini-9-pro:generateContent" {
		t.Errorf("upstream path = %q, want the requested id in the URL", got)
	}
}

func TestPattern_ExactEntryWinsOverPattern(t *testing.T) {
	t.Parallel()

	exact := jsonUpstream(t, http.StatusOK, ceChatJSON(1, 1))
	wild := jsonUpstream(t, http.StatusOK, ceChatJSON(1, 1))
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{
		patternModel("gpt-*", "openai", wild.srv.URL),
		patternModel("gpt-5", "openai", exact.srv.URL),
	}})

	if status, body := env.post(t, "/v1/chat/completions", ceChatBody("gpt-5", false)); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	if exact.hits.Load() != 1 || wild.hits.Load() != 0 {
		t.Errorf("hits exact=%d pattern=%d, want 1/0", exact.hits.Load(), wild.hits.Load())
	}
	if status, body := env.post(t, "/v1/chat/completions", ceChatBody("gpt-6", false)); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	if exact.hits.Load() != 1 || wild.hits.Load() != 1 {
		t.Errorf("hits exact=%d pattern=%d, want 1/1", exact.hits.Load(), wild.hits.Load())
	}
}

func TestPattern_InvalidIDsAreNotFound(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, ceChatJSON(1, 1))
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{patternModel("gpt-*", "openai", up.srv.URL)}})

	for _, id := range []string{
		"gpt-*",
		"gpt-5 turbo",
		"gpt-5\\u0000x",
		"gpt-5?x=1",
		"gpt-" + strings.Repeat("a", 130),
		"claude-1",
	} {
		status, body := env.post(t, "/v1/chat/completions", fmt.Sprintf(`{"model":%q,"messages":[]}`, id))
		if id == "gpt-5\\u0000x" {
			status, body = env.post(t, "/v1/chat/completions", `{"model":"gpt-5\u0000x","messages":[]}`)
		}
		if status != http.StatusNotFound {
			t.Errorf("model %q: status %d body %s, want 404", id, status, body)
		}
	}
	if up.hits.Load() != 0 {
		t.Errorf("upstream hits = %d, want 0", up.hits.Load())
	}
}

func TestPattern_FallbackToExactEntryUsesTargetModel(t *testing.T) {
	t.Parallel()

	primary := jsonUpstream(t, http.StatusInternalServerError, `{"error":"boom"}`)
	backup := jsonUpstream(t, http.StatusOK, ceChatJSON(2, 3))
	wild := patternModel("gpt-*", "openai", primary.srv.URL)
	wild.Fallback = "backup-model"
	env := newNHEnv(t, nhOpts{
		fallbackDepth: 1,
		models:        []config.ModelConfig{wild, patternModel("backup-model", "openai", backup.srv.URL)},
	})

	if status, body := env.post(t, "/v1/chat/completions", ceChatBody("gpt-7", false)); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	if got := bodyModel(t, primary.lastReq().Body); got != "gpt-7" {
		t.Errorf("primary upstream model = %q, want gpt-7", got)
	}
	if got := bodyModel(t, backup.lastReq().Body); got != "backup-model" {
		t.Errorf("fallback upstream model = %q, want backup-model", got)
	}
	rows := env.waitRows(t, 1)
	if rows[0].model != "backup-model" || rows[0].requested != "gpt-7" {
		t.Errorf("usage names = %q / %q, want backup-model / gpt-7", rows[0].model, rows[0].requested)
	}
}

func TestPattern_MetricLabelsUseEntryNameOnly(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, ceChatJSON(4, 5))
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{patternModel("zzmetric-*", "openai", up.srv.URL)}})

	ids := []string{"zzmetric-aaa-1", "zzmetric-bbb-2", "zzmetric-ccc-3"}
	for _, id := range ids {
		if status, body := env.post(t, "/v1/chat/completions", ceChatBody(id, false)); status != http.StatusOK {
			t.Fatalf("%s: status %d body %s", id, status, body)
		}
	}
	env.waitRows(t, len(ids))

	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	seen := map[string]bool{}
	for _, mf := range families {
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if strings.HasPrefix(l.GetValue(), "zzmetric-") {
					seen[mf.GetName()+"/"+l.GetValue()] = true
				}
			}
		}
	}
	if len(seen) == 0 {
		t.Fatal("no metric carries the pattern entry name")
	}
	for k := range seen {
		if !strings.HasSuffix(k, "/zzmetric-*") {
			t.Errorf("metric label %q is not the entry name", k)
		}
	}
}

func TestPattern_ClientModelIDNotLogged(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, ceChatJSON(1, 1))
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{patternModel("gpt-*", "openai", up.srv.URL)}})
	if status, body := env.post(t, "/v1/chat/completions", ceChatBody("gpt-clientstring-1", false)); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	// The logger never sees the client-chosen id on the request path.
	if strings.Contains(env.logs.String(), "gpt-clientstring-1") {
		t.Errorf("logs contain the client-supplied model id:\n%s", env.logs.String())
	}
}

// ── access control ────────────────────────────────────────────────────────

func accessFor(allow ...string) func(keyID string) *proxy.ModelAccessCache {
	return func(keyID string) *proxy.ModelAccessCache {
		c := proxy.NewModelAccessCache()
		c.Load(nil, nil, map[string][]string{keyID: allow})
		return c
	}
}

func TestPattern_AccessPatternAndConcreteGrants(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		allow []string
		model string
		want  int
	}{
		{"pattern grant covers a new model", []string{"claude-*"}, "claude-brand-new", http.StatusOK},
		{"pattern grant does not cover other models", []string{"claude-*"}, "gpt-5", http.StatusForbidden},
		{"concrete grant allows that model", []string{"claude-opus-9"}, "claude-opus-9", http.StatusOK},
		{"concrete grant denies siblings", []string{"claude-opus-9"}, "claude-opus-10", http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			up := jsonUpstream(t, http.StatusOK, ceChatJSON(1, 1))
			env := newNHEnv(t, nhOpts{
				models: []config.ModelConfig{
					patternModel("claude-*", "openai", up.srv.URL),
					patternModel("gpt-*", "openai", up.srv.URL),
				},
				access: accessFor(tt.allow...),
			})
			status, body := env.post(t, "/v1/chat/completions", ceChatBody(tt.model, false))
			if status != tt.want {
				t.Fatalf("status %d body %s, want %d", status, body, tt.want)
			}
		})
	}
}

func TestModelAccessCache_CheckMatrix(t *testing.T) {
	t.Parallel()

	c := proxy.NewModelAccessCache()
	c.SetPatternResolver(func(name string) bool { return strings.HasSuffix(name, "*") })
	c.Load(
		map[string][]string{"org": {"claude-*", "gpt-4o"}},
		map[string][]string{"team": {"claude-*"}},
		map[string][]string{"k-pattern": {"claude-*"}, "k-concrete": {"claude-opus-4"}, "k-entry": {"claude-*", "gpt-4o"}},
	)
	tests := []struct {
		name                       string
		team, key, concrete, entry string
		want                       bool
	}{
		{"entry name in all levels", "team", "k-pattern", "claude-x", "claude-*", true},
		{"concrete in key list", "team", "k-concrete", "claude-opus-4", "claude-*", true},
		{"concrete not in key list", "team", "k-concrete", "claude-opus-5", "claude-*", false},
		{"team list restricts exact entry", "team", "k-entry", "gpt-4o", "gpt-4o", false},
		{"no team skips team level", "", "k-entry", "gpt-4o", "gpt-4o", true},
		{"pattern in list covers exact entry it matches", "team", "k-pattern", "claude-3", "claude-3", true},
		{"pattern in list covers exact entry with a dot segment", "team", "k-pattern", "claude-/../x", "claude-/../x", true},
		{"unknown key unconfigured", "team", "other", "claude-1", "claude-*", true},
		{"org list denies other models", "", "other", "llama-3", "llama-*", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := c.Check("org", tt.team, tt.key, tt.concrete, tt.entry); got != tt.want {
				t.Errorf("Check(%q, %q) = %v, want %v", tt.concrete, tt.entry, got, tt.want)
			}
		})
	}
}

// ── pricing ───────────────────────────────────────────────────────────────

// catalogStub serves a fixed catalog.
type catalogStub struct{ c *pricing.Catalog }

func (s catalogStub) Catalog() *pricing.Catalog { return s.c }

// listedOpenAIModel returns an OpenAI catalog model id with an input price and
// that price.
func listedOpenAIModel(t *testing.T) (*pricing.Catalog, string, float64) {
	t.Helper()
	cat, err := pricing.Embedded()
	if err != nil {
		t.Fatalf("embedded catalog: %v", err)
	}
	ids := make([]string, 0, len(cat.Providers[pricing.ProviderOpenAI]))
	for id, e := range cat.Providers[pricing.ProviderOpenAI] {
		if e.Input > 0 && e.Output != nil && *e.Output > 0 && len(id) <= 128 && !strings.ContainsAny(id, " *") {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		t.Fatal("no priced openai model in the embedded catalog")
	}
	sort.Strings(ids)
	return cat, ids[0], cat.Providers[pricing.ProviderOpenAI][ids[0]].Input
}

func (e *nhEnv) costs(t *testing.T) []float64 {
	t.Helper()
	q, err := e.d.SQL().QueryContext(context.Background(), "SELECT COALESCE(cost_estimate, -1) FROM usage_events ORDER BY rowid")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer q.Close()
	var out []float64
	for q.Next() {
		var c float64
		if err := q.Scan(&c); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, c)
	}
	if err := q.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

func TestPattern_PricingFromCatalogExplicitAndUnpriced(t *testing.T) {
	t.Parallel()

	cat, listed, _ := listedOpenAIModel(t)

	t.Run("catalog price", func(t *testing.T) {
		t.Parallel()
		up := jsonUpstream(t, http.StatusOK, ceChatJSON(1000, 1000))
		env := newNHEnv(t, nhOpts{models: []config.ModelConfig{patternModel("*", "openai", up.srv.URL)}})
		env.h.PriceCatalog = catalogStub{cat}
		if status, body := env.post(t, "/v1/chat/completions", ceChatBody(listed, false)); status != http.StatusOK {
			t.Fatalf("status %d body %s", status, body)
		}
		env.waitRows(t, 1)
		if c := env.costs(t); len(c) != 1 || c[0] <= 0 {
			t.Errorf("cost = %v, want a positive catalog-derived cost", c)
		}
	})

	t.Run("explicit price wins over catalog", func(t *testing.T) {
		t.Parallel()
		up := jsonUpstream(t, http.StatusOK, ceChatJSON(1000000, 0))
		m := patternModel("*", "openai", up.srv.URL)
		m.Pricing = config.PricingConfig{InputPer1M: 1, OutputPer1M: 1}
		env := newNHEnv(t, nhOpts{models: []config.ModelConfig{m}})
		env.h.PriceCatalog = catalogStub{cat}
		if status, body := env.post(t, "/v1/chat/completions", ceChatBody(listed, false)); status != http.StatusOK {
			t.Fatalf("status %d body %s", status, body)
		}
		env.waitRows(t, 1)
		if c := env.costs(t); len(c) != 1 || c[0] < 0.999 || c[0] > 1.001 {
			t.Errorf("cost = %v, want 1 (explicit price)", c)
		}
	})

	t.Run("unpriced model counts no cost without a cost limit", func(t *testing.T) {
		t.Parallel()
		up := jsonUpstream(t, http.StatusOK, ceChatJSON(1000, 1000))
		env := newNHEnv(t, nhOpts{models: []config.ModelConfig{patternModel("*", "openai", up.srv.URL)}})
		env.h.PriceCatalog = catalogStub{cat}
		if status, body := env.post(t, "/v1/chat/completions", ceChatBody("not-in-the-catalog-9", false)); status != http.StatusOK {
			t.Fatalf("status %d body %s", status, body)
		}
		env.waitRows(t, 1)
		if c := env.costs(t); len(c) != 1 || c[0] != -1 {
			t.Errorf("cost = %v, want NULL (unpriced)", c)
		}
	})
}

func TestPattern_UnpricedModelFailsClosedWithCostLimit(t *testing.T) {
	t.Parallel()

	cat, listed, _ := listedOpenAIModel(t)
	const limit = 100000000

	tests := []struct {
		name       string
		model      string
		price      config.PricingConfig
		lic        bool
		limit      bool
		catalog    bool
		wantStatus int
	}{
		{"unpriced with cost limit is rejected", "not-in-the-catalog-9", config.PricingConfig{}, true, true, true, http.StatusBadRequest},
		{"unpriced without catalog is rejected", listed, config.PricingConfig{}, true, true, false, http.StatusBadRequest},
		{"listed model with cost limit is served", listed, config.PricingConfig{}, true, true, true, http.StatusOK},
		{"explicit price with cost limit is served", "not-in-the-catalog-9", config.PricingConfig{InputPer1M: 1, OutputPer1M: 1}, true, true, true, http.StatusOK},
		{"unpriced without cost limit is served", "not-in-the-catalog-9", config.PricingConfig{}, true, false, true, http.StatusOK},
		{"unpriced without license enforcement is served", "not-in-the-catalog-9", config.PricingConfig{}, false, true, true, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			up := jsonUpstream(t, http.StatusOK, ceChatJSON(10, 10))
			m := patternModel("*", "openai", up.srv.URL)
			m.Pricing = tt.price
			env := newNHEnv(t, nhOpts{
				budgetCounter: true,
				models:        []config.ModelConfig{m},
				mutateKey: func(k *auth.KeyInfo) {
					if tt.limit {
						k.DailyCostLimit = limit
					}
				},
			})
			if tt.lic {
				env.h.License = ceLicensed()
			} else {
				env.h.License = ceCommunity()
			}
			if tt.catalog {
				env.h.PriceCatalog = catalogStub{cat}
			}
			status, body := env.post(t, "/v1/chat/completions", ceChatBody(tt.model, false))
			if status != tt.wantStatus {
				t.Fatalf("status %d body %s, want %d", status, body, tt.wantStatus)
			}
			if tt.wantStatus == http.StatusBadRequest {
				if !strings.Contains(body, "model_unpriced") || !strings.Contains(body, "this model has no price; ask an admin to set one") {
					t.Errorf("body = %s, want model_unpriced with the admin hint", body)
				}
				if up.hits.Load() != 0 {
					t.Errorf("upstream hits = %d, want 0", up.hits.Load())
				}
			}
		})
	}
}
