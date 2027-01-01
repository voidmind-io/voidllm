package proxy

// breaker_probe_test.go pins that a breaker probe is settled when the request
// leaves a deployment for the fallback model, and that a 5xx event stream sent
// to the client is a failure however it ends, except for count_tokens, which
// stays neutral. Threshold 1 and a one nanosecond timeout make every request
// after a failure the half-open probe, so no test here has to wait. Tests that
// count failures use a threshold of 2.

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	fiberrecover "github.com/gofiber/fiber/v3/middleware/recover"

	"github.com/voidmind-io/voidllm/internal/circuitbreaker"
)

// probeUpstream answers with whatever status and content type are stored and
// counts the requests that reach it.
type probeUpstream struct {
	url         string
	calls       atomic.Int32
	status      atomic.Int32
	contentType atomic.Value
}

func newProbeUpstream(t *testing.T) *probeUpstream {
	t.Helper()
	u := &probeUpstream{}
	u.set(http.StatusOK, "application/json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		u.calls.Add(1)
		status, ct := int(u.status.Load()), u.contentType.Load().(string)
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(status)
		if ct == "text/event-stream" {
			_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"x\"}}\n\n")
			return
		}
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	t.Cleanup(srv.Close)
	u.url = srv.URL
	return u
}

func (u *probeUpstream) set(status int, contentType string) {
	u.status.Store(int32(status))
	u.contentType.Store(contentType)
}

// probeBreakers returns breakers that open after threshold failures and admit
// the probe at once.
func probeBreakers(threshold int) *circuitbreaker.Registry {
	return circuitbreaker.NewRegistry(circuitbreaker.Config{
		Enabled: true, Threshold: threshold, Timeout: time.Nanosecond, HalfOpenMax: 1,
	})
}

// probeHandler returns a handler for model-a, which falls back to model-b, and
// the breaker of model-a.
func probeHandler(t *testing.T, urlA, urlB string) (*ProxyHandler, *circuitbreaker.Breaker) {
	t.Helper()
	h := NewProxyHandler(testRegistryWithFallback(t, urlA, urlB), slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.FallbackMaxDepth = 1
	h.CircuitBreakers = probeBreakers(1)
	return h, h.CircuitBreakers.Get(deploymentKey("model-a", "model-a"))
}

func probeRequest(t *testing.T, app *fiber.App, path string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"model-a","messages":[]}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// TestHandle_BreakerProbe_SettledBeforeFallback opens the breaker of model-a,
// lets the probe fail in each of several ways while model-b answers, and then
// requires that the next request reaches the recovered model-a again.
func TestHandle_BreakerProbe_SettledBeforeFallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		status      int
		contentType string
	}{
		// The event stream 500 and 503 cases cover the fix. The 429 and JSON
		// cases guard behaviour that was already correct without it.
		{"event stream 500", http.StatusInternalServerError, "text/event-stream"},
		{"event stream 503", http.StatusServiceUnavailable, "text/event-stream"},
		{"event stream 429", http.StatusTooManyRequests, "text/event-stream"},
		{"json 503", http.StatusServiceUnavailable, "application/json"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, b := newProbeUpstream(t), newProbeUpstream(t)
			h, breaker := probeHandler(t, a.url, b.url)
			app := testApp(t, h)
			breaker.RecordFailure()

			a.set(tc.status, tc.contentType)
			if got := probeRequest(t, app, "/v1/chat/completions"); got != http.StatusOK {
				t.Fatalf("probe request status = %d, want 200 from the fallback", got)
			}
			if a.calls.Load() != 1 || b.calls.Load() != 1 {
				t.Fatalf("calls a/b = %d/%d, want 1/1", a.calls.Load(), b.calls.Load())
			}
			// A 429 says nothing about health and must stay neutral.
			want := circuitbreaker.Open
			if tc.status == http.StatusTooManyRequests {
				want = circuitbreaker.HalfOpen
			}
			if got := breaker.CurrentState(); got != want {
				t.Errorf("state after probe = %v, want %v", got, want)
			}

			a.set(http.StatusOK, "application/json")
			probeRequest(t, app, "/v1/chat/completions")
			if a.calls.Load() != 2 {
				t.Fatalf("recovered deployment got no further request (calls = %d, state = %v)",
					a.calls.Load(), breaker.CurrentState())
			}
			if got := breaker.CurrentState(); got != circuitbreaker.Closed {
				t.Errorf("state after recovery = %v, want closed", got)
			}
		})
	}
}

// TestHandle_BreakerProbe_CountedOnce verifies that in the closed state a 5xx
// that is left for the fallback counts as exactly one failure: with a threshold
// of two the breaker opens on the second request, not on the first.
func TestHandle_BreakerProbe_CountedOnce(t *testing.T) {
	t.Parallel()

	for _, contentType := range []string{"text/event-stream", "application/json"} {
		t.Run(contentType, func(t *testing.T) {
			t.Parallel()
			a, b := newProbeUpstream(t), newProbeUpstream(t)
			h, _ := probeHandler(t, a.url, b.url)
			h.CircuitBreakers = probeBreakers(2)
			breaker := h.CircuitBreakers.Get(deploymentKey("model-a", "model-a"))
			app := testApp(t, h)
			a.set(http.StatusBadGateway, contentType)

			for i, want := range []circuitbreaker.State{circuitbreaker.Closed, circuitbreaker.Open} {
				if got := probeRequest(t, app, "/v1/chat/completions"); got != http.StatusOK {
					t.Fatalf("request %d status = %d, want 200 from the fallback", i+1, got)
				}
				if got := breaker.CurrentState(); got != want {
					t.Fatalf("state after request %d = %v, want %v", i+1, got, want)
				}
			}
		})
	}
}

// TestHandle_BreakerProbe_LastDeployment verifies that with two deployments the
// discarded event stream is settled under the name of the deployment that sent
// it, and that the one retried before it keeps its own single failure.
func TestHandle_BreakerProbe_LastDeployment(t *testing.T) {
	t.Parallel()
	first, second, fb := newProbeUpstream(t), newProbeUpstream(t), newProbeUpstream(t)
	h, _ := probeHandler(t, first.url, fb.url)
	deps := []Deployment{
		{Name: "dep-1", Provider: "openai", BaseURL: first.url, APIKey: "k1", Priority: 1},
		{Name: "dep-2", Provider: "openai", BaseURL: second.url, APIKey: "k2", Priority: 2},
	}
	h.Registry.models["model-a"].Strategy = "priority"
	h.Registry.models["model-a"].Deployments = deps
	h.Router = &staticDeploymentPicker{deps: deps}
	h.CircuitBreakers = probeBreakers(2)
	firstBreaker := h.CircuitBreakers.Get(deploymentKey("model-a", "dep-1"))
	secondBreaker := h.CircuitBreakers.Get(deploymentKey("model-a", "dep-2"))
	secondBreaker.RecordFailure()
	secondBreaker.RecordFailure()
	first.set(http.StatusInternalServerError, "application/json")
	second.set(http.StatusServiceUnavailable, "text/event-stream")

	if got := probeRequest(t, testApp(t, h), "/v1/chat/completions"); got != http.StatusOK {
		t.Fatalf("status = %d, want 200 from the fallback", got)
	}
	if first.calls.Load() != 1 || second.calls.Load() != 1 || fb.calls.Load() != 1 {
		t.Fatalf("calls = %d/%d/%d, want 1/1/1", first.calls.Load(), second.calls.Load(), fb.calls.Load())
	}
	if got := secondBreaker.CurrentState(); got != circuitbreaker.Open {
		t.Errorf("second deployment state = %v, want open", got)
	}
	if got := firstBreaker.CurrentState(); got != circuitbreaker.Closed {
		t.Fatalf("first deployment state = %v, want closed after one failure", got)
	}
	firstBreaker.RecordFailure()
	if got := firstBreaker.CurrentState(); got != circuitbreaker.Open {
		t.Errorf("first deployment state after one more failure = %v, want open", got)
	}
}

// TestHandle_BreakerProbe_CountTokensStaysNeutral verifies that token counting
// gives no verdict about the deployment, streamed or not.
func TestHandle_BreakerProbe_CountTokensStaysNeutral(t *testing.T) {
	t.Parallel()

	for _, contentType := range []string{"text/event-stream", "application/json"} {
		t.Run(contentType, func(t *testing.T) {
			t.Parallel()
			a, b := newProbeUpstream(t), newProbeUpstream(t)
			h, breaker := probeHandler(t, a.url, b.url)
			for _, name := range []string{"model-a", "model-b"} {
				h.Registry.models[name].Provider = "anthropic"
			}
			app := testApp(t, h)
			breaker.RecordFailure()
			a.set(http.StatusServiceUnavailable, contentType)

			probeRequest(t, app, "/v1/messages/count_tokens")

			if a.calls.Load() != 1 || b.calls.Load() != 1 {
				t.Fatalf("calls a/b = %d/%d, want 1/1", a.calls.Load(), b.calls.Load())
			}
			if got := breaker.CurrentState(); got != circuitbreaker.HalfOpen || !breaker.Permits() {
				t.Errorf("state = %v, permits = %v, want half_open with a free slot", got, breaker.Permits())
			}
		})
	}
}

// refusingTransport fails every request to host like a refused connection and
// sends all others.
type refusingTransport struct{ host string }

func (r refusingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == r.host {
		return nil, errors.New("connection refused")
	}
	return http.DefaultTransport.RoundTrip(req)
}

// TestHandle_BreakerProbe_ConnectionError verifies that a probe that cannot
// connect is settled before the fallback takes over.
func TestHandle_BreakerProbe_ConnectionError(t *testing.T) {
	t.Parallel()
	b := newProbeUpstream(t)
	h, breaker := probeHandler(t, "http://refused.invalid", b.url)
	h.HTTPClient = &http.Client{Transport: refusingTransport{host: "refused.invalid"}}
	app := testApp(t, h)
	breaker.RecordFailure()

	if got := probeRequest(t, app, "/v1/chat/completions"); got != http.StatusOK {
		t.Fatalf("status = %d, want 200 from the fallback", got)
	}
	if got := breaker.CurrentState(); got != circuitbreaker.Open || !breaker.Permits() {
		t.Errorf("state = %v, permits = %v, want open and ready to probe", got, breaker.Permits())
	}
}

type panicTransport struct{}

func (panicTransport) RoundTrip(*http.Request) (*http.Response, error) {
	panic("transport")
}

// TestHandle_BreakerProbe_Panic verifies that a panic while the probe is being
// sent releases it.
func TestHandle_BreakerProbe_Panic(t *testing.T) {
	t.Parallel()
	a, b := newProbeUpstream(t), newProbeUpstream(t)
	h, breaker := probeHandler(t, a.url, b.url)
	h.HTTPClient = &http.Client{Transport: panicTransport{}}
	app := fiber.New()
	app.Use(fiberrecover.New())
	app.All("/v1/*", h.Handle)
	breaker.RecordFailure()

	if got := probeRequest(t, app, "/v1/chat/completions"); got != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", got)
	}
	if got := breaker.CurrentState(); got != circuitbreaker.HalfOpen || !breaker.Permits() {
		t.Errorf("state = %v, permits = %v, want half_open with a free slot", got, breaker.Permits())
	}
}

const (
	// streamContent is one chunk of a stream that has not ended yet.
	streamContent = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"}}]}\n\n"
	streamDone    = streamContent + "data: [DONE]\n\n"
	// streamMessageStop is a finished Messages stream.
	streamMessageStop = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	// streamTwoData holds two data lines in one event, which the PII restorer
	// refuses to forward.
	streamTwoData = "data: {\"choices\":[]}\ndata: {\"choices\":[]}\n\n"
)

// streamUpstream answers every request with status and body as an event stream.
func streamUpstream(t *testing.T, status int, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestHandle_BreakerStream_ServerError verifies the verdict on an event stream
// that is sent to the client: a 5xx is a failure however the stream ends, and
// token counting stays neutral. The request is the half-open probe.
func TestHandle_BreakerStream_ServerError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		path     string
		provider string
		status   int
		body     string
		want     circuitbreaker.State
	}{
		{"500 with DONE", "/v1/chat/completions", "openai", http.StatusInternalServerError, streamDone, circuitbreaker.Open},
		{"501 with DONE", "/v1/chat/completions", "openai", http.StatusNotImplemented, streamDone, circuitbreaker.Open},
		{"503 with DONE", "/v1/chat/completions", "openai", http.StatusServiceUnavailable, streamDone, circuitbreaker.Open},
		{"messages 500 with message_stop", "/v1/messages", "anthropic", http.StatusInternalServerError, streamMessageStop, circuitbreaker.Open},
		{"count_tokens 503", "/v1/messages/count_tokens", "anthropic", http.StatusServiceUnavailable, streamContent, circuitbreaker.HalfOpen},
		// Guards behaviour that was already correct.
		{"200 with DONE", "/v1/chat/completions", "openai", http.StatusOK, streamDone, circuitbreaker.Closed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			url := streamUpstream(t, tc.status, tc.body)
			h, breaker := probeHandler(t, url, url)
			h.FallbackMaxDepth = 0
			h.Registry.models["model-a"].Provider = tc.provider
			breaker.RecordFailure()

			if got := probeRequest(t, testApp(t, h), tc.path); got != tc.status {
				t.Fatalf("status = %d, want %d from the upstream", got, tc.status)
			}
			if got := breaker.CurrentState(); got != tc.want || !breaker.Permits() {
				t.Errorf("state = %v, permits = %v, want %v with a free slot", got, breaker.Permits(), tc.want)
			}
		})
	}
}

// TestHandle_BreakerStream_PIIPolicyAbort verifies that a 5xx stream the PII
// filter aborts still counts as a failure.
func TestHandle_BreakerStream_PIIPolicyAbort(t *testing.T) {
	t.Parallel()
	url := streamUpstream(t, http.StatusInternalServerError, streamTwoData)
	h := piiHandler(t, piiRegistryExternal(t, url))
	h.CircuitBreakers = probeBreakers(1)
	breaker := h.CircuitBreakers.Get("ext-model")

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(chatBody("ext-model", "hello "+piiTestEmail)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := testApp(t, h).Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if !strings.Contains(string(body), "pii_restore_aborted") {
		t.Fatal("the filter did not abort the stream")
	}
	if got := breaker.CurrentState(); got != circuitbreaker.Open {
		t.Errorf("state = %v, want open", got)
	}
}

// TestHandle_BreakerStream_SettledBeforeStreamEnds verifies that the probe
// answered with a 500 stream is settled while the stream is still running.
func TestHandle_BreakerStream_SettledBeforeStreamEnds(t *testing.T) {
	t.Parallel()
	finish := make(chan struct{})
	var once sync.Once
	closeFinish := func() { once.Do(func() { close(finish) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, streamContent)
		w.(http.Flusher).Flush()
		select {
		case <-finish:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(upstream.Close)

	h, breaker := probeHandler(t, upstream.URL, upstream.URL)
	h.FallbackMaxDepth = 0
	breaker.RecordFailure()
	baseURL := startTestServer(t, h)
	// Runs before the server shutdown and upstream.Close (LIFO).
	t.Cleanup(closeFinish)

	client := &http.Client{Timeout: testTimeout.Timeout}
	resp, err := client.Post(baseURL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"model-a","messages":[],"stream":true}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("content type = %q, want text/event-stream", got)
	}
	first := make([]byte, len(streamContent))
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatalf("read first event: %v", err)
	}
	if string(first) != streamContent {
		t.Fatalf("first event = %q, want %q", first, streamContent)
	}

	if got := breaker.CurrentState(); got != circuitbreaker.Open || !breaker.Permits() {
		t.Errorf("state while streaming = %v, permits = %v, want open with a free slot", got, breaker.Permits())
	}
	closeFinish()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatalf("read rest: %v", err)
	}
}

// TestHandle_BreakerStream_CountedOnce verifies that a truncated 500 stream
// sent to the client counts as one failure, not two.
func TestHandle_BreakerStream_CountedOnce(t *testing.T) {
	t.Parallel()
	url := streamUpstream(t, http.StatusInternalServerError, streamContent)
	h, _ := probeHandler(t, url, url)
	h.FallbackMaxDepth = 0
	h.CircuitBreakers = probeBreakers(2)
	breaker := h.CircuitBreakers.Get(deploymentKey("model-a", "model-a"))
	app := testApp(t, h)

	for i, want := range []circuitbreaker.State{circuitbreaker.Closed, circuitbreaker.Open} {
		if got := probeRequest(t, app, "/v1/chat/completions"); got != http.StatusInternalServerError {
			t.Fatalf("request %d status = %d, want 500 from the upstream", i+1, got)
		}
		if got := breaker.CurrentState(); got != want {
			t.Fatalf("state after request %d = %v, want %v", i+1, got, want)
		}
	}
}
