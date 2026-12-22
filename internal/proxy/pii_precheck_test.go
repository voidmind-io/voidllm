package proxy

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/voidmind-io/voidllm/internal/circuitbreaker"
	"github.com/voidmind-io/voidllm/internal/pii"
)

// precheckUpstream is a capturing upstream that answers like a chat model.
func precheckUpstream(t *testing.T) (*httptest.Server, *[]byte, *int32) {
	t.Helper()
	return captureUpstream(t, http.StatusOK, okChatResponse, map[string]string{"Content-Type": "application/json"})
}

func TestPII_OpaqueContentNeverReachesAnonymizingTarget(t *testing.T) {
	t.Parallel()

	const image = `{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}`
	tests := []struct {
		name, path, body, code string
	}{
		{"prompt_embeds base64", "completions", `{"model":"ext-model","prompt_embeds":"UEsDBAAA"}`, "token_input_not_anonymizable"},
		{"prompt_embeds list", "completions", `{"model":"ext-model","prompt":"a","prompt_embeds":["UEsDBAAA"]}`, "token_input_not_anonymizable"},
		{"prompt_embeds numbers", "completions", `{"model":"ext-model","prompt_embeds":[[0.5,0.25]]}`, "token_input_not_anonymizable"},
		{"reasoning part", "chat/completions", `{"model":"ext-model","messages":[{"role":"assistant","reasoning":{"type":"prompt_embeds","data":"UEsDBAAA"}}]}`, "token_input_not_anonymizable"},
		{"content part", "chat/completions", `{"model":"ext-model","messages":[{"role":"user","content":[{"type":"prompt_embeds","data":"UEsDBAAA"}]}]}`, "attachments_not_anonymizable"},
		{"rerank image document", "rerank", `{"model":"ext-model","query":"q","documents":[{"content":[` + image + `]}]}`, "attachments_not_anonymizable"},
		{"score image query", "score", `{"model":"ext-model","queries":{"content":[` + image + `]},"documents":["d"]}`, "attachments_not_anonymizable"},
		{"token ids in a document", "rerank", `{"model":"ext-model","query":"q","documents":[{"text":"a","token_ids":[9906,1917]}]}`, "token_input_not_anonymizable"},
		{"input_ids in a document", "rerank", `{"model":"ext-model","query":"q","documents":[{"meta":{"input_ids":[[9906]]}}]}`, "token_input_not_anonymizable"},
		{"prompt_token_ids in kv transfer", "chat/completions", `{"model":"ext-model","messages":[{"role":"user","content":"hi"}],"kv_transfer_params":{"prompt_token_ids":[9906]}}`, "token_input_not_anonymizable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ext, _, calls := precheckUpstream(t)
			status, resp := postProxy(t, piiHandler(t, piiRegistryExternal(t, ext.URL)), tc.path, tc.body)
			if status != http.StatusBadRequest || errorCode(t, resp) != tc.code {
				t.Errorf("status = %d body %s, want 400 %s", status, resp, tc.code)
			}
			if n := atomic.LoadInt32(calls); n != 0 {
				t.Errorf("upstream received %d requests, want 0", n)
			}
		})
	}
}

func TestPII_NumericMetadataStillWorks(t *testing.T) {
	t.Parallel()

	ext, last, _ := precheckUpstream(t)
	body := `{"model":"ext-model","query":"q","documents":[{"text":"mail ` + piiTestEmail + `","year":2020,"scores":[1,2],"token_ids":"none"}],"stop_token_ids":[1],"prompt_embeds":null}`
	status, resp := postProxy(t, piiHandler(t, piiRegistryExternal(t, ext.URL)), "rerank", body)
	if status != http.StatusOK {
		t.Fatalf("status = %d, body %s", status, resp)
	}
	if strings.Contains(string(*last), piiTestEmail) || !strings.Contains(string(*last), "2020") {
		t.Errorf("upstream body = %s", *last)
	}
}

// A field drop_params removes before sending does not decide whether the
// request can be anonymized.
func TestPII_DroppedFieldDoesNotBlockDeployment(t *testing.T) {
	t.Parallel()

	for name, field := range map[string]string{"stop": `"stop":[9906]`, "logit_bias": `"logit_bias":{"a":1}`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ext, last, _ := precheckUpstream(t)
			h := piiChainHandler(t, &Model{Name: "m", Provider: "openai", Type: "chat", BaseURL: ext.URL, APIKey: "k", DropParams: []string{name}})
			body := `{"model":"m",` + field + `,"messages":[{"role":"user","content":"` + piiTestEmail + `"}]}`
			status, resp := postChat(t, h, body)
			if status != http.StatusOK {
				t.Fatalf("status = %d, body %s", status, resp)
			}
			if strings.Contains(string(*last), name) || strings.Contains(string(*last), piiTestEmail) {
				t.Errorf("upstream body = %s", *last)
			}
		})
	}
}

// withoutPicker offers every deployment but one, like the router does for a
// deployment whose circuit breaker is open.
type withoutPicker struct{ name string }

// Pick implements DeploymentPicker.
func (p withoutPicker) Pick(m Model) []Deployment {
	return slices.DeleteFunc(slices.Clone(m.Deployments), func(d Deployment) bool { return d.Name == p.name })
}

// A model whose only eligible deployment is unavailable still falls back.
func TestPII_BlockedAndUnavailableDeploymentsFallBack(t *testing.T) {
	t.Parallel()

	bodies := map[string]string{
		"token input": `{"model":"m","input":[9906]}`,
		"attachment":  `{"model":"m","messages":[{"role":"user","content":[` + piiAttachmentImage + `]}]}`,
	}
	for name, body := range bodies {
		for _, how := range []string{"filtered by the router", "breaker refuses"} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				ext, _, extCalls := precheckUpstream(t)
				down, _, downCalls := precheckUpstream(t)
				fallback, _, fallbackCalls := precheckUpstream(t)
				reg := &Registry{models: map[string]*Model{
					"m": {Name: "m", Type: "chat", Strategy: "round-robin", FallbackModelName: "f", Deployments: []Deployment{
						{Name: "external", Provider: "openai", BaseURL: ext.URL, APIKey: "k"},
						{Name: "internal", Provider: "vllm", BaseURL: down.URL, APIKey: "k", destPrivate: true},
					}},
					"f": {Name: "f", Type: "chat", Provider: "vllm", BaseURL: fallback.URL, APIKey: "k", destPrivate: true},
				}, aliases: map[string]string{}}
				reg.rebuildSorted()
				h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
				h.PIIEngine = newTestPIIEngine(t)
				h.FallbackMaxDepth = 1
				if how == "breaker refuses" {
					h.Router = cappedPicker{}
					h.CircuitBreakers = circuitbreaker.NewRegistry(circuitbreaker.Config{Enabled: true, Threshold: 1, Timeout: testTimeout.Timeout * 100, HalfOpenMax: 1})
					h.CircuitBreakers.Get(deploymentKey("m", "internal")).RecordFailure()
				} else {
					h.Router = withoutPicker{name: "internal"}
				}

				path := "chat/completions"
				if name == "token input" {
					path = "embeddings"
				}
				status, resp := postProxy(t, h, path, body)
				if status != http.StatusOK {
					t.Fatalf("status = %d, body %s", status, resp)
				}
				if atomic.LoadInt32(extCalls) != 0 || atomic.LoadInt32(downCalls) != 0 || atomic.LoadInt32(fallbackCalls) != 1 {
					t.Errorf("calls external %d, down %d, fallback %d, want 0, 0, 1",
						atomic.LoadInt32(extCalls), atomic.LoadInt32(downCalls), atomic.LoadInt32(fallbackCalls))
				}
			})
		}
	}
}

func TestPII_PreviewAnswersLikeTheLiveRoute(t *testing.T) {
	t.Parallel()

	const msg = `"messages":[{"role":"user","content":"hi"}]`
	tests := map[string]string{
		"token input":   `{"model":"ext-model",` + msg + `,"prompt":[9906]}`,
		"prompt_embeds": `{"model":"ext-model",` + msg + `,"prompt_embeds":"UEsDBAAA"}`,
		"attachment":    `{"model":"ext-model","messages":[{"role":"user","content":[` + piiAttachmentImage + `]}]}`,
		"duplicate key": `{"model":"ext-model",` + msg + `,"seed":1,"seed":2}`,
		"key with PII":  `{"model":"ext-model",` + msg + `,"` + piiTestEmail + `":true}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ext, _, calls := precheckUpstream(t)
			env := newPreviewEnv(t, piiHandler(t, piiRegistryExternal(t, ext.URL)))
			liveStatus, _, live := env.post(t, "/v1/chat/completions", body)
			status, _, preview := env.post(t, previewPath, body)
			if liveStatus == http.StatusOK {
				t.Fatalf("live route served it: %s", live)
			}
			if status != liveStatus || preview != stripRequestID(live, preview) {
				t.Errorf("preview %d %s, live %d %s", status, preview, liveStatus, live)
			}
			if n := atomic.LoadInt32(calls); n != 0 {
				t.Errorf("upstream received %d requests, want 0", n)
			}
		})
	}
}

func TestPII_UnknownTopLevelKeyWithPIIIsRefused(t *testing.T) {
	t.Parallel()

	tests := map[string]struct{ path, body string }{
		"chat":     {"chat/completions", `{"model":"ext-model","messages":[{"role":"user","content":"hi"}],"` + piiTestEmail + `":true}`},
		"messages": {"messages", `{"model":"ext-model","max_tokens":5,"messages":[{"role":"user","content":"hi"}],"` + piiTestEmail + `":true}`},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ext, _, calls := precheckUpstream(t)
			reg := piiRegistryExternal(t, ext.URL)
			if tc.path == "messages" {
				reg.models["ext-model"].Provider = "anthropic"
			}
			status, resp := postProxy(t, piiHandler(t, reg), tc.path, tc.body)
			if status != http.StatusUnprocessableEntity {
				t.Errorf("status = %d body %s, want 422", status, resp)
			}
			if n := atomic.LoadInt32(calls); n != 0 {
				t.Errorf("upstream received %d requests, want 0", n)
			}
		})
	}
}

// The body rewrite of a fallback drops duplicate keys. A request with them is
// judged as the client sent it.
func TestPII_DuplicateKeysAreNotLaunderedByFallback(t *testing.T) {
	t.Parallel()

	failing, _, _ := captureUpstream(t, http.StatusInternalServerError, `{}`, nil)
	ext, _, extCalls := precheckUpstream(t)
	h := piiChainHandler(t,
		&Model{Name: "a", Provider: "vllm", Type: "chat", BaseURL: failing.URL, APIKey: "k", destPrivate: true, FallbackModelName: "b"},
		&Model{Name: "b", Provider: "openai", Type: "chat", BaseURL: ext.URL, APIKey: "k"},
	)
	status, resp := postChat(t, h, `{"model":"a","seed":1,"seed":2,"messages":[{"role":"user","content":"hi"}]}`)
	if n := atomic.LoadInt32(extCalls); n != 0 {
		t.Errorf("anonymizing model received %d requests (status %d %s), want 0", n, status, resp)
	}
}

// stripRequestID returns live with its request id replaced by the one of
// preview, so that two error bodies can be compared.
func stripRequestID(live, preview string) string {
	id := func(body string) string {
		_, rest, ok := strings.Cut(body, `"request_id":"`)
		if !ok {
			return ""
		}
		value, _, _ := strings.Cut(rest, `"`)
		return value
	}
	if id(live) == "" || id(preview) == "" {
		return live
	}
	return strings.Replace(live, id(live), id(preview), 1)
}

// Each hop is anonymized without the parameters its own model drops, and the
// preview leaves them out the same way.
func TestPII_DroppedFieldsPerHopAndInPreview(t *testing.T) {
	t.Parallel()

	failing, _, _ := captureUpstream(t, http.StatusInternalServerError, `{}`, nil)
	second, last, _ := precheckUpstream(t)
	h := piiChainHandler(t,
		&Model{Name: "a", Provider: "openai", Type: "chat", BaseURL: failing.URL, APIKey: "k", FallbackModelName: "b"},
		&Model{Name: "b", Provider: "openai", Type: "chat", BaseURL: second.URL, APIKey: "k", DropParams: []string{"stop"}},
		&Model{Name: "c", Provider: "openai", Type: "chat", BaseURL: second.URL, APIKey: "k", DropParams: []string{"stop"}},
	)
	body := `{"model":"a","stop":["x"],"messages":[{"role":"user","content":"` + piiTestEmail + `"}]}`
	status, resp := postChat(t, h, body)
	if status != http.StatusOK {
		t.Fatalf("status = %d, body %s", status, resp)
	}
	if strings.Contains(string(*last), `"stop"`) || strings.Contains(string(*last), piiTestEmail) {
		t.Errorf("fallback body = %s", *last)
	}

	env := newPreviewEnv(t, h)
	status, _, preview := env.post(t, previewPath,
		`{"model":"c","stop":[9906],"messages":[{"role":"user","content":"`+piiTestEmail+`"}]}`)
	if got := decodePreview(t, status, preview); !got.Applies || len(got.Replacements) != 1 {
		t.Errorf("preview = %s", preview)
	}
}

// The anonymizer's own refusal of token ids gets the same answer as the check
// before it.
func TestPII_AnonymizerTokenInputRefusal(t *testing.T) {
	t.Parallel()

	answer, ok := piiRefusal(anonymizeRefusal(fmt.Errorf("anonymize: %w", pii.ErrTokenInput)))
	if !ok || answer.status != http.StatusBadRequest || answer.code != "token_input_not_anonymizable" {
		t.Errorf("answer = %+v, %v", answer, ok)
	}
}
