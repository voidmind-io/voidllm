package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

var policyHMACSecret = []byte("pii-policy-handler-hmac-secret-01")

// proLicense is a license holder that grants every feature, PII governance
// included.
func proLicense() *license.Holder { return license.NewHolder(license.Verify("", true)) }

func policyBoolPtr(b bool) *bool { return &b }

// entry builds a stored policy entry; teamID is empty for an org policy.
func entry(orgID, teamID string, p piipolicy.Policy, version int) piipolicy.Entry {
	return piipolicy.Entry{OrgID: orgID, TeamID: teamID, Layer: piipolicy.Layer{Policy: p, Version: version}}
}

// policyRig is a proxy handler behind the real auth middleware with an
// external (anonymized by default) upstream that records what it receives.
type policyRig struct {
	app      *fiber.App
	h        *ProxyHandler
	lastBody *[]byte
	calls    *int32
	keys     *cache.Cache[string, auth.KeyInfo]
}

func newPolicyRig(t *testing.T, global piipolicy.Global, lic *license.Holder, entries []piipolicy.Entry) *policyRig {
	t.Helper()
	upstream, lastBody, calls := captureUpstream(t, http.StatusOK,
		`{"id":"c","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"ok"}}]}`,
		map[string]string{"Content-Type": "application/json"})
	h := piiHandler(t, piiRegistryExternal(t, upstream.URL))
	cacheP := NewPIIPolicyCache(global)
	cacheP.Load(entries)
	h.PIIPolicies = cacheP
	h.License = lic

	keys := cache.New[string, auth.KeyInfo]()
	app := fiber.New()
	app.Use(auth.Middleware(keys, policyHMACSecret))
	app.All("/v1/*", h.Handle)
	return &policyRig{app: app, h: h, lastBody: lastBody, calls: calls, keys: keys}
}

// key registers a user key of orgID and teamID and returns the raw key.
func (r *policyRig) key(t *testing.T, orgID, teamID string) string {
	t.Helper()
	raw, err := keygen.Generate(keygen.KeyTypeUser)
	if err != nil {
		t.Fatalf("keygen.Generate: %v", err)
	}
	r.keys.Set(keygen.Hash(raw, policyHMACSecret), auth.KeyInfo{
		ID: "key-" + orgID + teamID, KeyType: keygen.KeyTypeUser, OrgID: orgID, TeamID: teamID, Role: auth.RoleMember,
	})
	return raw
}

// send posts a chat request with content and returns the body the upstream
// received.
func (r *policyRig) send(t *testing.T, rawKey, content string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(chatBody("ext-model", content)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+rawKey)
	resp, err := r.app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", resp.StatusCode, body)
	}
	return string(*r.lastBody)
}

func globalPolicy(enabled bool) piipolicy.Global {
	return piipolicy.Global{
		Enabled: enabled,
		Rules:   piipolicy.Rules{Checksums: true, GermanIDs: true, Names: true},
		NER:     piipolicy.NER{MinScore: 0.5, CommonWordMinScore: 0.9, ContextRule: true},
	}
}

func TestPIIPolicies_Resolution(t *testing.T) {
	t.Parallel()
	enabled := piipolicy.Policy{Enabled: policyBoolPtr(true)}
	tests := []struct {
		name       string
		global     bool
		lic        *license.Holder
		entries    []piipolicy.Entry
		org, team  string
		wantMasked bool
	}{
		{name: "nothing configured, no anonymization", global: false, lic: proLicense(), org: "o1", team: "t1"},
		{name: "global enabled, no policies", global: true, lic: proLicense(), org: "o1", team: "t1", wantMasked: true},
		{name: "global enabled without a license", global: true, lic: license.NewHolder(license.Verify("", false)), org: "o1", wantMasked: true},
		{
			name: "org enables", global: false, lic: proLicense(), org: "o1",
			entries: []piipolicy.Entry{entry("o1", "", enabled, 1)}, wantMasked: true,
		},
		{
			name: "org policy of another org", global: false, lic: proLicense(), org: "o2",
			entries: []piipolicy.Entry{entry("o1", "", enabled, 1)},
		},
		{
			name: "org policy ignored without the feature", global: false, lic: license.NewHolder(license.Verify("", false)), org: "o1",
			entries: []piipolicy.Entry{entry("o1", "", enabled, 1)},
		},
		{
			name: "team enables for its own members", global: false, lic: proLicense(), org: "o1", team: "t1",
			entries: []piipolicy.Entry{entry("o1", "t1", enabled, 1)}, wantMasked: true,
		},
		{
			name: "team policy does not reach other teams", global: false, lic: proLicense(), org: "o1", team: "t2",
			entries: []piipolicy.Entry{entry("o1", "t1", enabled, 1)},
		},
		{
			name: "team policy does not reach keys without a team", global: false, lic: proLicense(), org: "o1",
			entries: []piipolicy.Entry{entry("o1", "t1", enabled, 1)},
		},
		{
			name: "org policy reaches every team of the org", global: false, lic: proLicense(), org: "o1", team: "t9",
			entries: []piipolicy.Entry{entry("o1", "", enabled, 1)}, wantMasked: true,
		},
		{
			name: "org cannot switch PII off below the global floor", global: true, lic: proLicense(), org: "o1",
			entries: []piipolicy.Entry{entry("o1", "", piipolicy.Policy{Enabled: policyBoolPtr(false)}, 1)}, wantMasked: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rig := newPolicyRig(t, globalPolicy(tt.global), tt.lic, tt.entries)
			key := rig.key(t, tt.org, tt.team)
			got := rig.send(t, key, "contact "+piiTestEmail+" please")
			masked := !strings.Contains(got, piiTestEmail)
			if masked != tt.wantMasked {
				t.Errorf("masked = %v, want %v; upstream body: %s", masked, tt.wantMasked, got)
			}
			if tt.wantMasked && !piiPseudonymPattern.MatchString(got) {
				t.Errorf("no pseudonym in upstream body: %s", got)
			}
		})
	}
}

func TestPIIPolicies_AlwaysMaskTerm(t *testing.T) {
	t.Parallel()
	entries := []piipolicy.Entry{entry("o1", "", piipolicy.Policy{
		Enabled:    policyBoolPtr(true),
		AlwaysMask: []piipolicy.Term{{Term: "Projekt Falke", Type: piipolicy.TypeCustom}},
	}, 1)}
	rig := newPolicyRig(t, globalPolicy(false), proLicense(), entries)
	got := rig.send(t, rig.key(t, "o1", ""), "Status von Projekt Falke bitte")
	if strings.Contains(got, "Projekt Falke") {
		t.Errorf("always_mask term reached the upstream: %s", got)
	}

	other := rig.send(t, rig.key(t, "o2", ""), "Status von Projekt Falke bitte")
	if !strings.Contains(other, "Projekt Falke") {
		t.Errorf("another org must not be affected: %s", other)
	}
}

func TestPIIPolicies_ReloadTakesEffect(t *testing.T) {
	t.Parallel()
	rig := newPolicyRig(t, globalPolicy(false), proLicense(), nil)
	key := rig.key(t, "o1", "")
	if got := rig.send(t, key, "mail "+piiTestEmail); !strings.Contains(got, piiTestEmail) {
		t.Fatalf("before the policy existed the body must pass: %s", got)
	}
	rig.h.PIIPolicies.Load([]piipolicy.Entry{entry("o1", "", piipolicy.Policy{Enabled: policyBoolPtr(true)}, 1)})
	if got := rig.send(t, key, "mail "+piiTestEmail); strings.Contains(got, piiTestEmail) {
		t.Fatalf("after Load the policy must apply: %s", got)
	}
	rig.h.PIIPolicies.Load(nil)
	if got := rig.send(t, key, "mail "+piiTestEmail); !strings.Contains(got, piiTestEmail) {
		t.Fatalf("after the policy was removed the body must pass: %s", got)
	}
}

func TestPIIPolicyCacheResolve(t *testing.T) {
	t.Parallel()
	g := globalPolicy(false)
	c := NewPIIPolicyCache(g)
	c.Load([]piipolicy.Entry{
		entry("o1", "", piipolicy.Policy{Enabled: policyBoolPtr(true)}, 4),
		entry("o1", "t1", piipolicy.Policy{Rules: &piipolicy.RulesPolicy{IPAddresses: policyBoolPtr(true)}}, 2),
	})
	if c.Len() != 2 {
		t.Errorf("Len = %d, want 2", c.Len())
	}
	team := c.Resolve("o1", "t1", true)
	if !team.Enabled || !team.Rules.IPAddresses || team.OrgVersion != 4 || team.TeamVersion != 2 || team.Scope != piipolicy.ScopeTeam {
		t.Errorf("team effective = %+v", team)
	}
	org := c.Resolve("o1", "t2", true)
	if !org.Enabled || org.Rules.IPAddresses || org.Scope != piipolicy.ScopeOrg {
		t.Errorf("org effective = %+v", org)
	}
	if c.Resolve("o2", "", true).Enabled {
		t.Error("an org without a policy resolves to the global policy")
	}
	if c.Resolve("o1", "t1", false).Enabled {
		t.Error("without the license the stored policies are ignored")
	}
	if c.Resolve("other-org", "t1", true).Scope != piipolicy.ScopeGlobal {
		t.Error("a team policy applies only inside its own org")
	}
	if fmt.Sprint(c.Global()) != fmt.Sprint(g) {
		t.Error("Global must return the configured floor")
	}
}

// TestPIIPreview_UsesEffectivePolicy checks that the preview shows what the
// caller's effective policy does: nothing without a policy, the always_mask
// term with one, and nothing again when the license lapses.
func TestPIIPreview_UsesEffectivePolicy(t *testing.T) {
	upstream, _, calls := captureUpstream(t, http.StatusOK, `{}`, nil)
	h := piiHandler(t, piiRegistryExternal(t, upstream.URL))
	h.License = proLicense()
	h.PIIPolicies = NewPIIPolicyCache(globalPolicy(false))
	env := newPreviewEnv(t, h)
	body := chatBody("ext-model", "Status von Projekt Falke und "+piiTestEmail)

	status, _, raw := env.post(t, previewPath, body)
	if got := decodePreview(t, status, raw); got.Applies || got.Reason != PIIPreviewReasonDisabled {
		t.Fatalf("without a policy the preview must report disabled: %s", raw)
	}

	h.PIIPolicies.Load([]piipolicy.Entry{entry("org-1", "", piipolicy.Policy{
		Enabled:    policyBoolPtr(true),
		AlwaysMask: []piipolicy.Term{{Term: "Projekt Falke", Type: piipolicy.TypeCustom}},
	}, 1)})
	status, _, raw = env.post(t, previewPath, body)
	got := decodePreview(t, status, raw)
	if !got.Applies || strings.Contains(got.Messages[0].Text, "Projekt Falke") || strings.Contains(got.Messages[0].Text, piiTestEmail) {
		t.Fatalf("with the policy the preview must mask term and email: %s", raw)
	}

	h.License = license.NewHolder(license.Verify("", false))
	status, _, raw = env.post(t, previewPath, body)
	if got := decodePreview(t, status, raw); got.Applies {
		t.Fatalf("without the license the stored policy must be ignored: %s", raw)
	}
	if atomic.LoadInt32(calls) != 0 {
		t.Error("the preview reached the upstream")
	}
}
