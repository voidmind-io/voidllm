package proxy

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// postProxy posts body to a /v1 endpoint of h.
func postProxy(t *testing.T, h *ProxyHandler, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := testApp(t, h).Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

var tokenInputRequests = []struct {
	name, path, body string
}{
	{"embeddings int[]", "embeddings", `{"model":"%m","input":[9906,1917]}`},
	{"embeddings int[][]", "embeddings", `{"model":"%m","input":[[9906],[1917]]}`},
	{"embeddings mixed", "embeddings", `{"model":"%m","input":["hello",1917]}`},
	{"completions int[]", "completions", `{"model":"%m","prompt":[9906,1917]}`},
	{"completions int[][]", "completions", `{"model":"%m","prompt":[[9906,1917]]}`},
	{"completions mixed", "completions", `{"model":"%m","prompt":["hello",1917]}`},
	{"rerank", "rerank", `{"model":"%m","query":"q","documents":[[9906,1917]]}`},
}

func TestPII_TokenInputNeverReachesAnonymizingTarget(t *testing.T) {
	t.Parallel()

	for _, tc := range tokenInputRequests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _, calls := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
			h := piiHandler(t, piiRegistryExternal(t, srv.URL))

			status, resp := postProxy(t, h, tc.path, strings.Replace(tc.body, "%m", "ext-model", 1))
			if status != http.StatusBadRequest || errorCode(t, resp) != "token_input_not_anonymizable" {
				t.Fatalf("status = %d body %s, want 400 token_input_not_anonymizable", status, resp)
			}
			if !strings.Contains(resp, "send text instead of token ids") {
				t.Errorf("message does not say what to do: %s", resp)
			}
			if n := atomic.LoadInt32(calls); n != 0 {
				t.Errorf("upstream received %d requests, want 0", n)
			}
		})
	}
}

func TestPII_TokenInputReachesNonAnonymizingTargetUnchanged(t *testing.T) {
	t.Parallel()

	for _, tc := range tokenInputRequests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, last, _ := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
			h := piiHandler(t, piiRegistryInternal(t, srv.URL))

			body := strings.Replace(tc.body, "%m", "int-model", 1)
			status, resp := postProxy(t, h, tc.path, body)
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", status, resp)
			}
			if string(*last) != body {
				t.Errorf("upstream body = %s, want %s", *last, body)
			}
		})
	}
}

func TestPII_TokenInputFallsBackToNonAnonymizingModel(t *testing.T) {
	t.Parallel()

	ext, _, extCalls := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
	internal, last, _ := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
	h := piiChainHandler(t,
		&Model{Name: "a", Provider: "openai", Type: "embedding", BaseURL: ext.URL, APIKey: "k", FallbackModelName: "b"},
		&Model{Name: "b", Provider: "vllm", Type: "embedding", BaseURL: internal.URL, APIKey: "k", destPrivate: true},
	)

	status, resp := postProxy(t, h, "embeddings", `{"model":"a","input":[9906,1917]}`)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", status, resp)
	}
	if n := atomic.LoadInt32(extCalls); n != 0 {
		t.Errorf("anonymizing model received %d requests, want 0", n)
	}
	if !strings.Contains(string(*last), "[9906,1917]") {
		t.Errorf("fallback body = %s", *last)
	}
}

func TestPII_TokenInputFilterRunsBeforeRouterCap(t *testing.T) {
	t.Parallel()

	ext, _, extCalls := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
	internal, _, intCalls := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
	reg := &Registry{models: map[string]*Model{"m": {
		Name: "m", Type: "embedding", Strategy: "round-robin",
		Deployments: []Deployment{
			{Name: "external", Provider: "openai", BaseURL: ext.URL, APIKey: "k"},
			{Name: "internal", Provider: "vllm", BaseURL: internal.URL, APIKey: "k", destPrivate: true},
		},
	}}, aliases: map[string]string{}}
	reg.rebuildSorted()
	h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.PIIEngine = newTestPIIEngine(t)
	h.Router = cappedPicker{}

	status, resp := postProxy(t, h, "embeddings", `{"model":"m","input":[9906]}`)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", status, resp)
	}
	if atomic.LoadInt32(extCalls) != 0 || atomic.LoadInt32(intCalls) != 1 {
		t.Errorf("external %d, internal %d calls, want 0 and 1", atomic.LoadInt32(extCalls), atomic.LoadInt32(intCalls))
	}
}
