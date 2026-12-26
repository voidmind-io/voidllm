package proxy

// breaker_probe_test.go pins that a breaker probe is settled when the request
// leaves a deployment for the fallback model. Threshold 1 and a one nanosecond
// timeout make every request after a failure the half-open probe, so no test
// here has to wait. Tests that count failures use a threshold of 2.

import (
	"errors"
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
