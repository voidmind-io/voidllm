package proxy

// breaker_probe_test.go pins that a breaker probe is settled when the request
// leaves a deployment for the fallback model. Threshold 1 and a one nanosecond
// timeout make every request after a failure the half-open probe, so no test
// here has to wait.

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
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

// probeHandler returns a handler for model-a, which falls back to model-b, and
// the breaker of model-a.
func probeHandler(t *testing.T, urlA, urlB string) (*ProxyHandler, *circuitbreaker.Breaker) {
	t.Helper()
	h := NewProxyHandler(testRegistryWithFallback(t, urlA, urlB), slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.FallbackMaxDepth = 1
	h.CircuitBreakers = circuitbreaker.NewRegistry(circuitbreaker.Config{
		Enabled: true, Threshold: 1, Timeout: time.Nanosecond, HalfOpenMax: 1,
	})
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

// TestHandle_BreakerProbe_EventStreamErrorCounts verifies that in the closed
// state an event stream 5xx that is left for the fallback counts as a failure.
func TestHandle_BreakerProbe_EventStreamErrorCounts(t *testing.T) {
	t.Parallel()
	a, b := newProbeUpstream(t), newProbeUpstream(t)
	h, breaker := probeHandler(t, a.url, b.url)
	a.set(http.StatusBadGateway, "text/event-stream")

	probeRequest(t, testApp(t, h), "/v1/chat/completions")

	if got := breaker.CurrentState(); got != circuitbreaker.Open {
		t.Errorf("state = %v, want open", got)
	}
}

// TestHandle_BreakerProbe_CountTokensStaysNeutral verifies that token counting
// gives no verdict about the deployment, streamed or not.
func TestHandle_BreakerProbe_CountTokensStaysNeutral(t *testing.T) {
	t.Parallel()
	a, b := newProbeUpstream(t), newProbeUpstream(t)
	h, breaker := probeHandler(t, a.url, b.url)
	for _, name := range []string{"model-a", "model-b"} {
		h.Registry.models[name].Provider = "anthropic"
	}
	app := testApp(t, h)
	breaker.RecordFailure()
	a.set(http.StatusServiceUnavailable, "text/event-stream")

	probeRequest(t, app, "/v1/messages/count_tokens")

	if a.calls.Load() != 1 || b.calls.Load() != 1 {
		t.Fatalf("calls a/b = %d/%d, want 1/1", a.calls.Load(), b.calls.Load())
	}
	if got := breaker.CurrentState(); got != circuitbreaker.HalfOpen || !breaker.Permits() {
		t.Errorf("state = %v, permits = %v, want half_open with a free slot", got, breaker.Permits())
	}
}

// TestHandle_BreakerProbe_ConnectionError verifies that a probe that cannot
// connect is settled before the fallback takes over.
func TestHandle_BreakerProbe_ConnectionError(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	b := newProbeUpstream(t)
	h, breaker := probeHandler(t, closed.URL, b.url)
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
