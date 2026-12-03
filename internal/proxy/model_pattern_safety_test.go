package proxy_test

// model_pattern_safety_test.go covers the pattern entry rules that protect
// upgrades, billing and logs: the explicit match flag, the price captured at
// admission, the currency rule, the gate after endpoint filtering, redaction
// of client chosen ids and discovery of concrete grants.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pricing"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

func TestPattern_LegacyNameWithWildcardStaysExact(t *testing.T) {
	t.Parallel()

	reg, err := proxy.NewRegistry([]config.ModelConfig{
		{Name: "foo-*", Provider: "openai", BaseURL: "http://a"},
		{Name: "foo-bar", Provider: "openai", BaseURL: "http://a"},
		{Name: "other", Provider: "openai", BaseURL: "http://a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Resolve("foo-baz"); err == nil {
		t.Error("an exact name containing * served another id")
	}
	if reg.IsPatternEntry("foo-*") {
		t.Error("exact foo-* reported as a pattern entry")
	}

	c := proxy.NewModelAccessCache()
	c.SetPatternResolver(reg.IsPatternEntry)
	c.Load(nil, nil, map[string][]string{"k": {"foo-*"}})
	if !c.Check("o", "", "k", "foo-*", "foo-*") {
		t.Error("the exact name itself is denied")
	}
	for _, name := range []string{"foo-bar", "other"} {
		if c.Check("o", "", "k", name, name) {
			t.Errorf("allowlist [foo-*] on an exact name granted %q", name)
		}
	}
}

// swapCatalog is a catalog source whose catalog can be replaced while a
// request runs.
type swapCatalog struct {
	cur atomic.Pointer[pricing.Catalog]
}

func (s *swapCatalog) Catalog() *pricing.Catalog { return s.cur.Load() }

func TestPattern_PriceIsCapturedAtAdmission(t *testing.T) {
	t.Parallel()

	cat, listed, _ := listedOpenAIModel(t)
	src := &swapCatalog{}
	src.cur.Store(cat)
	up := newNHUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		// A refresh lands while the request is in flight and the new catalog
		// does not list the model.
		src.cur.Store(nil)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, ceChatJSON(1000, 1000))
	})
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{patternModel("*", "openai", up.srv.URL)}})
	env.h.PriceCatalog = src

	if status, body := env.post(t, "/v1/chat/completions", ceChatBody(listed, false)); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	env.waitRows(t, 1)
	if c := env.costs(t); len(c) != 1 || c[0] <= 0 {
		t.Errorf("cost = %v, want the price captured at admission", c)
	}
}

func TestPattern_CatalogPricesOnlyInUSD(t *testing.T) {
	t.Parallel()

	cat, listed, _ := listedOpenAIModel(t)
	tests := []struct {
		name       string
		currency   string
		explicit   config.PricingConfig
		limit      bool
		wantStatus int
		wantCost   bool
	}{
		{"usd uses the catalog", "USD", config.PricingConfig{}, true, 200, true},
		{"unset currency is usd", "", config.PricingConfig{}, true, 200, true},
		{"eur with cost limit fails closed", "EUR", config.PricingConfig{}, true, 400, false},
		{"eur without limit is served unpriced", "EUR", config.PricingConfig{}, false, 200, false},
		{"eur with explicit price is served", "EUR", config.PricingConfig{InputPer1M: 1, OutputPer1M: 1}, true, 200, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			up := jsonUpstream(t, http.StatusOK, ceChatJSON(1000, 1000))
			m := patternModel("*", "openai", up.srv.URL)
			m.Pricing = tt.explicit
			env := newNHEnv(t, nhOpts{
				budgetCounter: true, budgetClock: ceClock,
				models: []config.ModelConfig{m},
				mutateKey: func(k *auth.KeyInfo) {
					if tt.limit {
						k.DailyCostLimit = 100000000
					}
				},
			})
			env.h.License = ceLicensed()
			env.h.PriceCatalog = catalogStub{cat}
			env.h.Currency = tt.currency
			status, body := env.post(t, "/v1/chat/completions", ceChatBody(listed, false))
			if status != tt.wantStatus {
				t.Fatalf("status %d body %s, want %d", status, body, tt.wantStatus)
			}
			if status != http.StatusOK {
				return
			}
			env.waitRows(t, 1)
			if c := env.costs(t); (c[0] > 0) != tt.wantCost {
				t.Errorf("cost = %v, want priced = %v", c, tt.wantCost)
			}
		})
	}
}

func TestPattern_PriceGateRunsAfterEndpointFiltering(t *testing.T) {
	t.Parallel()

	cat, _, _ := listedOpenAIModel(t)
	up := jsonUpstream(t, http.StatusOK, messagesJSON(1, 1))
	env := newNHEnv(t, nhOpts{
		budgetCounter: true, budgetClock: ceClock,
		models:    []config.ModelConfig{patternModel("*", "openai", up.srv.URL)},
		mutateKey: func(k *auth.KeyInfo) { k.DailyCostLimit = 100000000 },
	})
	env.h.License = ceLicensed()
	env.h.PriceCatalog = catalogStub{cat}

	// An openai entry cannot serve /v1/messages. The client gets that answer,
	// not a price rejection for a model that would never have been called.
	status, body := env.post(t, "/v1/messages", messagesBody("not-in-the-catalog-9", false))
	if status != http.StatusBadRequest || !strings.Contains(body, "endpoint not supported") {
		t.Errorf("status %d body %s, want 400 endpoint not supported", status, body)
	}
	if strings.Contains(body, "model_unpriced") {
		t.Errorf("price gate ran before endpoint filtering: %s", body)
	}
}

func TestPattern_ConcreteIDNotInLogsOrSpans(t *testing.T) {
	t.Parallel()

	const secretID = "gpt-zzclientid-77"
	primary := jsonUpstream(t, http.StatusInternalServerError, `{"error":"boom"}`)
	backup := jsonUpstream(t, http.StatusOK, ceChatJSON(2, 3))
	wild := patternModel("gpt-*", "openai", primary.srv.URL)
	wild.Fallback = "backup-model"
	env := newNHEnv(t, nhOpts{
		fallbackDepth: 1,
		models:        []config.ModelConfig{wild, patternModel("backup-model", "openai", backup.srv.URL)},
	})
	if status, body := env.post(t, "/v1/chat/completions", ceChatBody(secretID, false)); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	if !strings.Contains(env.logs.String(), "falling back") {
		t.Fatalf("fallback log missing:\n%s", env.logs.String())
	}
	if strings.Contains(env.logs.String(), secretID) {
		t.Errorf("logs contain the client chosen id:\n%s", env.logs.String())
	}
}

func TestPattern_GeminiURLRedactedInSpansAndTransportErrors(t *testing.T) {
	t.Parallel()

	const secretID = "gemini-zzclientid-88"
	up := jsonUpstream(t, http.StatusOK,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`)
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	for name, url := range map[string]string{"served": up.srv.URL, "transport error": deadURL} {
		t.Run(name, func(t *testing.T) {
			env := newNHEnv(t, nhOpts{models: []config.ModelConfig{patternModel("gemini-*", "gemini", url)}})
			recorder := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			env.h.Tracer = tp.Tracer("test")

			env.post(t, "/v1/chat/completions", ceChatBody(secretID, false))
			_ = tp.Shutdown(t.Context())

			var dump strings.Builder
			for _, span := range recorder.Ended() {
				fmt.Fprintf(&dump, "%s %s", span.Name(), span.Status().Description)
				for _, a := range span.Attributes() {
					fmt.Fprintf(&dump, " %s=%s", a.Key, a.Value.Emit())
				}
				for _, ev := range span.Events() {
					fmt.Fprintf(&dump, " %s", ev.Name)
					for _, a := range ev.Attributes {
						fmt.Fprintf(&dump, " %s=%s", a.Key, a.Value.Emit())
					}
				}
			}
			if dump.Len() == 0 {
				t.Fatal("no spans recorded")
			}
			if strings.Contains(dump.String(), secretID) {
				t.Errorf("spans contain the client chosen id: %s", dump.String())
			}
			if strings.Contains(env.logs.String(), secretID) {
				t.Errorf("logs contain the client chosen id:\n%s", env.logs.String())
			}
			if strings.Contains(env.logs.String(), url) {
				t.Errorf("logs contain the upstream URL %s", url)
			}
		})
	}
}

func TestPattern_DiscoveryListsConcreteGrants(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, ceChatJSON(1, 1))
	env := newNHEnv(t, nhOpts{
		models: []config.ModelConfig{
			patternModel("claude-*", "openai", up.srv.URL),
			patternModel("gpt-4o", "openai", up.srv.URL),
		},
		access: accessFor("claude-opus-9", "gpt-4o"),
	})
	app := fiber.New()
	app.Use(auth.Middleware(env.keys, nhHMACSecret))
	app.Get("/v1/models", env.h.ModelsHandler)

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+env.key)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("decode: %v: %s", err, b)
	}
	got := map[string]bool{}
	for _, d := range out.Data {
		got[d.ID] = true
	}
	// The pattern entry is not granted (the key lists concrete ids only), the
	// granted concrete id served by it appears as an item of its own.
	if got["claude-*"] || !got["gpt-4o"] || !got["claude-opus-9"] || len(got) != 2 {
		t.Errorf("listed ids = %v, want gpt-4o and claude-opus-9", got)
	}
}
