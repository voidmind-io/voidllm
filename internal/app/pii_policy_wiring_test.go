package app

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

const piiPolicyEmail = "jane.doe@piiwiring.example"

// piiPolicyUpstream records the last request body it received.
type piiPolicyUpstream struct {
	mu   sync.Mutex
	body string
}

func (u *piiPolicyUpstream) last() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.body
}

// newPIIPolicyApp builds an application whose only model forces PII filtering on
// (pii_filter: true), with the PII engine and policy cache wired exactly as
// New wires them from cfg. entries are the stored policies.
func newPIIPolicyApp(t *testing.T, cfg config.PIIConfig, entries []piipolicy.Entry, licensed bool) (*Application, *piiPolicyUpstream) {
	t.Helper()
	up := &piiPolicyUpstream{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		up.mu.Lock()
		up.body = string(b)
		up.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[]}`))
	}))
	t.Cleanup(srv.Close)

	yes := true
	reg, err := proxy.NewRegistry([]config.ModelConfig{{
		Name: "test-model", Provider: "vllm", BaseURL: srv.URL, APIKey: "k", PIIFilter: &yes,
	}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	a := newTunnelTestApp(t, srv.URL, 0, 0, config.ProxyConfig{})
	engine, err := buildPIIEngine(bytes.Repeat([]byte{7}, 32), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("buildPIIEngine: %v", err)
	}
	t.Cleanup(engine.Close)
	policies := proxy.NewPIIPolicyCache(globalPIIPolicy(cfg))
	policies.Load(entries)

	h := proxy.NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.PIIEngine = engine
	h.PIIPolicies = policies
	h.License = license.NewHolder(license.Verify("", licensed))
	a.proxyHandler = h
	a.setupRoutes()
	return a, up
}

func piiPolicyRequest(t *testing.T, a *Application) {
	t.Helper()
	key := issueTunnelTestKey(t, a, auth.KeyInfo{ID: "key-w", OrgID: "org-1", Role: "member"})
	status, _, body := previewRequest(t, a.proxyApp, "/v1/chat/completions", key,
		`{"model":"test-model","messages":[{"role":"user","content":"mail `+piiPolicyEmail+`"}]}`)
	if status != http.StatusOK {
		t.Fatalf("status = %d, body %s", status, body)
	}
}

// TestPIIWiring_ExistingInstallIsUnchanged is the regression for installs that
// configure no PII: the engine now exists, but no request is anonymized.
func TestPIIWiring_ExistingInstallIsUnchanged(t *testing.T) {
	t.Parallel()
	a, up := newPIIPolicyApp(t, config.PIIConfig{}, nil, true)
	piiPolicyRequest(t, a)
	if !strings.Contains(up.last(), piiPolicyEmail) {
		t.Errorf("nothing configured, yet the upstream body was changed: %s", up.last())
	}
}

func TestPIIWiring_GlobalEnabled(t *testing.T) {
	t.Parallel()
	a, up := newPIIPolicyApp(t, config.PIIConfig{Enabled: boolPtr(true), Action: "pseudonymize"}, nil, false)
	piiPolicyRequest(t, a)
	if strings.Contains(up.last(), piiPolicyEmail) {
		t.Errorf("global PII is on, yet the email reached the upstream: %s", up.last())
	}
}

func TestPIIWiring_OrgPolicyTurnsOnWhileGlobalIsOff(t *testing.T) {
	t.Parallel()
	entries := []piipolicy.Entry{{
		OrgID: "org-1",
		Layer: piipolicy.Layer{Policy: piipolicy.Policy{Enabled: boolPtr(true)}, Version: 1},
	}}
	a, up := newPIIPolicyApp(t, config.PIIConfig{}, entries, true)
	piiPolicyRequest(t, a)
	if strings.Contains(up.last(), piiPolicyEmail) {
		t.Errorf("the org policy is on, yet the email reached the upstream: %s", up.last())
	}

	// The same stored policy stays in force without the license.
	a, up = newPIIPolicyApp(t, config.PIIConfig{}, entries, false)
	piiPolicyRequest(t, a)
	if strings.Contains(up.last(), piiPolicyEmail) {
		t.Errorf("without the license the stored policy must stay in force: %s", up.last())
	}
}

// TestBuildPIIEngine_DisabledSkipsCustomPatterns checks that a configuration
// that only matters while PII is on cannot stop an install that leaves PII off.
func TestBuildPIIEngine_DisabledSkipsCustomPatterns(t *testing.T) {
	t.Parallel()
	cfg := config.PIIConfig{Patterns: []config.PIIPatternConfig{{Type: "X", Regexp: "("}}}
	engine, err := buildPIIEngine(bytes.Repeat([]byte{7}, 32), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("buildPIIEngine with PII off: %v", err)
	}
	engine.Close()
	cfg.Enabled = boolPtr(true)
	if _, err := buildPIIEngine(bytes.Repeat([]byte{7}, 32), cfg, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
		t.Error("an invalid pattern must still fail startup while PII is on")
	}
}

func TestGlobalPIIPolicy(t *testing.T) {
	t.Parallel()
	g := globalPIIPolicy(config.PIIConfig{})
	if g.Enabled || !g.Rules.Checksums || !g.Rules.GermanIDs || !g.Rules.Names || g.Rules.IPAddresses {
		t.Errorf("default global policy = %+v", g)
	}
	if g.NER.MinScore != 0.5 || g.NER.CommonWordMinScore != 0.9 || !g.NER.ContextRule {
		t.Errorf("default NER thresholds = %+v", g.NER)
	}
	cfg := config.PIIConfig{Enabled: boolPtr(true)}
	cfg.NER.MinScore = 0.6
	cfg.NER.Enabled = true
	cfg.NER.NeverMask = []string{"Schneider"}
	cfg.Rules.IPAddresses = boolPtr(true)
	g = globalPIIPolicy(cfg)
	if !g.Enabled || g.NER.MinScore != 0.6 || len(g.NeverMask) != 1 || !g.Rules.IPAddresses {
		t.Errorf("configured global policy = %+v", g)
	}
}

// TestPIIWiring_NERKnobsIgnoredWhileNEROff is the regression for installs
// that carry settings.pii.ner.* values without enabling NER: they were ignored
// before and must not block or change requests now.
func TestPIIWiring_NERKnobsIgnoredWhileNEROff(t *testing.T) {
	t.Parallel()
	cfg := config.PIIConfig{Enabled: boolPtr(true), Action: "pseudonymize"}
	cfg.NER.NeverMask = []string{""} // invalid, but NER is off
	cfg.NER.MinScore = 5
	a, up := newPIIPolicyApp(t, cfg, nil, true)
	piiPolicyRequest(t, a)
	if strings.Contains(up.last(), piiPolicyEmail) {
		t.Errorf("global PII is on, the email must be masked: %s", up.last())
	}
	if g := globalPIIPolicy(cfg); len(g.NeverMask) != 0 {
		t.Errorf("ner.never_mask must not reach the policy while NER is off: %v", g.NeverMask)
	}
}

// TestGlobalPIIPolicy_ModelDetection follows the start condition of the helper.
func TestGlobalPIIPolicy_ModelDetection(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ pii, ner, want bool }{
		{true, true, true}, {true, false, false}, {false, true, false}, {false, false, false},
	} {
		cfg := config.PIIConfig{Enabled: boolPtr(tt.pii)}
		cfg.NER.Enabled = tt.ner
		if got := globalPIIPolicy(cfg).ModelDetection; got != tt.want {
			t.Errorf("pii=%v ner=%v: ModelDetection = %v, want %v", tt.pii, tt.ner, got, tt.want)
		}
	}
}
