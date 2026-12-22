package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

const policyTerm = "Projekt Falke"

var anyPseudonym = regexp.MustCompile(`PII_[A-Z0-9]{2}_[0-9a-f]{24}`)

// usePolicyOnly turns PII on for the rig's org through a stored policy alone:
// PII is off globally, the policy always-masks policyTerm.
func usePolicyOnly(t *testing.T, rig *nativeRig) {
	t.Helper()
	rig.h.PIIEngine = newTestPIIEngine(t)
	rig.h.License = proLicense()
	rig.h.PIIPolicies = NewPIIPolicyCache(globalPolicy(false))
	rig.h.PIIPolicies.Load([]piipolicy.Entry{entry("native-org", "", piipolicy.Policy{
		Enabled:    policyBoolPtr(true),
		AlwaysMask: []piipolicy.Term{{Term: policyTerm, Type: piipolicy.TypeCustom}},
	}, 1)})
}

func termPseudonym(t *testing.T, s string) string {
	t.Helper()
	p := anyPseudonym.FindString(s)
	if p == "" {
		t.Fatalf("no pseudonym in %q", s)
	}
	return p
}

func TestPIIPolicy_NativeMessagesNonStreaming(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := termPseudonym(t, spy.record(r))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"Status of %s: green"}],"usage":{"input_tokens":3,"output_tokens":4}}`, p)
	}))
	usePolicyOnly(t, rig)
	body := `{"model":"native-model","max_tokens":10,"messages":[{"role":"user","content":"How is ` + policyTerm + `?"}]}`
	status, _, resp := rig.do(t, http.MethodPost, "/v1/messages", body, map[string]string{"x-api-key": rig.key})
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, resp)
	}
	if strings.Contains(spy.lastBody(), policyTerm) {
		t.Errorf("the term reached the upstream: %s", spy.lastBody())
	}
	if !strings.Contains(resp, "Status of "+policyTerm+": green") {
		t.Errorf("the client must get the term back: %s", resp)
	}
}

func TestPIIPolicy_NativeMessagesStreamingRestore(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := termPseudonym(t, spy.record(r))
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		sseWrite(w, "message_start", `{"type":"message_start","message":{"id":"m","role":"assistant","content":[],"usage":{"input_tokens":5,"output_tokens":1}}}`)
		sseWrite(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		for _, frag := range []string{"Sent to ", p[:6], p[6:20], p[20:], ". Done"} {
			b, _ := jsonx.Marshal(frag)
			sseWrite(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+string(b)+`}}`)
		}
		sseWrite(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
		sseWrite(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}`)
		sseWrite(w, "message_stop", `{"type":"message_stop"}`)
	}))
	usePolicyOnly(t, rig)
	body := `{"model":"native-model","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"How is ` + policyTerm + `?"}]}`
	status, _, resp := rig.do(t, http.MethodPost, "/v1/messages", body, map[string]string{"x-api-key": rig.key})
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, resp)
	}
	if strings.Contains(spy.lastBody(), policyTerm) {
		t.Errorf("the term reached the upstream: %s", spy.lastBody())
	}
	if anyPseudonym.MatchString(resp) || !strings.Contains(resp, `"text":"`+policyTerm+`"`) {
		t.Errorf("the stream must be restored for the client: %s", resp)
	}
}

func TestPIIPolicy_NativeResponses(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "openai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := termPseudonym(t, spy.record(r))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"r","output":[{"type":"message","content":[{"type":"output_text","text":"Status of %s: green"}]}],"usage":{"input_tokens":3,"output_tokens":4}}`, p)
	}))
	usePolicyOnly(t, rig)
	body := `{"model":"native-model","input":[{"role":"user","content":"How is ` + policyTerm + `?"}]}`
	status, _, resp := rig.do(t, http.MethodPost, "/v1/responses", body, map[string]string{"Authorization": "Bearer " + rig.key})
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, resp)
	}
	if strings.Contains(spy.lastBody(), policyTerm) || !strings.Contains(resp, "Status of "+policyTerm+": green") {
		t.Errorf("upstream %s, client %s", spy.lastBody(), resp)
	}
}

// TestPIIPolicy_SystemHintWithPolicyOnlyPII documents that the system hint
// follows anonymization, whichever level switched PII on.
func TestPIIPolicy_SystemHintWithPolicyOnlyPII(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", hintUpstreamJSON(&spy, `{"content":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	usePolicyOnly(t, rig)
	rig.h.PIISystemHint = true
	body := `{"model":"native-model","max_tokens":5,"system":"Fixed.","messages":[{"role":"user","content":"about ` + policyTerm + `"}]}`
	if status, _, resp := rig.do(t, http.MethodPost, "/v1/messages", body, map[string]string{"x-api-key": rig.key}); status != http.StatusOK {
		t.Fatalf("status %d: %s", status, resp)
	}
	if got := jsonString(t, fieldOf(t, spy.lastBody(), "system")); got != "Fixed.\n\n"+pii.SystemHint {
		t.Errorf("system = %q", got)
	}

	// Another org has no policy: nothing is anonymized and no hint is added.
	rig.h.PIIPolicies.Load(nil)
	if status, _, resp := rig.do(t, http.MethodPost, "/v1/messages", body, map[string]string{"x-api-key": rig.key}); status != http.StatusOK {
		t.Fatalf("status %d: %s", status, resp)
	}
	if got := jsonString(t, fieldOf(t, spy.lastBody(), "system")); got != "Fixed." {
		t.Errorf("without PII the system prompt must stay as sent: %q", got)
	}
}

// TestPIIPolicy_CompileFailureFailsClosed checks that a policy that cannot be
// compiled never lets the original body through to a hop that anonymizes.
func TestPIIPolicy_CompileFailureFailsClosed(t *testing.T) {
	t.Parallel()
	upstream, lastBody, calls := captureUpstream(t, http.StatusOK, `{"choices":[]}`, nil)
	h := piiHandler(t, piiRegistryExternal(t, upstream.URL))
	rules, err := pii.NewRulesDetector(pii.RulesOptions{Checksums: true})
	if err != nil {
		t.Fatalf("rules: %v", err)
	}
	h.PIIEngine = pii.NewEngine(piiTestSecret, []pii.Detector{rules}).
		WithFamilies(pii.Families{Checksums: true}, func(pii.Families) ([]pii.Detector, error) {
			return nil, errors.New("build failed")
		})
	h.License = proLicense()
	h.PIIPolicies = NewPIIPolicyCache(globalPolicy(false))
	h.PIIPolicies.Load([]piipolicy.Entry{entry("org-1", "", piipolicy.Policy{
		Enabled: policyBoolPtr(true), Rules: &piipolicy.RulesPolicy{IPAddresses: policyBoolPtr(true)},
	}, 1)})

	env := newPreviewEnv(t, h)
	status, _, body := env.post(t, "/v1/chat/completions", chatBody("ext-model", "mail "+piiTestEmail))
	if status == http.StatusOK || strings.Contains(string(*lastBody), piiTestEmail) {
		t.Errorf("status %d, upstream saw %q; the request must fail closed: %s", status, *lastBody, body)
	}
	if *calls != 0 {
		t.Errorf("upstream calls = %d, want 0", *calls)
	}
}

// TestNewPIIFilter_ErrorReturnsNoFilter checks that a setup failure yields no
// usable filter, only the error.
func TestNewPIIFilter_ErrorReturnsNoFilter(t *testing.T) {
	t.Parallel()
	rules, err := pii.NewRulesDetector(pii.RulesOptions{Checksums: true})
	if err != nil {
		t.Fatalf("rules: %v", err)
	}
	h := NewProxyHandler(&Registry{models: map[string]*Model{}, aliases: map[string]string{}}, nil)
	h.PIIEngine = pii.NewEngine(piiTestSecret, []pii.Detector{rules}).
		WithFamilies(pii.Families{Checksums: true}, func(pii.Families) ([]pii.Detector, error) {
			return nil, errors.New("build failed")
		})
	h.License = proLicense()
	h.PIIPolicies = NewPIIPolicyCache(globalPolicy(false))
	h.PIIPolicies.Load([]piipolicy.Entry{entry("org-1", "", piipolicy.Policy{
		Enabled: policyBoolPtr(true), Rules: &piipolicy.RulesPolicy{IPAddresses: policyBoolPtr(true)},
	}, 1)})
	f, ferr := h.newPIIFilter(&auth.KeyInfo{OrgID: "org-1"})
	if ferr == nil || f != nil {
		t.Errorf("filter = %v, err = %v; want no filter and an error", f, ferr)
	}
}

// TestPIIPolicyCache_ReloadDropsStaleSnapshot checks that a reload whose read
// began earlier cannot replace the state of a later one.
func TestPIIPolicyCache_ReloadDropsStaleSnapshot(t *testing.T) {
	t.Parallel()
	c := NewPIIPolicyCache(globalPolicy(false))
	on := []piipolicy.Entry{entry("o1", "", piipolicy.Policy{Enabled: policyBoolPtr(true)}, 2)}
	off := []piipolicy.Entry{entry("o1", "", piipolicy.Policy{}, 1)}

	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- c.Reload(context.Background(), func(context.Context) ([]piipolicy.Entry, error) {
			<-release // a slow reader that saw the older state
			return off, nil
		})
	}()
	// Wait until the slow reload has taken its sequence number.
	for c.seq.Load() == 0 {
		runtime.Gosched()
	}
	if err := c.Reload(context.Background(), func(context.Context) ([]piipolicy.Entry, error) { return on, nil }); err != nil {
		t.Fatalf("fast reload: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("slow reload: %v", err)
	}
	if !c.Resolve("o1", "", true).Enabled {
		t.Error("the older snapshot replaced the newer one")
	}

	failing := errors.New("db down")
	if err := c.Reload(context.Background(), func(context.Context) ([]piipolicy.Entry, error) { return nil, failing }); !errors.Is(err, failing) {
		t.Errorf("err = %v, want the fetch error", err)
	}
	if !c.Resolve("o1", "", true).Enabled {
		t.Error("a failed reload must keep the installed snapshot")
	}
}
