package proxy

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const piiAttachmentImage = `{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}`

// attachmentChatBody builds a chat completions body for model with one user
// message holding a text part and one image part.
func attachmentChatBody(model string) string {
	return `{"model":"` + model + `","messages":[{"role":"user","content":[{"type":"text","text":"what is this"},` + piiAttachmentImage + `]}]}`
}

func postChat(t *testing.T, h *ProxyHandler, body string) (int, string) {
	t.Helper()
	app := testApp(t, h)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

const okChatResponse = `{"id":"c","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"ok"}}]}`

func TestPII_AttachmentsRejectedWhenAnonymizing(t *testing.T) {
	t.Parallel()

	srv, _, calls := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
	h := piiHandler(t, piiRegistryExternal(t, srv.URL))

	status, body := postChat(t, h, attachmentChatBody("ext-model"))
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", status, body)
	}
	var eb struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &eb); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if eb.Error.Code != "attachments_not_anonymizable" {
		t.Errorf("code = %q, want attachments_not_anonymizable", eb.Error.Code)
	}
	if eb.Error.Message != attachmentsNotAnonymizableMessage {
		t.Errorf("message = %q", eb.Error.Message)
	}
	if n := atomic.LoadInt32(calls); n != 0 {
		t.Errorf("upstream received %d requests, want 0", n)
	}
}

func TestPII_TextOnlyStillAnonymizedWhenAttachmentTypeNamesAppearInText(t *testing.T) {
	t.Parallel()

	srv, last, _ := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
	h := piiHandler(t, piiRegistryExternal(t, srv.URL))

	body := `{"model":"ext-model","messages":[{"role":"user","content":"explain \"image_url\" and \"file\" for ` + piiTestEmail + `"}]}`
	status, resp := postChat(t, h, body)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", status, resp)
	}
	if strings.Contains(string(*last), piiTestEmail) {
		t.Errorf("upstream received the original email: %s", *last)
	}
}

func TestPII_AttachmentsAllowedToNonAnonymizedDestination(t *testing.T) {
	t.Parallel()

	srv, last, _ := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
	h := piiHandler(t, piiRegistryInternal(t, srv.URL))

	body := attachmentChatBody("int-model")
	status, resp := postChat(t, h, body)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", status, resp)
	}
	if string(*last) != body {
		t.Errorf("passthrough body changed:\n got  %s\n want %s", *last, body)
	}
}

func TestPII_AttachmentsFallBackToNonAnonymizedModel(t *testing.T) {
	t.Parallel()

	extSrv, _, extCalls := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
	intSrv, last, intCalls := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})

	ext := &Model{
		Name: "ext-model", Provider: "openai", Type: "chat", BaseURL: extSrv.URL, APIKey: "k1",
		FallbackModelName: "int-model",
	}
	internal := &Model{
		Name: "int-model", Provider: "vllm", Type: "chat", BaseURL: intSrv.URL, APIKey: "k2",
		destPrivate: true,
	}
	reg := &Registry{
		models:  map[string]*Model{"ext-model": ext, "int-model": internal},
		aliases: make(map[string]string),
	}
	reg.rebuildSorted()

	h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.PIIEngine = newTestPIIEngine(t)
	h.FallbackMaxDepth = 1

	status, resp := postChat(t, h, attachmentChatBody("ext-model"))
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", status, resp)
	}
	if n := atomic.LoadInt32(extCalls); n != 0 {
		t.Errorf("anonymizing model received %d requests, want 0", n)
	}
	if n := atomic.LoadInt32(intCalls); n != 1 {
		t.Errorf("fallback model received %d requests, want 1", n)
	}
	if !strings.Contains(string(*last), "iVBORw0KGgo=") {
		t.Errorf("fallback did not receive the attachment: %s", *last)
	}
}

func TestPassthroughProvidersKeepAttachmentBytes(t *testing.T) {
	t.Parallel()

	for _, provider := range []string{"openai", "vllm", "ollama", "custom"} {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()
			srv, last, _ := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
			m := &Model{Name: "pt-model", Provider: provider, Type: "chat", BaseURL: srv.URL, APIKey: "k"}
			reg := &Registry{models: map[string]*Model{"pt-model": m}, aliases: make(map[string]string)}
			reg.rebuildSorted()
			h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))

			body := `{"model":"pt-model","messages":[{"role":"user","content":[{"type":"text","text":"x"},` + piiAttachmentImage +
				`,{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjQK"}},` +
				`{"type":"image_url","image_url":{"url":"https://example.com/a.png","detail":"low"}}]}]}`
			status, resp := postChat(t, h, body)
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", status, resp)
			}
			if string(*last) != body {
				t.Errorf("upstream body differs from client body:\n got  %s\n want %s", *last, body)
			}
		})
	}
}

// piiChainHandler builds a handler over the given models with a fallback
// chain of depth 2 and an active PII engine.
func piiChainHandler(t *testing.T, models ...*Model) *ProxyHandler {
	t.Helper()
	reg := &Registry{models: map[string]*Model{}, aliases: make(map[string]string)}
	for _, m := range models {
		reg.models[m.Name] = m
	}
	reg.rebuildSorted()
	h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.PIIEngine = newTestPIIEngine(t)
	h.FallbackMaxDepth = 2
	return h
}

func errorCode(t *testing.T, body string) string {
	t.Helper()
	var eb struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &eb); err != nil {
		t.Fatalf("unmarshal %q: %v", body, err)
	}
	return eb.Error.Code
}

func TestPII_EscapedAttachmentTypesAreBlocked(t *testing.T) {
	t.Parallel()

	bodies := map[string]string{
		"escaped image_url value": `{"model":"ext-model","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]}]}`,
		"escaped file value":      `{"model":"ext-model","messages":[{"role":"user","content":[{"type":"file","file":{"file_data":"data:application/pdf;base64,JVBERi0xLjQK"}}]}]}`,
		"escaped input_image":     `{"model":"ext-model","messages":[{"role":"user","content":[{"type":"input_image","image_url":"x"}]}]}`,
		"escaped keys":            `{"model":"ext-model","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, _, calls := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
			status, resp := postChat(t, piiHandler(t, piiRegistryExternal(t, srv.URL)), body)
			if status != http.StatusBadRequest || errorCode(t, resp) != "attachments_not_anonymizable" {
				t.Fatalf("status = %d body %s, want 400 attachments_not_anonymizable", status, resp)
			}
			if n := atomic.LoadInt32(calls); n != 0 {
				t.Errorf("upstream received %d requests, want 0", n)
			}
		})
	}
}

func TestPII_MixedChainKeepsMostInformativeError(t *testing.T) {
	t.Parallel()

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"boom"}}`)
	}))
	t.Cleanup(failing.Close)
	ext, _, _ := captureUpstream(t, http.StatusOK, okChatResponse, nil)

	t.Run("blocked, failing upstream, blocked reports the upstream failure", func(t *testing.T) {
		t.Parallel()
		h := piiChainHandler(t,
			&Model{Name: "a", Provider: "openai", Type: "chat", BaseURL: ext.URL, APIKey: "k", FallbackModelName: "b"},
			&Model{Name: "b", Provider: "vllm", Type: "chat", BaseURL: failing.URL, APIKey: "k", destPrivate: true, FallbackModelName: "c"},
			&Model{Name: "c", Provider: "openai", Type: "chat", BaseURL: ext.URL, APIKey: "k"},
		)
		status, resp := postChat(t, h, attachmentChatBody("a"))
		if status != http.StatusBadGateway || errorCode(t, resp) != "upstream_unavailable" {
			t.Fatalf("status = %d body %s, want 502 upstream_unavailable", status, resp)
		}
	})

	t.Run("blocked chain without a usable hop reports attachments", func(t *testing.T) {
		t.Parallel()
		h := piiChainHandler(t,
			&Model{Name: "a", Provider: "openai", Type: "chat", BaseURL: ext.URL, APIKey: "k", FallbackModelName: "c"},
			&Model{Name: "c", Provider: "openai", Type: "chat", BaseURL: ext.URL, APIKey: "k"},
		)
		status, resp := postChat(t, h, attachmentChatBody("a"))
		if status != http.StatusBadRequest || errorCode(t, resp) != "attachments_not_anonymizable" {
			t.Fatalf("status = %d body %s, want 400 attachments_not_anonymizable", status, resp)
		}
	})

	t.Run("blocked then failing hop then eligible hop is served", func(t *testing.T) {
		t.Parallel()
		okSrv, last, _ := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
		h := piiChainHandler(t,
			&Model{Name: "a", Provider: "openai", Type: "chat", BaseURL: ext.URL, APIKey: "k", FallbackModelName: "b"},
			&Model{Name: "b", Provider: "vllm", Type: "chat", BaseURL: failing.URL, APIKey: "k", destPrivate: true, FallbackModelName: "c"},
			&Model{Name: "c", Provider: "vllm", Type: "chat", BaseURL: okSrv.URL, APIKey: "k", destPrivate: true},
		)
		status, resp := postChat(t, h, attachmentChatBody("a"))
		if status != http.StatusOK {
			t.Fatalf("status = %d body %s, want 200", status, resp)
		}
		if !strings.Contains(string(*last), "iVBORw0KGgo=") {
			t.Errorf("served hop did not receive the attachment: %s", *last)
		}
	})
}

// piiRejectedToolBody is a text-only request the anonymizer refuses: a tool
// name that looks like a phone number.
const piiRejectedToolBody = `{"model":"a","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"tool_0301234567","parameters":{}}}]}`

func TestPII_AnonymizerFailureDoesNotBlockNonAnonymizingFallback(t *testing.T) {
	t.Parallel()

	ext, extLast, extCalls := captureUpstream(t, http.StatusOK, okChatResponse, nil)
	internal, last, _ := captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})

	t.Run("served by the non-anonymizing fallback", func(t *testing.T) {
		t.Parallel()
		h := piiChainHandler(t,
			&Model{Name: "a", Provider: "openai", Type: "chat", BaseURL: ext.URL, APIKey: "k", FallbackModelName: "b"},
			&Model{Name: "b", Provider: "vllm", Type: "chat", BaseURL: internal.URL, APIKey: "k", destPrivate: true},
		)
		status, resp := postChat(t, h, piiRejectedToolBody)
		if status != http.StatusOK {
			t.Fatalf("status = %d body %s, want 200", status, resp)
		}
		if !strings.Contains(string(*last), "tool_0301234567") {
			t.Errorf("fallback did not receive the original body: %s", *last)
		}
	})

	t.Run("no usable hop yields 422", func(t *testing.T) {
		t.Parallel()
		h := piiChainHandler(t, &Model{Name: "a", Provider: "openai", Type: "chat", BaseURL: ext.URL, APIKey: "k"})
		status, resp := postChat(t, h, piiRejectedToolBody)
		if status != http.StatusUnprocessableEntity || errorCode(t, resp) != "pii_policy" {
			t.Fatalf("status = %d body %s, want 422 pii_policy", status, resp)
		}
	})

	if n := atomic.LoadInt32(extCalls); n != 0 {
		t.Errorf("anonymizing upstream received %d requests (%s), want 0", n, *extLast)
	}
}
