package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
)

// invalidText is the inside of a JSON string with an escape and a byte that is
// not valid UTF-8.
const invalidText = "\\\"b\xff"

const jsonInputMail = "test.user@piitest.example"

func postBody(t *testing.T, h *ProxyHandler, path, body string) (int, string) {
	t.Helper()
	app := fiber.New()
	app.All("/v1/*", h.Handle)
	req, err := http.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, testTimeout)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// TestStreamInvalidUTF8 sends a chunk with invalid UTF-8 through every stream
// translation, with and without pseudonym restore.
func TestStreamInvalidUTF8(t *testing.T) {
	openAI := `data: {"id":"1","choices":[{"index":0,"delta":{"content":"` + invalidText + `"}}]}` + "\n\n" +
		`data: {"id":"1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"x":["` + invalidText + `"]}}` + "\n\ndata: [DONE]\n\n"
	anthropic := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"usage\":{\"input_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + invalidText + "\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	gemini := `data: {"candidates":[{"content":{"parts":[{"text":"` + invalidText + `"},{"functionCall":{"name":"f","args":{"a":["` + invalidText + `"]}}}]},"finishReason":"STOP"}]}` + "\n\ndata: [DONE]\n\n"
	responses := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"item_id\":\"i\",\"delta\":\"" + invalidText + "\",\"logprobs\":[\"" + invalidText + "\"]}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"output\":[]}}\n\n"

	chat := `{"model":"ext-model","stream":true,"messages":[{"role":"user","content":"mail ` + jsonInputMail + `"}]}`
	messages := `{"model":"ext-model","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"mail ` + jsonInputMail + `"}]}`
	tests := []struct {
		name, provider, path, request, upstream, end string
	}{
		{"openai", "openai", "/v1/chat/completions", chat, openAI, "[DONE]"},
		{"vllm", "vllm", "/v1/chat/completions", chat, openAI, "[DONE]"},
		{"custom", "custom", "/v1/chat/completions", chat, openAI, "[DONE]"},
		{"azure", "azure", "/v1/chat/completions", chat, openAI, "[DONE]"},
		{"anthropic", "anthropic", "/v1/chat/completions", chat, anthropic, "[DONE]"},
		{"anthropic native", "anthropic", "/v1/messages", messages, anthropic, "message_stop"},
		{"gemini", "gemini", "/v1/chat/completions", chat, gemini, "[DONE]"},
		{"responses native", "openai", "/v1/responses", `{"model":"ext-model","stream":true,"input":"mail ` + jsonInputMail + `"}`, responses, "response.completed"},
	}
	for _, tc := range tests {
		for _, restore := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s restore=%v", tc.name, restore), func(t *testing.T) {
				srv, _, _ := captureUpstream(t, 200, tc.upstream, map[string]string{"Content-Type": "text/event-stream"})
				reg := piiRegistryExternal(t, srv.URL)
				reg.models["ext-model"].Provider = tc.provider
				h := piiHandlerNoEngine(t, reg)
				if restore {
					h = piiHandler(t, reg)
				}

				status, got := postBody(t, h, tc.path, tc.request)

				if status != http.StatusOK || !strings.Contains(got, tc.end) || strings.Contains(got, "aborted") {
					t.Errorf("status = %d, stream = %q", status, got)
				}
			})
		}
	}
}

func TestBedrockStreamInvalidUTF8(t *testing.T) {
	upstream := newBHUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		bhWriteFrames(w, bhFrameStart(),
			esEventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"`+invalidText+`"}}`),
			bhFrameStop("end_turn"), bhFrameMeta(1, 1, 0, 0))
	})
	env := newBHEnv(t, bhRegistry(t, upstream.URL))

	got := env.post(t, `{"model":"claude","stream":true,"messages":[{"role":"user","content":"hi"}]}`)

	if got.Status != http.StatusOK || !strings.Contains(got.Body, "[DONE]") || strings.Contains(got.Body, "aborted") {
		t.Errorf("status = %d, stream = %q", got.Status, got.Body)
	}
}

// TestRestoreInvalidUTF8 lets the upstream answer with the pseudonym it was
// sent next to invalid UTF-8.
func TestRestoreInvalidUTF8(t *testing.T) {
	for _, mode := range []string{"chat", "chat stream", "messages", "messages stream"} {
		for i, tail := range []string{invalidText, "\\nmore\xff", "plain\xff"} {
			t.Run(fmt.Sprintf("%s %d", mode, i), func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					b, _ := io.ReadAll(r.Body)
					text := piiPseudonymPattern.FindString(string(b)) + " " + tail
					switch mode {
					case "chat":
						w.Header().Set("Content-Type", "application/json")
						_, _ = fmt.Fprintf(w, `{"id":"1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"%s"},"finish_reason":"stop"}]}`, text)
					case "messages":
						w.Header().Set("Content-Type", "application/json")
						_, _ = fmt.Fprintf(w, `{"id":"1","type":"message","content":[{"type":"text","text":"%s"}]}`, text)
					case "chat stream":
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprintf(w, "data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"%s\"}}]}\n\ndata: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", text)
					case "messages stream":
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprintf(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"%s\"}}\n\nevent: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", text)
					}
				}))
				t.Cleanup(srv.Close)
				reg := piiRegistryExternal(t, srv.URL)
				path, request := "/v1/chat/completions", chatBody("ext-model", "mail "+jsonInputMail)
				if strings.HasPrefix(mode, "messages") {
					reg.models["ext-model"].Provider = "anthropic"
					path, request = "/v1/messages", `{"model":"ext-model","max_tokens":5,"messages":[{"role":"user","content":"mail `+jsonInputMail+`"}]}`
				}
				if strings.HasSuffix(mode, "stream") {
					request = strings.TrimSuffix(request, "}") + `,"stream":true}`
				}

				status, got := postBody(t, piiHandler(t, reg), path, request)

				if status != http.StatusOK || !strings.Contains(got, jsonInputMail) || strings.Contains(got, "PII_EM_") {
					t.Errorf("status = %d, response = %q", status, got)
				}
			})
		}
	}
}

func TestRequestInvalidUTF8(t *testing.T) {
	for _, content := range []string{invalidText, "a\\nb\xff", "a\\\\b\xff", "a\\/b\xff", "\\u0041\xff"} {
		t.Run(fmt.Sprintf("%q", content), func(t *testing.T) {
			body := `{"model":"alias","stream":true,"secret_param":1,"messages":[{"role":"user","content":"` + content + ` ` + jsonInputMail + `"}]}`

			rewritten := mutateRequestBody([]byte(body), "real-model", true, []string{"secret_param"})

			var got map[string]any
			if err := json.Unmarshal(rewritten, &got); err != nil {
				t.Fatalf("rewritten body is not JSON: %v: %q", err, rewritten)
			}
			if got["model"] != "real-model" || got["secret_param"] != nil {
				t.Errorf("rewrite not applied: %q", rewritten)
			}

			// The upstream handler runs on its own goroutine.
			sent := make(chan string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got, _ := io.ReadAll(r.Body)
				sent <- string(got)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"1","choices":[]}`)
			}))
			t.Cleanup(srv.Close)
			status, resp := postBody(t, piiHandler(t, piiRegistryExternal(t, srv.URL)), "/v1/chat/completions",
				strings.Replace(body, `"alias","stream":true,`, `"ext-model",`, 1))
			if status != http.StatusOK {
				t.Fatalf("status = %d, response = %q", status, resp)
			}
			upstream := <-sent

			// The content arrives as it was, apart from the address.
			want := messageContent(t, []byte(body))
			masked := piiPseudonymPattern.ReplaceAllString(messageContent(t, []byte(upstream)), jsonInputMail)
			if strings.Contains(upstream, jsonInputMail) || masked != want {
				t.Errorf("sent upstream = %q, content = %q, want %q", upstream, masked, want)
			}
		})
	}
}

// messageContent returns the content of the first message of a chat body.
func messageContent(t *testing.T, body []byte) string {
	t.Helper()
	var doc struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.Messages) == 0 {
		t.Fatalf("no message in %q: %v", body, err)
	}
	return doc.Messages[0].Content
}

// TestUnmaskedRequestInvalidUTF8 sends a body with nothing to mask. A filtered
// destination gets the text the filter read, a private one the bytes as sent.
// The Responses request carries "store", so that no default is added to it.
func TestUnmaskedRequestInvalidUTF8(t *testing.T) {
	tests := []struct{ name, provider, path, request string }{
		{"chat", "openai", "/v1/chat/completions", `{"model":"ext-model","messages":[{"role":"user","content":"hi` + "\xff" + `"}]}`},
		{"messages", "anthropic", "/v1/messages", `{"model":"ext-model","max_tokens":5,"messages":[{"role":"user","content":"hi` + "\xff" + `"}]}`},
		{"responses", "openai", "/v1/responses", `{"model":"ext-model","store":false,"input":"hi` + "\xff" + `"}`},
	}
	for _, tc := range tests {
		for _, filtered := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s filtered=%v", tc.name, filtered), func(t *testing.T) {
				sent := make(chan string, 1)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					got, _ := io.ReadAll(r.Body)
					sent <- string(got)
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"id":"1","choices":[],"content":[],"output":[]}`)
				}))
				t.Cleanup(srv.Close)
				reg := piiRegistryExternal(t, srv.URL)
				reg.models["ext-model"].Provider = tc.provider
				// The test server is a private destination; the setting decides.
				reg.models["ext-model"].PIIFilter = &filtered

				status, resp := postBody(t, piiHandler(t, reg), tc.path, tc.request)
				if status != http.StatusOK {
					t.Fatalf("status = %d, response = %q", status, resp)
				}
				upstream := <-sent

				if asSent := strings.Contains(upstream, "hi\xff"); asSent == filtered {
					t.Errorf("sent upstream = %q", upstream)
				}
				if filtered && !strings.Contains(upstream, "hi\ufffd") {
					t.Errorf("sent upstream = %q, want the corrected text", upstream)
				}
			})
		}
	}
}
