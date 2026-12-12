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

	for _, provider := range []string{"anthropic", "gemini"} {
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
	reg, err := NewRegistry([]config.ModelConfig{{
		Name:     "m",
		Provider: provider,
		BaseURL:  upstreamURL,
		APIKey:   "k",
	}})
	if err != nil {
		t.Fatal(err)
	}
	return NewProxyHandler(reg, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
}
