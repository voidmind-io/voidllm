package proxy_test

// trace_url_test.go verifies that text a caller puts into the path or query of
// a request, and credentials in the configured base URL, reach no span, log
// line or metric.

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestTracing_CallerAndBaseURLSecretsNotExported verifies for successful and
// failing requests that neither the caller's path and query nor the credentials
// in the configured base URL reach a span, log line or metric, while the
// upstream still receives the complete URL.
func TestTracing_CallerAndBaseURLSecretsNotExported(t *testing.T) {
	t.Parallel()

	const pathMarker, queryMarker = "zzpathmarker", "zzquerymarker"
	const basePath, baseQuery = "/zzbasepath/v1", "key=zzbasequery"

	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	tests := []struct {
		name     string
		model    config.ModelConfig
		dead     bool
		short    bool // the upstream announces more body than it sends
		query    bool // the base URL carries a query
		path     string
		wantURL  string // url.full without scheme and host, "" for no span
		upPath   string
		upQuery  string
		wantLogs string
	}{
		{name: "images subpath", path: "images/" + pathMarker, wantURL: "/images/{path}",
			upPath: basePath + "/images/" + pathMarker},
		{name: "audio subpath", path: "audio/speech/" + pathMarker, wantURL: "/audio/{path}",
			upPath: basePath + "/audio/speech/" + pathMarker},
		{name: "known images endpoint", path: "images/generations", wantURL: "/images/generations",
			upPath: basePath + "/images/generations"},
		{name: "known audio endpoint", path: "audio/speech", wantURL: "/audio/speech",
			upPath: basePath + "/audio/speech"},
		{name: "query in base URL", query: true, path: "images/generations", wantURL: "/images/generations",
			upPath: basePath, upQuery: baseQuery + "/images/generations"},
		{name: "azure", model: config.ModelConfig{Provider: "azure", AzureDeployment: "dep", AzureAPIVersion: "2024-02-01"},
			path: "audio/" + pathMarker, wantURL: "/openai/deployments/dep/audio/{path}?api-version=2024-02-01",
			upPath:  basePath + "/openai/deployments/dep/audio/" + pathMarker,
			upQuery: "api-version=2024-02-01"},
		{name: "vertex pattern entry",
			model: config.ModelConfig{Name: "gemini-*", Match: "prefix", Provider: "vertex", GCPProject: "p", GCPLocation: "l"},
			path:  "chat/completions", wantURL: "/v1/projects/p/locations/l/publishers/google/models/{model}:generateContent",
			upPath: basePath + "/v1/projects/p/locations/l/publishers/google/models/gemini-zzmodelmarker:generateContent"},
		{name: "transport error", dead: true, path: "images/" + pathMarker, wantURL: "/images/{path}",
			wantLogs: "upstream request failed"},
		{name: "response read error", short: true, path: "chat/completions", wantURL: "/chat/completions",
			upPath: basePath + "/chat/completions", wantLogs: "failed to read upstream response"},
		{name: "request build error",
			model: config.ModelConfig{Provider: "azure", AzureDeployment: "%zz"},
			path:  "chat/completions", wantLogs: "failed to build upstream request"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			up := newNHUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
				w.Header().Set("Content-Type", "application/json")
				if tc.short {
					w.Header().Set("Content-Length", "1000")
				}
				if _, err := io.WriteString(w, ceChatJSON(1, 1)); err != nil {
					t.Errorf("write response: %v", err)
				}
			})
			origin := up.srv.URL
			if tc.dead {
				origin = deadURL
			}
			m := tc.model
			requested := m.Name
			if m.Name == "" {
				m.Name, requested = "m", "m"
			}
			if m.Match != "" {
				requested = "gemini-zzmodelmarker"
			}
			if m.Provider == "" {
				m.Provider = "openai"
			}
			m.APIKey = upstreamSecret
			m.BaseURL = strings.Replace(origin, "://", "://zzbaseuser:zzbasepass@", 1) + basePath
			if tc.query {
				m.BaseURL += "?" + baseQuery
			}
			env := newNHEnv(t, nhOpts{models: []config.ModelConfig{m}})
			recorder := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			env.h.Tracer = tp.Tracer("test")

			env.post(t, "/v1/"+tc.path+"?q="+queryMarker, ceChatBody(requested, false))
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
			var wantURLs []string
			if tc.wantURL != "" {
				wantURLs = []string{origin + tc.wantURL}
			}
			if !slices.Equal(urls, wantURLs) {
				t.Errorf("url.full = %q, want %q", urls, wantURLs)
			}

			families, err := prometheus.DefaultGatherer.Gather()
			if err != nil {
				t.Fatalf("gather metrics: %v", err)
			}
			var exported strings.Builder
			for _, f := range families {
				exported.WriteString(f.String())
			}

			logs := env.logs.String()
			if !strings.Contains(logs, tc.wantLogs) {
				t.Errorf("logs lack %q: %s", tc.wantLogs, logs)
			}
			// The requested model id of a pattern entry is logged and metered by
			// design; only url.full replaces it, which is compared above.
			for sink, text := range map[string]string{"spans": spans.String(), "logs": logs, "metrics": exported.String()} {
				for _, marker := range []string{pathMarker, queryMarker, "zzbase"} {
					if strings.Contains(text, marker) {
						t.Errorf("%s contain %s: %s", sink, marker, text)
					}
				}
			}

			// Forwarding is unchanged: the upstream receives the complete URL.
			if got := up.lastReq(); got.Path != tc.upPath || got.Query != tc.upQuery {
				t.Errorf("upstream path = %q query = %q, want %q and %q", got.Path, got.Query, tc.upPath, tc.upQuery)
			}
		})
	}
}
