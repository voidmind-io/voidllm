package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// previewHMACSecret hashes the keys of the preview tests.
var previewHMACSecret = []byte("preview-test-hmac-secret-32-bytes")

const previewPath = "/api/v1/playground/pii-preview"

// previewEnv is an authenticated app that serves the preview next to /v1/*.
type previewEnv struct {
	app *fiber.App
	key string
}

// newPreviewEnv mounts the preview and the proxy behind the real auth
// middleware for a key of org-1.
func newPreviewEnv(t *testing.T, h *ProxyHandler) *previewEnv {
	t.Helper()
	return newPreviewEnvFor(t, h, auth.KeyInfo{ID: "key-1", OrgID: "org-1", Role: "member"})
}

// newPreviewEnvFor is newPreviewEnv for a key with the given info.
func newPreviewEnvFor(t *testing.T, h *ProxyHandler, info auth.KeyInfo) *previewEnv {
	t.Helper()
	keys := cache.New[string, auth.KeyInfo]()
	raw, err := keygen.Generate(keygen.KeyTypeUser)
	if err != nil {
		t.Fatalf("keygen.Generate: %v", err)
	}
	keys.Set(keygen.Hash(raw, previewHMACSecret), info)
	app := fiber.New()
	mw := auth.Middleware(keys, previewHMACSecret)
	app.Post(previewPath, mw, h.PIIPreview)
	app.All("/v1/*", mw, h.Handle)
	return &previewEnv{app: app, key: raw}
}

// post sends body to path and returns status, headers and response body.
func (e *previewEnv) post(t *testing.T, path, body string) (int, http.Header, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.key)
	resp, err := e.app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer closeBody(t, resp.Body)
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

// decodePreview decodes a 200 preview response.
func decodePreview(t *testing.T, status int, body string) PIIPreviewResponse {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("status = %d, body %s", status, body)
	}
	var out PIIPreviewResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode: %v: %s", err, body)
	}
	return out
}

// errorCode returns the error code of an error body.
func previewErrorCode(t *testing.T, body string) string {
	t.Helper()
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("decode error body: %v: %s", err, body)
	}
	return env.Error.Code
}

func TestPIIPreview_MatchesRealRequest(t *testing.T) {
	upstream, last, _ := captureUpstream(t, http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`, map[string]string{"Content-Type": "application/json"})
	env := newPreviewEnv(t, piiHandler(t, piiRegistryExternal(t, upstream.URL)))

	body := `{"model":"ext-model","messages":[{"role":"system","content":"Be brief."},{"role":"user","content":[{"type":"text","text":"mail ` + piiTestEmail + ` now"},{"type":"text","text":"again ` + piiTestEmail + `"}]}]}`

	status, hdr, raw := env.post(t, previewPath, body)
	got := decodePreview(t, status, raw)
	if !got.Applies || got.Reason != PIIPreviewReasonOK {
		t.Fatalf("applies=%v reason=%q", got.Applies, got.Reason)
	}
	if hdr.Get("Cache-Control") != "no-store" || hdr.Get("Pragma") != "no-cache" {
		t.Errorf("cache headers = %q / %q", hdr.Get("Cache-Control"), hdr.Get("Pragma"))
	}
	if len(got.Messages) != 2 || got.Messages[0].Role != "system" || got.Messages[0].Text != "Be brief." || got.Messages[1].Role != "user" {
		t.Fatalf("messages = %+v", got.Messages)
	}
	if len(got.Replacements) != 1 {
		t.Fatalf("replacements = %+v", got.Replacements)
	}
	rep := got.Replacements[0]
	if rep.Original != piiTestEmail || rep.Type != "EMAIL" || !piiPseudonymPattern.MatchString(rep.Pseudonym) {
		t.Errorf("replacement = %+v", rep)
	}
	if strings.Contains(got.Messages[1].Text, piiTestEmail) || strings.Count(got.Messages[1].Text, rep.Pseudonym) != 2 {
		t.Errorf("user text = %q", got.Messages[1].Text)
	}

	// The real request for the same org and body sends the same pseudonyms.
	if status, _, resp := env.post(t, "/v1/chat/completions", body); status != http.StatusOK {
		t.Fatalf("real request: %d %s", status, resp)
	}
	var sent struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(*last, &sent); err != nil {
		t.Fatalf("decode upstream body: %v: %s", err, *last)
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(sent.Messages[1].Content, &parts); err != nil {
		t.Fatalf("decode upstream parts: %v", err)
	}
	if len(parts) != 2 || strings.Join([]string{parts[0].Text, parts[1].Text}, "\n") != got.Messages[1].Text {
		t.Errorf("upstream parts %+v differ from preview %q", parts, got.Messages[1].Text)
	}
	if !bytes.Contains(*last, []byte(rep.Pseudonym)) {
		t.Errorf("upstream body lacks the previewed pseudonym: %s", *last)
	}
}

func TestPIIPreview_Reasons(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name        string
		engine      bool
		private     bool
		filter      *bool
		wantApplies bool
		wantReason  string
	}{
		{"pii disabled", false, false, nil, false, PIIPreviewReasonDisabled},
		{"public default", true, false, nil, true, PIIPreviewReasonOK},
		{"private default", true, true, nil, false, PIIPreviewReasonModelPrivate},
		{"explicit off", true, false, &no, false, PIIPreviewReasonFilterOff},
		{"explicit on for private", true, true, &yes, true, PIIPreviewReasonOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := &Model{Name: "m", Provider: "openai", Type: "chat", BaseURL: "http://127.0.0.1:1", destPrivate: tc.private, PIIFilter: tc.filter}
			reg := &Registry{models: map[string]*Model{"m": m}, aliases: map[string]string{}}
			reg.rebuildSorted()
			h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if tc.engine {
				h.PIIEngine = newTestPIIEngine(t)
			}
			env := newPreviewEnv(t, h)

			status, _, raw := env.post(t, previewPath, chatBody("m", "mail "+piiTestEmail))
			got := decodePreview(t, status, raw)
			if got.Applies != tc.wantApplies || got.Reason != tc.wantReason {
				t.Errorf("applies=%v reason=%q, want %v %q", got.Applies, got.Reason, tc.wantApplies, tc.wantReason)
			}
			if !tc.wantApplies {
				if len(got.Messages) != 0 || len(got.Replacements) != 0 {
					t.Errorf("content returned although anonymization does not apply: %s", raw)
				}
				if !strings.Contains(raw, `"messages":[]`) || !strings.Contains(raw, `"replacements":[]`) {
					t.Errorf("lists must encode as arrays: %s", raw)
				}
			}
		})
	}
}

func TestPIIPreview_ModelAccessSameAsProxy(t *testing.T) {
	upstream, _, calls := captureUpstream(t, http.StatusOK, `{}`, nil)
	h := piiHandler(t, piiRegistryExternal(t, upstream.URL))
	h.AccessCache = NewModelAccessCache()
	h.AccessCache.Load(nil, nil, map[string][]string{"key-1": {"other-model"}})
	env := newPreviewEnv(t, h)

	pStatus, _, pBody := env.post(t, previewPath, chatBody("ext-model", "hi"))
	rStatus, _, rBody := env.post(t, "/v1/chat/completions", chatBody("ext-model", "hi"))
	if pStatus != http.StatusForbidden || pStatus != rStatus || previewErrorCode(t, pBody) != "model_access_denied" || previewErrorCode(t, pBody) != previewErrorCode(t, rBody) {
		t.Errorf("preview %d %s, proxy %d %s", pStatus, pBody, rStatus, rBody)
	}
	status, _, body := env.post(t, previewPath, chatBody("missing", "hi"))
	if status != http.StatusNotFound || previewErrorCode(t, body) != "model_not_found" {
		t.Errorf("unknown model: %d %s", status, body)
	}
	if *calls != 0 {
		t.Errorf("upstream calls = %d", *calls)
	}
}

func TestPIIPreview_BadBodiesSameAsProxy(t *testing.T) {
	upstream, _, calls := captureUpstream(t, http.StatusOK, `{}`, nil)
	env := newPreviewEnv(t, piiHandler(t, piiRegistryExternal(t, upstream.URL)))

	bodies := map[string]string{
		"duplicate key":     `{"model":"ext-model","messages":[{"role":"user","content":"a","content":"b"}]}`,
		"attachment":        `{"model":"ext-model","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]}`,
		"not json":          `nope`,
		"missing model":     `{"messages":[]}`,
		"content is object": `{"model":"ext-model","messages":[{"role":"user","content":{"a":1}}]}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			pStatus, _, pBody := env.post(t, previewPath, body)
			rStatus, _, rBody := env.post(t, "/v1/chat/completions", body)
			if pStatus == http.StatusOK {
				t.Fatalf("preview accepted the body: %s", pBody)
			}
			if pStatus != rStatus || previewErrorCode(t, pBody) != previewErrorCode(t, rBody) {
				t.Errorf("preview %d %s, proxy %d %s", pStatus, pBody, rStatus, rBody)
			}
		})
	}
	if *calls != 0 {
		t.Errorf("upstream calls = %d", *calls)
	}
}

func TestPIIPreview_BodyCap(t *testing.T) {
	upstream, _, _ := captureUpstream(t, http.StatusOK, `{}`, nil)
	h := piiHandler(t, piiRegistryExternal(t, upstream.URL))
	h.MaxRequestBody = 64
	env := newPreviewEnv(t, h)

	status, _, body := env.post(t, previewPath, chatBody("ext-model", strings.Repeat("x", 200)))
	if status != http.StatusRequestEntityTooLarge || previewErrorCode(t, body) != "request_too_large" {
		t.Errorf("status %d body %s", status, body)
	}
}

func TestPIIPreview_ReplacementCap(t *testing.T) {
	upstream, _, _ := captureUpstream(t, http.StatusOK, `{}`, nil)
	env := newPreviewEnv(t, piiHandler(t, piiRegistryExternal(t, upstream.URL)))

	var sb strings.Builder
	for i := 0; i < maxPIIPreviewReplacements+5; i++ {
		fmt.Fprintf(&sb, "u%d@piitest.example ", i)
	}
	status, _, raw := env.post(t, previewPath, chatBody("ext-model", sb.String()))
	got := decodePreview(t, status, raw)
	if len(got.Replacements) != maxPIIPreviewReplacements || !got.Truncated {
		t.Errorf("replacements = %d truncated = %v", len(got.Replacements), got.Truncated)
	}
	if !strings.Contains(raw, `"truncated":true`) {
		t.Errorf("truncated flag missing: %.200s", raw)
	}

	status, _, raw = env.post(t, previewPath, chatBody("ext-model", "mail "+piiTestEmail))
	if got := decodePreview(t, status, raw); got.Truncated || strings.Contains(raw, "truncated") {
		t.Errorf("small preview marked truncated: %s", raw)
	}
}

func TestPIIPreview_NoContentInLogs(t *testing.T) {
	upstream, _, _ := captureUpstream(t, http.StatusOK, `{}`, nil)
	var logs bytes.Buffer
	h := NewProxyHandler(piiRegistryExternal(t, upstream.URL), slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	h.PIIEngine = newTestPIIEngine(t)
	env := newPreviewEnv(t, h)

	for _, body := range []string{
		chatBody("ext-model", "mail "+piiTestEmail),
		`{"model":"ext-model","messages":[{"role":"user","content":"` + piiTestEmail + `","content":"b"}]}`,
		chatBody("missing", "mail "+piiTestEmail),
	} {
		env.post(t, previewPath, body)
	}
	if strings.Contains(logs.String(), "piitest") || strings.Contains(logs.String(), "PII_EM_") {
		t.Errorf("content in logs: %s", logs.String())
	}
}

func TestPIIPreview_NERHelperDownFailsClosed(t *testing.T) {
	h := startNER(t, 2*time.Second, nil)
	upstream, calls, _ := echoUpstream(t)
	env := newPreviewEnv(t, nerHandler(t, h, piiRegistryExternal(t, upstream.URL)))

	status, _, body := env.post(t, previewPath, chatBody("ext-model", "Hallo, ich bin Frieda Quast."))
	if status != http.StatusOK {
		t.Fatalf("helper up: %d %s", status, body)
	}
	if got := decodePreview(t, status, body); strings.Contains(got.Messages[0].Text, "Frieda") || len(got.Replacements) != 1 || got.Replacements[0].Original != "Frieda Quast" {
		t.Errorf("name not replaced: %+v", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.sup.Stop(ctx); err != nil {
		t.Fatalf("stop helper: %v", err)
	}
	status, hdr, body := env.post(t, previewPath, chatBody("ext-model", "Hallo, ich bin Frieda Quast."))
	requireUnavailable(t, status, body)
	if hdr.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q on an error", hdr.Get("Cache-Control"))
	}
	if calls.Load() != 0 {
		t.Error("the preview reached the upstream")
	}
}

// countingPicker counts Pick calls and keeps the model's order.
type countingPicker struct {
	picks atomic.Int32
}

// Pick implements DeploymentPicker.
func (c *countingPicker) Pick(m Model) []Deployment {
	c.picks.Add(1)
	return m.Deployments
}

// previewModels builds a registry of the given models.
func previewModels(models ...*Model) *Registry {
	r := &Registry{models: map[string]*Model{}, aliases: map[string]string{}}
	for _, m := range models {
		r.models[m.Name] = m
	}
	r.rebuildSorted()
	return r
}

func TestPIIPreview_DoesNotAdvanceRouting(t *testing.T) {
	m := &Model{Name: "multi", Provider: "openai", Type: "chat", Deployments: []Deployment{
		{Name: "a", Provider: "openai", BaseURL: "http://127.0.0.1:1"},
		{Name: "b", Provider: "openai", BaseURL: "http://127.0.0.1:2"},
	}}
	h := piiHandler(t, previewModels(m))
	picker := &countingPicker{}
	h.Router = picker
	env := newPreviewEnv(t, h)

	for range 5 {
		status, _, raw := env.post(t, previewPath, chatBody("multi", "mail "+piiTestEmail))
		decodePreview(t, status, raw)
	}
	if picker.picks.Load() != 0 {
		t.Errorf("the preview picked %d times, want 0 (routing state must not move)", picker.picks.Load())
	}
}

func TestPIIPreview_Coverage(t *testing.T) {
	yes, no := true, false
	pub := func(name string, f *bool) Deployment {
		return Deployment{Name: name, Provider: "openai", BaseURL: "http://example.invalid", PIIFilter: f}
	}
	priv := func(name string) Deployment {
		return Deployment{Name: name, Provider: "vllm", BaseURL: "http://127.0.0.1:1", destPrivate: true}
	}
	tests := []struct {
		name        string
		models      []*Model
		depth       int
		wantApplies bool
		wantCover   string
		wantReason  string
		wantUnfilt  int
	}{
		{"all deployments filter", []*Model{{Name: "m", Type: "chat", Deployments: []Deployment{pub("a", nil), pub("b", &yes)}}}, 0, true, PIIPreviewCoverageAll, PIIPreviewReasonOK, 0},
		{"mixed deployments", []*Model{{Name: "m", Type: "chat", Deployments: []Deployment{pub("a", nil), pub("b", &no)}}}, 0, true, PIIPreviewCoveragePartial, PIIPreviewReasonPartial, 1},
		{"deployment off, model unset", []*Model{{Name: "m", Type: "chat", Deployments: []Deployment{pub("a", &no), pub("b", nil)}}}, 0, true, PIIPreviewCoveragePartial, PIIPreviewReasonPartial, 1},
		{"all off, same reason", []*Model{{Name: "m", Type: "chat", Deployments: []Deployment{pub("a", &no), pub("b", &no)}}}, 0, false, PIIPreviewCoverageNone, PIIPreviewReasonFilterOff, 0},
		{"all off, different reasons", []*Model{{Name: "m", Type: "chat", Deployments: []Deployment{priv("a"), pub("b", &no)}}}, 0, false, PIIPreviewCoverageNone, PIIPreviewReasonMixedOff, 0},
		{"all private", []*Model{{Name: "m", Type: "chat", Deployments: []Deployment{priv("a"), priv("b")}}}, 0, false, PIIPreviewCoverageNone, PIIPreviewReasonModelPrivate, 0},
		{"filtering primary, unfiltered fallback", []*Model{
			{Name: "m", Provider: "openai", Type: "chat", BaseURL: "http://example.invalid", FallbackModelName: "fb"},
			{Name: "fb", Provider: "vllm", Type: "chat", BaseURL: "http://127.0.0.1:1", destPrivate: true},
		}, 1, true, PIIPreviewCoveragePartial, PIIPreviewReasonPartial, 1},
		{"fallback ignored without depth", []*Model{
			{Name: "m", Provider: "openai", Type: "chat", BaseURL: "http://example.invalid", FallbackModelName: "fb"},
			{Name: "fb", Provider: "vllm", Type: "chat", BaseURL: "http://127.0.0.1:1", destPrivate: true},
		}, 0, true, PIIPreviewCoverageAll, PIIPreviewReasonOK, 0},
		{"private primary, filtering fallback", []*Model{
			{Name: "m", Provider: "vllm", Type: "chat", BaseURL: "http://127.0.0.1:1", destPrivate: true, FallbackModelName: "fb"},
			{Name: "fb", Provider: "openai", Type: "chat", BaseURL: "http://example.invalid"},
		}, 1, true, PIIPreviewCoveragePartial, PIIPreviewReasonPartial, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := piiHandler(t, previewModels(tc.models...))
			h.Router = stubPicker{}
			h.FallbackMaxDepth = tc.depth
			env := newPreviewEnv(t, h)

			status, _, raw := env.post(t, previewPath, chatBody("m", "mail "+piiTestEmail))
			got := decodePreview(t, status, raw)
			if got.Applies != tc.wantApplies || got.Coverage != tc.wantCover || got.Reason != tc.wantReason || got.UnfilteredTargets != tc.wantUnfilt {
				t.Errorf("applies=%v coverage=%q reason=%q unfiltered=%d; want %v %q %q %d",
					got.Applies, got.Coverage, got.Reason, got.UnfilteredTargets, tc.wantApplies, tc.wantCover, tc.wantReason, tc.wantUnfilt)
			}
			if tc.wantApplies && len(got.Replacements) != 1 {
				t.Errorf("replacements = %+v", got.Replacements)
			}
			if tc.wantCover != PIIPreviewCoveragePartial && strings.Contains(raw, "unfiltered_targets") {
				t.Errorf("unfiltered_targets present: %s", raw)
			}
		})
	}
}

func TestPIIPreview_FallbackAccessDeniedEndsChain(t *testing.T) {
	models := []*Model{
		{Name: "m", Provider: "openai", Type: "chat", BaseURL: "http://example.invalid", FallbackModelName: "fb"},
		{Name: "fb", Provider: "vllm", Type: "chat", BaseURL: "http://127.0.0.1:1", destPrivate: true},
	}
	h := piiHandler(t, previewModels(models...))
	h.FallbackMaxDepth = 1
	h.AccessCache = NewModelAccessCache()
	h.AccessCache.Load(nil, nil, map[string][]string{"key-1": {"m"}})
	env := newPreviewEnv(t, h)

	status, _, raw := env.post(t, previewPath, chatBody("m", "mail "+piiTestEmail))
	if got := decodePreview(t, status, raw); got.Coverage != PIIPreviewCoverageAll {
		t.Errorf("coverage = %q, want all (the denied fallback is never used)", got.Coverage)
	}
}

func TestPIIPreview_OwnLimiterNotRequestCounters(t *testing.T) {
	upstream, _, _ := captureUpstream(t, http.StatusOK, `{"choices":[]}`, map[string]string{"Content-Type": "application/json"})
	h := piiHandler(t, piiRegistryExternal(t, upstream.URL))
	h.RateLimiter = ratelimit.NewRateLimiterWithClock(limitTestClock)
	env := newPreviewEnvFor(t, h, auth.KeyInfo{ID: "key-1", OrgID: "org-1", Role: "member", RequestsPerMinute: 1})

	for range 3 {
		status, _, raw := env.post(t, previewPath, chatBody("ext-model", "mail "+piiTestEmail))
		decodePreview(t, status, raw)
	}
	if status, _, raw := env.post(t, "/v1/chat/completions", chatBody("ext-model", "hi")); status != http.StatusOK {
		t.Fatalf("real request after previews: %d %s", status, raw)
	}
	if status, _, raw := env.post(t, "/v1/chat/completions", chatBody("ext-model", "hi")); status != http.StatusTooManyRequests {
		t.Fatalf("second real request: %d %s, want 429", status, raw)
	}
}

func TestPIIPreview_PreviewRateLimit(t *testing.T) {
	upstream, _, _ := captureUpstream(t, http.StatusOK, `{}`, nil)
	h := piiHandler(t, piiRegistryExternal(t, upstream.URL))
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	h.previewLimits.limit = 2
	h.previewLimits.now = func() time.Time { return now }
	env := newPreviewEnv(t, h)

	for range 2 {
		status, _, raw := env.post(t, previewPath, chatBody("ext-model", "hi"))
		decodePreview(t, status, raw)
	}
	status, hdr, raw := env.post(t, previewPath, chatBody("ext-model", "hi"))
	if status != http.StatusTooManyRequests || previewErrorCode(t, raw) != "preview_rate_limited" {
		t.Fatalf("third preview: %d %s", status, raw)
	}
	if hdr.Get("Retry-After") == "" || hdr.Get("Cache-Control") != "no-store" {
		t.Errorf("headers = %v", hdr)
	}
	now = now.Add(time.Minute)
	status, _, raw = env.post(t, previewPath, chatBody("ext-model", "hi"))
	decodePreview(t, status, raw)
}

func TestPIIPreview_ToolCallArguments(t *testing.T) {
	upstream, _, _ := captureUpstream(t, http.StatusOK, `{}`, nil)
	env := newPreviewEnv(t, piiHandler(t, piiRegistryExternal(t, upstream.URL)))

	args := `{\"to\":\"` + piiTestEmail + `\"}`
	body := `{"model":"ext-model","messages":[` +
		`{"role":"user","content":"send it"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"send","arguments":"` + args + `"}}]},` +
		`{"role":"assistant","content":"done","tool_calls":[{"id":"c2","type":"custom","custom":{"name":"x","input":"` + piiTestEmail + `"}}]}]}`
	status, _, raw := env.post(t, previewPath, body)
	got := decodePreview(t, status, raw)
	if len(got.Messages) != 3 || len(got.Replacements) != 1 || got.Replacements[0].Original != piiTestEmail {
		t.Fatalf("got %+v", got)
	}
	pseudo := got.Replacements[0].Pseudonym
	if !strings.Contains(got.Messages[1].Text, pseudo) || strings.Contains(got.Messages[1].Text, "piitest") {
		t.Errorf("tool call arguments not shown: %q", got.Messages[1].Text)
	}
	if got.Messages[2].Text != "done\n"+pseudo {
		t.Errorf("custom input = %q, want content, newline, input", got.Messages[2].Text)
	}
}

func TestPIIPreview_UnissuedPseudonymShapeIgnored(t *testing.T) {
	upstream, _, _ := captureUpstream(t, http.StatusOK, `{}`, nil)
	env := newPreviewEnv(t, piiHandler(t, piiRegistryExternal(t, upstream.URL)))

	fake := "PII_EM_abcdefabcdefabcdefabcdef"
	status, _, raw := env.post(t, previewPath, chatBody("ext-model", "see "+fake+" and "+piiTestEmail))
	got := decodePreview(t, status, raw)
	if len(got.Replacements) != 1 || got.Replacements[0].Pseudonym == fake || got.Replacements[0].Original != piiTestEmail {
		t.Errorf("replacements = %+v", got.Replacements)
	}
}

func TestPIIPreview_AttachmentsFollowChatRoute(t *testing.T) {
	yes, no := true, false
	body := `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"mail ` + piiTestEmail + `"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]}`
	tests := []struct {
		name    string
		deps    []Deployment
		want    int
		wantRsn string
	}{
		{"every target anonymizes", []Deployment{
			{Name: "a", Provider: "openai", BaseURL: "http://example.invalid", PIIFilter: &yes},
			{Name: "b", Provider: "openai", BaseURL: "http://example.invalid"},
		}, http.StatusBadRequest, ""},
		{"an unfiltered target remains", []Deployment{
			{Name: "a", Provider: "openai", BaseURL: "http://example.invalid"},
			{Name: "b", Provider: "openai", BaseURL: "http://example.invalid", PIIFilter: &no},
		}, http.StatusOK, PIIPreviewReasonFilterOff},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := piiHandler(t, previewModels(&Model{Name: "m", Type: "chat", Deployments: tc.deps}))
			h.Router = stubPicker{}
			env := newPreviewEnv(t, h)
			pStatus, _, pBody := env.post(t, previewPath, body)
			rStatus, _, _ := env.post(t, "/v1/chat/completions", body)
			if pStatus != tc.want {
				t.Fatalf("preview status %d: %s", pStatus, pBody)
			}
			if tc.want == http.StatusBadRequest {
				if previewErrorCode(t, pBody) != "attachments_not_anonymizable" || rStatus != pStatus {
					t.Errorf("preview %s, proxy status %d", pBody, rStatus)
				}
				return
			}
			got := decodePreview(t, pStatus, pBody)
			if got.Applies || got.Coverage != PIIPreviewCoverageNone || got.Reason != tc.wantRsn {
				t.Errorf("got %+v", got)
			}
		})
	}
}

func TestPIIPreview_LegacyFunctionCallNotShown(t *testing.T) {
	upstream, _, _ := captureUpstream(t, http.StatusOK, `{}`, nil)
	env := newPreviewEnv(t, piiHandler(t, piiRegistryExternal(t, upstream.URL)))

	body := `{"model":"ext-model","messages":[{"role":"assistant","content":"x","function_call":{"name":"f","arguments":"{\"to\":\"` + piiTestEmail + `\"}"}}]}`
	status, _, raw := env.post(t, previewPath, body)
	got := decodePreview(t, status, raw)
	if got.Messages[0].Text != "x" || len(got.Replacements) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestPreviewLimiter_BoundedAndResets(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 30, 0, time.UTC)
	l := &previewLimiter{maxKeys: 100, now: func() time.Time { return now }}

	allowed := 0
	for i := range 1000 {
		if ok, _ := l.allow(fmt.Sprintf("key-%d", i)); ok {
			allowed++
		}
	}
	if allowed != 100 || len(l.counts) != 100 {
		t.Errorf("allowed = %d, tracked = %d, want 100 each", allowed, len(l.counts))
	}
	if ok, wait := l.allow("key-0"); !ok || wait != 0 {
		t.Errorf("a known key under its limit was refused")
	}
	if ok, wait := l.allow("key-new"); ok || wait != 30*time.Second {
		t.Errorf("new key over the bound: ok=%v wait=%v", ok, wait)
	}

	now = now.Add(30 * time.Second)
	if ok, _ := l.allow("key-new"); !ok {
		t.Error("new window did not admit new keys")
	}
	if len(l.counts) != 1 {
		t.Errorf("expired entries kept: %d", len(l.counts))
	}
}
