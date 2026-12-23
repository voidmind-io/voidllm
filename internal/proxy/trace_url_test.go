package proxy_test

// trace_url_test.go verifies that text a caller puts into the path or query of
// an images or audio request reaches no span, log line or metric.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestTracing_CallerPathAndQueryNotExported(t *testing.T) {
	t.Parallel()

	const pathMarker, queryMarker = "zzpathmarker", "zzquerymarker"

	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	tests := []struct {
		name     string
		provider string
		dead     bool
		path     string
		wantURL  string
	}{
		{name: "images subpath", provider: "openai", path: "images/" + pathMarker, wantURL: "/images/{path}"},
		{name: "audio subpath", provider: "openai", path: "audio/speech/" + pathMarker, wantURL: "/audio/{path}"},
		{name: "known images endpoint", provider: "openai", path: "images/generations", wantURL: "/images/generations"},
		{name: "known audio endpoint", provider: "openai", path: "audio/speech", wantURL: "/audio/speech"},
		{name: "azure", provider: "azure", path: "audio/" + pathMarker,
			wantURL: "/openai/deployments/dep/audio/{path}?api-version=2024-02-01"},
		{name: "transport error", provider: "openai", dead: true, path: "images/" + pathMarker, wantURL: "/images/{path}"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			up := jsonUpstream(t, http.StatusOK, ceChatJSON(1, 1))
			baseURL := up.srv.URL
			if tc.dead {
				baseURL = deadURL
			}
			m := config.ModelConfig{Name: "m", Provider: tc.provider, BaseURL: baseURL, APIKey: upstreamSecret}
			if tc.provider == "azure" {
				m.AzureDeployment, m.AzureAPIVersion = "dep", "2024-02-01"
			}
			env := newNHEnv(t, nhOpts{models: []config.ModelConfig{m}})
			recorder := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			env.h.Tracer = tp.Tracer("test")

			env.post(t, "/v1/"+tc.path+"?q="+queryMarker, ceChatBody("m", false))
			if err := tp.Shutdown(t.Context()); err != nil {
				t.Fatalf("shutdown tracer: %v", err)
			}

			var spans strings.Builder
			var urls []string
			for _, span := range recorder.Ended() {
				fmt.Fprintf(&spans, "%s %s", span.Name(), span.Status().Description)
				for _, a := range span.Attributes() {
					fmt.Fprintf(&spans, " %s=%s", a.Key, a.Value.String())
					if a.Key == "url.full" {
						urls = append(urls, a.Value.String())
					}
				}
				for _, ev := range span.Events() {
					for _, a := range ev.Attributes {
						fmt.Fprintf(&spans, " %s=%s", a.Key, a.Value.String())
					}
				}
			}
			if len(urls) != 1 || urls[0] != baseURL+tc.wantURL {
				t.Errorf("url.full = %q, want %q", urls, baseURL+tc.wantURL)
			}

			families, err := prometheus.DefaultGatherer.Gather()
			if err != nil {
				t.Fatalf("gather metrics: %v", err)
			}
			var exported strings.Builder
			for _, f := range families {
				exported.WriteString(f.String())
			}

			for sink, text := range map[string]string{"spans": spans.String(), "logs": env.logs.String(), "metrics": exported.String()} {
				for _, marker := range []string{pathMarker, queryMarker} {
					if strings.Contains(text, marker) {
						t.Errorf("%s contain %s: %s", sink, marker, text)
					}
				}
			}

			// Forwarding is unchanged: the upstream receives the caller's path.
			if !tc.dead && !strings.HasSuffix(up.lastReq().Path, "/"+tc.path) {
				t.Errorf("upstream path = %q, want suffix %q", up.lastReq().Path, tc.path)
			}
		})
	}
}
