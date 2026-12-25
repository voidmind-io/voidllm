// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// syncLog is a log sink that is safe to write from request goroutines.
type syncLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// traced gives h a tracer that records into memory and a debug log.
func traced(t *testing.T, h *ProxyHandler, sampler sdktrace.Sampler) (*tracetest.InMemoryExporter, *syncLog) {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp), sdktrace.WithSampler(sampler))
	t.Cleanup(func() {
		if err := tp.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown tracer provider: %v", err)
		}
	})
	logs := &syncLog{}
	h.Tracer = tp.Tracer("test")
	h.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return exp, logs
}

// spansNamed returns the exported spans called name.
func spansNamed(exp *tracetest.InMemoryExporter, name string) tracetest.SpanStubs {
	var out tracetest.SpanStubs
	for _, s := range exp.GetSpans() {
		if s.Name == name {
			out = append(out, s)
		}
	}
	return out
}

// spanAttrs returns the attributes of s as strings.
func spanAttrs(s tracetest.SpanStub) map[string]string {
	out := map[string]string{}
	for _, kv := range s.Attributes {
		out[string(kv.Key)] = kv.Value.String()
	}
	return out
}

// onePIISpan returns the only pii.filter span and checks that it is a child of
// proxy.handle.
func onePIISpan(t *testing.T, exp *tracetest.InMemoryExporter) tracetest.SpanStub {
	t.Helper()
	got := spansNamed(exp, piiSpanName)
	if len(got) != 1 {
		t.Fatalf("pii.filter spans = %d, want 1", len(got))
	}
	roots := spansNamed(exp, "proxy.handle")
	if len(roots) != 1 {
		t.Fatalf("proxy.handle spans = %d, want 1", len(roots))
	}
	if got[0].Parent.SpanID() != roots[0].SpanContext.SpanID() {
		t.Errorf("pii.filter is not a child of proxy.handle")
	}
	if got[0].EndTime.Before(got[0].StartTime) {
		t.Errorf("span ends before it starts")
	}
	return got[0]
}

// requireNoContent fails when anything exported or logged holds one of the
// forbidden strings or a pseudonym.
func requireNoContent(t *testing.T, exp *tracetest.InMemoryExporter, logs *syncLog, forbidden ...string) {
	t.Helper()
	var all strings.Builder
	for _, s := range exp.GetSpans() {
		fmt.Fprintf(&all, "%s %v %s", s.Name, s.Status, s.Status.Description)
		for _, kv := range s.Attributes {
			fmt.Fprintf(&all, " %s=%s", kv.Key, kv.Value.String())
		}
		for _, e := range s.Events {
			fmt.Fprintf(&all, " %s", e.Name)
			for _, kv := range e.Attributes {
				fmt.Fprintf(&all, " %s=%s", kv.Key, kv.Value.String())
			}
		}
		all.WriteByte('\n')
	}
	all.WriteString(logs.String())
	text := all.String()
	for _, f := range forbidden {
		if strings.Contains(text, f) {
			t.Errorf("spans or logs hold %q", f)
		}
	}
	if m := regexp.MustCompile(`PII_[A-Z]{2}_[0-9a-f]{8}`).FindString(text); m != "" {
		t.Errorf("spans or logs hold a pseudonym %q", m)
	}
}

const tracedEmail = "traced.person@example.com"

func postTo(t *testing.T, h *ProxyHandler, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := testApp(t, h).Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer closeBody(t, resp.Body)
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(b)
}

func TestPIITrace_ResultPerEndpoint(t *testing.T) {
	t.Parallel()

	chat := func(content string) string {
		return `{"model":"m","messages":[{"role":"user","content":` + content + `}]}`
	}
	messages := func(content string) string {
		return `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":` + content + `}]}`
	}
	responses := func(content string) string { return `{"model":"m","input":` + content + `}` }

	endpoints := []struct {
		name, path, provider, reply, image string
		body                               func(string) string
	}{
		{
			"chat", "/v1/chat/completions", "openai", okChatResponse,
			`[` + piiAttachmentImage + `]`, chat,
		},
		{
			"messages", "/v1/messages", "anthropic",
			`{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`,
			`[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]`, messages,
		},
		{
			"responses", "/v1/responses", "openai",
			`{"id":"r","object":"response","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`,
			`[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="}]}]`, responses,
		},
	}
	for _, ep := range endpoints {
		cases := []struct {
			name, content, result, code, emails string
			status                              int
		}{
			{"masked", `"write to ` + tracedEmail + ` and ` + tracedEmail + `"`, piiResultMasked, "", "2", http.StatusOK},
			{"clean", `"nothing personal here"`, piiResultClean, "", "0", http.StatusOK},
			{"refused", ep.image, piiResultRefused, "attachments_not_anonymizable", "", http.StatusBadRequest},
		}
		for _, tc := range cases {
			t.Run(ep.name+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				srv, _, _ := captureUpstream(t, http.StatusOK, ep.reply, map[string]string{"Content-Type": "application/json"})
				h := piiChainHandler(t, &Model{Name: "m", Provider: ep.provider, Type: "chat", BaseURL: srv.URL, APIKey: "k"})
				exp, logs := traced(t, h, sdktrace.AlwaysSample())

				status, body := postTo(t, h, ep.path, ep.body(tc.content))
				if status != tc.status {
					t.Fatalf("status = %d, want %d; body %s", status, tc.status, body)
				}
				span := onePIISpan(t, exp)
				got := spanAttrs(span)
				want := map[string]string{
					"pii.result":               tc.result,
					"pii.policy_level":         piipolicy.ScopeGlobal,
					"pii.name_recognition.ran": "false",
				}
				if tc.code != "" {
					want["pii.error_code"] = tc.code
					if span.Status.Code != codes.Error || span.Status.Description != tc.code {
						t.Errorf("status = %+v, want error %s", span.Status, tc.code)
					}
				} else {
					want["pii.replacements.email"] = tc.emails
					want["pii.replacements.name"] = "0"
					if span.Status.Code != codes.Unset {
						t.Errorf("status = %+v, want unset", span.Status)
					}
				}
				for k, v := range want {
					if got[k] != v {
						t.Errorf("%s = %q, want %q (all: %v)", k, got[k], v, got)
					}
				}
				wantLen := len(want)
				if tc.code == "" {
					wantLen += 10 // the other replacement types
				}
				if len(got) != wantLen {
					t.Errorf("attributes = %v, want %d of them", got, wantLen)
				}
				requireNoContent(t, exp, logs, tracedEmail, "nothing personal", "iVBORw0KGgo")
			})
		}
	}
}

func TestPIITrace_OneSpanAcrossHops(t *testing.T) {
	t.Parallel()

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	ok, _, _ := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})

	external := func(name, url, next string) *Model {
		return &Model{Name: name, Provider: "openai", Type: "chat", BaseURL: url, APIKey: "k", FallbackModelName: next}
	}
	private := func(name, url string) *Model {
		return &Model{Name: name, Provider: "vllm", Type: "chat", BaseURL: url, APIKey: "k", destPrivate: true}
	}
	for _, tc := range []struct {
		name, content, result string
		models                []*Model
	}{
		{
			"two pseudonymizing hops", `"mail ` + tracedEmail + `"`, piiResultMasked,
			[]*Model{external("a", failing.URL, "b"), external("b", failing.URL, "c"), external("c", ok.URL, "")},
		},
		{
			"refused hop, private fallback", `[` + piiAttachmentImage + `]`, piiResultRefused,
			[]*Model{external("a", ok.URL, "b"), private("b", ok.URL)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := piiChainHandler(t, tc.models...)
			exp, logs := traced(t, h, sdktrace.AlwaysSample())
			status, body := postTo(t, h, "/v1/chat/completions",
				`{"model":"a","messages":[{"role":"user","content":`+tc.content+`}]}`)
			if status != http.StatusOK {
				t.Fatalf("status = %d: %s", status, body)
			}
			if got := spanAttrs(onePIISpan(t, exp)); got["pii.result"] != tc.result {
				t.Errorf("attributes = %v, want result %s", got, tc.result)
			}
			requireNoContent(t, exp, logs, tracedEmail)
		})
	}
}

func TestPIITrace_PolicyLevelAndTerms(t *testing.T) {
	t.Parallel()

	const orgTerm, teamTerm = "Zylkorp Holding", "Projekt Nachtfalter"
	entries := []piipolicy.Entry{
		entry("o1", "", piipolicy.Policy{Enabled: policyBoolPtr(true), AlwaysMask: []piipolicy.Term{{Term: orgTerm, Type: piipolicy.TypeOrg}}}, 1),
		entry("o1", "t1", piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: teamTerm, Type: piipolicy.TypeCustom}}}, 1),
	}
	for _, tc := range []struct{ name, org, team, level, orgs, custom string }{
		{"org", "o1", "other", piipolicy.ScopeOrg, "1", "0"},
		{"team", "o1", "t1", piipolicy.ScopeTeam, "1", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPolicyRig(t, globalPolicy(false), proLicense(), entries)
			exp, logs := traced(t, rig.h, sdktrace.AlwaysSample())
			sent := rig.send(t, rig.key(t, tc.org, tc.team), orgTerm+" runs "+teamTerm)
			got := spanAttrs(onePIISpan(t, exp))
			for k, v := range map[string]string{
				"pii.policy_level":        tc.level,
				"pii.replacements.org":    tc.orgs,
				"pii.replacements.custom": tc.custom,
			} {
				if got[k] != v {
					t.Errorf("%s = %q, want %q (sent %s)", k, got[k], v, sent)
				}
			}
			requireNoContent(t, exp, logs, orgTerm, teamTerm, "Zylkorp", "Nachtfalter")
		})
	}
}

func TestPIITrace_NameRecognition(t *testing.T) {
	t.Parallel()

	helper := startNER(t, 2*time.Second, nil)
	upstream, _, _ := echoUpstream(t)
	h := nerHandler(t, helper, piiRegistryExternal(t, upstream.URL))
	exp, logs := traced(t, h, sdktrace.AlwaysSample())
	keys := cache.New[string, auth.KeyInfo]()
	raw, err := keygen.Generate(keygen.KeyTypeUser)
	if err != nil {
		t.Fatal(err)
	}
	keys.Set(keygen.Hash(raw, policyHMACSecret), auth.KeyInfo{ID: "k", OrgID: "o1", Role: auth.RoleMember})
	app := fiber.New()
	app.Use(auth.Middleware(keys, policyHMACSecret))
	app.All("/v1/*", h.Handle)

	send := func(wantStatus int) map[string]string {
		t.Helper()
		exp.Reset()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(chatBody("ext-model", "Bitte Frieda Quast anrufen")))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+raw)
		resp, err := app.Test(req, testTimeout)
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		defer closeBody(t, resp.Body)
		if resp.StatusCode != wantStatus {
			t.Fatalf("status = %d, want %d", resp.StatusCode, wantStatus)
		}
		return spanAttrs(onePIISpan(t, exp))
	}

	for _, want := range []string{"miss", "hit"} {
		got := send(http.StatusOK)
		if got["pii.name_recognition.ran"] != "true" || got["pii.name_recognition.cache"] != want ||
			got["pii.name_recognition.duration_ms"] == "" || got["pii.replacements.name"] != "1" {
			t.Errorf("attributes = %v, want cache %s", got, want)
		}
		requireNoContent(t, exp, logs, "Frieda", "Quast")
	}

	if err := helper.sup.Stop(t.Context()); err != nil {
		t.Fatalf("stop helper: %v", err)
	}
	got := send(http.StatusServiceUnavailable)
	if got["pii.result"] != piiResultRefused || got["pii.error_code"] != "pii_detector_unavailable" ||
		got["pii.name_recognition.ran"] != "true" {
		t.Errorf("attributes = %v", got)
	}
	requireNoContent(t, exp, logs, "Frieda", "Quast")
}

func TestPIITrace_NoSpan(t *testing.T) {
	t.Parallel()

	srv, _, _ := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})

	t.Run("not sampled", func(t *testing.T) {
		t.Parallel()
		h := piiHandler(t, piiRegistryExternal(t, srv.URL))
		exp, _ := traced(t, h, sdktrace.NeverSample())
		if status, body := postTo(t, h, "/v1/chat/completions", chatBody("ext-model", tracedEmail)); status != http.StatusOK {
			t.Fatalf("status = %d: %s", status, body)
		}
		if n := len(exp.GetSpans()); n != 0 {
			t.Errorf("spans = %d, want none", n)
		}
	})
	t.Run("preview", func(t *testing.T) {
		t.Parallel()
		h := piiHandler(t, piiRegistryExternal(t, srv.URL))
		exp, _ := traced(t, h, sdktrace.AlwaysSample())
		env := newPreviewEnv(t, h)
		if status, _, body := env.post(t, previewPath, chatBody("ext-model", tracedEmail)); status != http.StatusOK {
			t.Fatalf("status = %d: %s", status, body)
		}
		if n := len(spansNamed(exp, piiSpanName)); n != 0 {
			t.Errorf("pii.filter spans = %d, want none", n)
		}
	})
}

// BenchmarkHandle_PII measures a pseudonymized request with tracing off.
func BenchmarkHandle_PII(b *testing.B) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, okChatResponse); err != nil {
			b.Error(err)
		}
	}))
	b.Cleanup(upstream.Close)
	m := &Model{Name: "m", Provider: "openai", Type: "chat", BaseURL: upstream.URL, APIKey: "k"}
	reg := &Registry{models: map[string]*Model{"m": m}, aliases: map[string]string{}}
	reg.rebuildSorted()
	h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.PIIEngine = newTestPIIEngine(b)
	app := fiber.New()
	app.All("/v1/*", h.Handle)
	body := chatBody("m", "write to "+tracedEmail+" about the meeting")

	b.ReportAllocs()
	for b.Loop() {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req, testTimeout)
		if err != nil {
			b.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

// panicMarker stands for request text inside a panic value.
const panicMarker = "Zylkorp-inside-a-panic"

// The span counts what the statistics count: the last upstream request built.
func TestPIITrace_CountsOfTheLastBuiltRequest(t *testing.T) {
	t.Parallel()

	const (
		kept     = "kept.person@example.com"
		droppedA = "first.stop@example.com"
		droppedB = "second.stop@example.com"
	)
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			first func(failingURL string) *Model
		}{
			{"first hop answers with an error", func(url string) *Model {
				return &Model{Name: "a", Provider: "openai", Type: "chat", BaseURL: url, APIKey: "k", FallbackModelName: "b"}
			}},
			// Without a signer the request of the first hop is built and counted,
			// but signing it fails and it is never sent.
			{"first hop cannot be signed", func(url string) *Model {
				return &Model{Name: "a", Provider: "bedrock", Type: "chat", BaseURL: url, Region: "eu-central-1",
					BedrockModelID: "eu.model-v1:0", BedrockAuth: "iam", FallbackModelName: "b"}
			}},
		} {
			t.Run(fmt.Sprintf("%s stream=%v", tc.name, stream), func(t *testing.T) {
				t.Parallel()
				failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
				}))
				t.Cleanup(failing.Close)
				reply, contentType := okChatResponse, "application/json"
				if stream {
					reply, contentType = "data: [DONE]\n\n", "text/event-stream"
				}
				upstream, lastBody, _ := captureUpstream(t, http.StatusOK, reply, map[string]string{"Content-Type": contentType})
				h := piiChainHandler(t, tc.first(failing.URL), &Model{
					Name: "b", Provider: "openai", Type: "chat", BaseURL: upstream.URL, APIKey: "k", DropParams: []string{"stop"},
				})
				exp, logs := traced(t, h, sdktrace.AlwaysSample())

				status, body := postTo(t, h, "/v1/chat/completions", fmt.Sprintf(
					`{"model":"a","stream":%v,"stop":["%s","%s"],"messages":[{"role":"user","content":"%s"}]}`,
					stream, droppedA, droppedB, kept))
				if status != http.StatusOK {
					t.Fatalf("status = %d: %s", status, body)
				}
				if strings.Contains(string(*lastBody), `"stop"`) {
					t.Fatalf("upstream body keeps stop: %s", *lastBody)
				}
				span := onePIISpan(t, exp)
				got := spanAttrs(span)
				if got["pii.result"] != piiResultMasked || got["pii.replacements.email"] != "1" {
					t.Errorf("attributes = %v, want one email", got)
				}
				requireNoContent(t, exp, logs, kept, droppedA, droppedB)
			})
		}
	}
}

// detectorFunc adapts a function to pii.Detector.
type detectorFunc func(string) ([]pii.Span, error)

func (f detectorFunc) Find(text string) ([]pii.Span, error) { return f(text) }

func TestPIITrace_Streaming(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if _, err := io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	h := piiHandler(t, piiRegistryExternal(t, srv.URL))
	exp, logs := traced(t, h, sdktrace.AlwaysSample())

	status, body := postTo(t, h, "/v1/chat/completions",
		`{"model":"ext-model","stream":true,"messages":[{"role":"user","content":"`+tracedEmail+`"}]}`)
	if status != http.StatusOK || !strings.Contains(body, "[DONE]") {
		t.Fatalf("status = %d: %s", status, body)
	}
	got := spanAttrs(onePIISpan(t, exp))
	if got["pii.result"] != piiResultMasked || got["pii.replacements.email"] != "1" {
		t.Errorf("attributes = %v", got)
	}
	requireNoContent(t, exp, logs, tracedEmail)
}

func TestPIITrace_NoUpstreamRequestBuilt(t *testing.T) {
	t.Parallel()

	h := piiChainHandler(t, &Model{Name: "m", Provider: "openai", Type: "chat", BaseURL: "http://%zz", APIKey: "k"})
	exp, logs := traced(t, h, sdktrace.AlwaysSample())
	status, body := postTo(t, h, "/v1/chat/completions", chatBody("m", tracedEmail))
	if status == http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	got := spanAttrs(onePIISpan(t, exp))
	if got["pii.result"] != piiResultMasked || got["pii.replacements.email"] != "1" {
		t.Errorf("attributes = %v", got)
	}
	requireNoContent(t, exp, logs, tracedEmail)
}

func TestPIITrace_CompileFailure(t *testing.T) {
	t.Parallel()

	rules, err := pii.NewRulesDetector(pii.RulesOptions{Checksums: true})
	if err != nil {
		t.Fatalf("rules: %v", err)
	}
	srv, _, _ := captureUpstream(t, http.StatusOK, okChatResponse, nil)
	h := piiHandler(t, piiRegistryExternal(t, srv.URL))
	var built time.Time
	h.PIIEngine = pii.NewEngine(piiTestSecret, []pii.Detector{rules}).
		WithFamilies(pii.Families{Checksums: true}, func(pii.Families) ([]pii.Detector, error) {
			built = time.Now()
			return nil, errors.New("build failed")
		})
	h.License = proLicense()
	h.PIIPolicies = NewPIIPolicyCache(globalPolicy(false))
	h.PIIPolicies.Load([]piipolicy.Entry{entry("org-1", "", piipolicy.Policy{
		Enabled: policyBoolPtr(true), Rules: &piipolicy.RulesPolicy{IPAddresses: policyBoolPtr(true)},
	}, 1)})
	exp, logs := traced(t, h, sdktrace.AlwaysSample())

	env := newPreviewEnv(t, h)
	if status, _, body := env.post(t, "/v1/chat/completions", chatBody("ext-model", tracedEmail)); status == http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	span := onePIISpan(t, exp)
	got := spanAttrs(span)
	if got["pii.result"] != piiResultRefused || got["pii.error_code"] == "" || span.Status.Code != codes.Error {
		t.Errorf("attributes = %v, status %+v", got, span.Status)
	}
	// The span covers the compilation that failed.
	if span.StartTime.After(built) || span.EndTime.Before(built) {
		t.Errorf("span %v to %v does not cover the attempt at %v", span.StartTime, span.EndTime, built)
	}
	requireNoContent(t, exp, logs, tracedEmail)
}

func TestPIITrace_FilterPanics(t *testing.T) {
	t.Parallel()

	srv, _, _ := captureUpstream(t, http.StatusOK, okChatResponse, nil)
	h := piiHandler(t, piiRegistryExternal(t, srv.URL))
	h.PIIEngine = pii.NewEngine(piiTestSecret, []pii.Detector{
		detectorFunc(func(string) ([]pii.Span, error) { panic(panicMarker) }),
	})
	exp, logs := traced(t, h, sdktrace.AlwaysSample())
	app := fiber.New()
	app.Use(recover.New())
	app.All("/v1/*", h.Handle)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatBody("ext-model", tracedEmail)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer closeBody(t, resp.Body)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	spans := spansNamed(exp, piiSpanName)
	if len(spans) != 1 || spans[0].Status.Code != codes.Error || spans[0].Status.Description != piiResultFailed {
		t.Fatalf("spans = %+v", spans)
	}
	// The SDK would export the panic value of a span that is ended while
	// panicking. No span does.
	if roots := spansNamed(exp, "proxy.handle"); len(roots) != 1 {
		t.Fatalf("proxy.handle spans = %d, want 1", len(roots))
	}
	for _, s := range exp.GetSpans() {
		if len(s.Events) != 0 {
			t.Errorf("events of %s = %v, want none", s.Name, s.Events)
		}
	}
	requireNoContent(t, exp, logs, tracedEmail, panicMarker)
}
