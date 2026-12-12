package proxy

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestPayloadNeverReachesLogsOrErrors drives malformed client requests and a
// malformed upstream response through the real handler and asserts that a
// marker embedded in the payload appears neither in captured logs nor in the
// client response, with statuses unchanged.
func TestPayloadNeverReachesLogsOrErrors(t *testing.T) {
	t.Parallel()

	const marker = "PRIVACY-MARKER-9f3c"

	clientBodies := map[string]string{
		"role wrong type":    `{"model":"%s","messages":[{"role":123,"content":"` + marker + `"}]}`,
		"messages not array": `{"model":"%s","messages":"` + marker + `"}`,
		"tools as string":    `{"model":"%s","messages":[{"role":"user","content":"hi"}],"tools":"` + marker + `"}`,
		"tool_choice garbage": `{"model":"%s","messages":[{"role":"user","content":"hi"}],` +
			`"tools":[{"type":"function","function":{"name":"f","parameters":{}}}],"tool_choice":[1,"` + marker + `"]}`,
		"truncated json": `{"model":"%s","messages":[{"role":"user","content":"` + marker,
	}

	for _, provider := range []string{"anthropic", "gemini", "bedrock"} {
		for name, tmpl := range clientBodies {
			t.Run("request/"+provider+"/"+name, func(t *testing.T) {
				t.Parallel()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{}`)
				}))
				defer srv.Close()

				logs := &lockedBuffer{}
				h := privacyHandler(t, provider, srv.URL, logs)
				body := strings.Replace(tmpl, "%s", "m", 1)
				status, resp := postChat(t, h, body)
				if status != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400; body %s", status, resp)
				}
				if strings.Contains(resp, marker) {
					t.Errorf("client response contains payload marker: %s", resp)
				}
				if strings.Contains(logs.String(), marker) {
					t.Errorf("logs contain payload marker: %s", logs.String())
				}
			})
		}

		t.Run("response/"+provider, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"content":[{"type":"text","text":"`+marker+`"`)
			}))
			defer srv.Close()

			logs := &lockedBuffer{}
			h := privacyHandler(t, provider, srv.URL, logs)
			status, resp := postChat(t, h, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
			if status != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502; body %s", status, resp)
			}
			if strings.Contains(resp, marker) {
				t.Errorf("client response contains payload marker: %s", resp)
			}
			if strings.Contains(logs.String(), marker) {
				t.Errorf("logs contain payload marker: %s", logs.String())
			}
			if !strings.Contains(logs.String(), "transform_failed") {
				t.Errorf("expected fixed category in logs, got: %s", logs.String())
			}
		})
	}
}

func privacyHandler(t *testing.T, provider, upstreamURL string, logs io.Writer) *ProxyHandler {
	t.Helper()
	mc := config.ModelConfig{
		Name:     "m",
		Provider: provider,
		BaseURL:  upstreamURL,
		APIKey:   "k",
	}
	if provider == "bedrock" {
		mc.Region = "eu-central-1"
		mc.BedrockModelID = bhModelID
	}
	reg, err := NewRegistry([]config.ModelConfig{mc})
	if err != nil {
		t.Fatal(err)
	}
	return NewProxyHandler(reg, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

// TestPayloadNeverReachesLogsOrErrors_Streaming sends a streaming request
// whose upstream emits an unparsable SSE event containing a marker, and
// asserts the marker reaches neither the logs nor the client stream.
func TestPayloadNeverReachesLogsOrErrors_Streaming(t *testing.T) {
	t.Parallel()

	const marker = "PRIVACY-MARKER-5b2d"

	for _, provider := range []string{"anthropic", "gemini"} {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: message_start\ndata: {not json "+marker+"\n\n")
				_, _ = io.WriteString(w, "data: {\"candidates\":[{\"x\":"+marker+"\n\n")
			}))
			defer srv.Close()

			logs := &lockedBuffer{}
			h := privacyHandler(t, provider, srv.URL, logs)
			status, resp := postChat(t, h, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
			if status != http.StatusOK && status != http.StatusBadGateway {
				t.Fatalf("unexpected status %d; body %s", status, resp)
			}
			if strings.Contains(resp, marker) {
				t.Errorf("client stream contains payload marker: %s", resp)
			}
			if strings.Contains(logs.String(), marker) {
				t.Errorf("logs contain payload marker: %s", logs.String())
			}
		})
	}
}
