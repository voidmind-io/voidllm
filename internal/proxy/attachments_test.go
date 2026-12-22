package proxy

import (
	"encoding/json"
	"errors"
	"github.com/voidmind-io/voidllm/internal/pii"
	"strings"
	"testing"
)

const (
	testPNGData = "iVBORw0KGgo="
	testPDFData = "JVBERi0xLjQK"
	testPNGURL  = "data:image/png;base64," + testPNGData
	testPDFURL  = "data:application/pdf;base64," + testPDFData
)

// attReq wraps one OpenAI user content array into a chat request body.
func attReq(parts string) string {
	return `{"model":"m","messages":[{"role":"user","content":` + parts + `}]}`
}

const (
	imgPart  = `{"type":"image_url","image_url":{"url":"` + testPNGURL + `","detail":"high"}}`
	pdfPart  = `{"type":"file","file":{"filename":"My Report.PDF","file_data":"` + testPDFURL + `"}}`
	httpsImg = `{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}`
)

// clientMsg returns the client-safe message of err, failing when err is not a
// clientRequestError.
func clientMsg(t *testing.T, err error) string {
	t.Helper()
	var ce *clientRequestError
	if !errors.As(err, &ce) {
		t.Fatalf("error %v is not a clientRequestError", err)
	}
	return ce.Error()
}

func TestAttachmentValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		part    string
		wantMsg string
	}{
		{"valid image", imgPart, ""},
		{"valid https image", httpsImg, ""},
		{"valid pdf", pdfPart, ""},
		{"http image", `{"type":"image_url","image_url":{"url":"http://example.com/a.png"}}`, "attachment URLs must use https"},
		{"bad mime image", `{"type":"image_url","image_url":{"url":"data:image/svg+xml;base64,` + testPNGData + `"}}`, "unsupported attachment type; supported are PNG, JPEG, GIF and WebP images and PDF documents"},
		{"pdf in image_url", `{"type":"image_url","image_url":{"url":"` + testPDFURL + `"}}`, "unsupported attachment type; supported are PNG, JPEG, GIF and WebP images and PDF documents"},
		{"image in file", `{"type":"file","file":{"file_data":"` + testPNGURL + `"}}`, "unsupported attachment type; supported are PNG, JPEG, GIF and WebP images and PDF documents"},
		{"file_id", `{"type":"file","file":{"file_id":"file-abc123"}}`, "file_id attachments are not supported; send the file as a base64 data URL"},
		{"bad base64", `{"type":"image_url","image_url":{"url":"data:image/png;base64,@@@@"}}`, "attachment content part is malformed"},
		{"unpadded base64", `{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo"}}`, "attachment content part is malformed"},
		{"missing url", `{"type":"image_url","image_url":{}}`, "attachment content part is malformed"},
		{"missing image_url", `{"type":"image_url"}`, "attachment content part is malformed"},
		{"missing file_data", `{"type":"file","file":{"filename":"x.pdf"}}`, "attachment content part is malformed"},
		{"non-base64 data url", `{"type":"image_url","image_url":{"url":"data:image/png,abc"}}`, "attachment content part is malformed"},
		{"url with space", `{"type":"image_url","image_url":{"url":"https://example.com/a b.png"}}`, "attachment content part is malformed"},
		{"https without host", `{"type":"image_url","image_url":{"url":"https:///a.png"}}`, "attachment content part is malformed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := (&AnthropicAdapter{}).TransformRequest([]byte(attReq("["+tc.part+"]")), Model{})
			if tc.wantMsg == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("want error")
			}
			got := clientMsg(t, err)
			if got != tc.wantMsg {
				t.Errorf("message = %q, want %q", got, tc.wantMsg)
			}
			for _, leak := range []string{"example.com", "file-abc123", "svg", "My Report"} {
				if strings.Contains(got, leak) {
					t.Errorf("message echoes caller content %q: %s", leak, got)
				}
			}
		})
	}
}

func TestChatBodyHasAttachments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want bool
	}{
		{"plain text", `{"messages":[{"role":"user","content":"hello"}]}`, false},
		{"text parts", `{"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`, false},
		{"marker in text", `{"messages":[{"role":"user","content":[{"type":"text","text":"say \"image_url\" and \"file\""}]}]}`, false},
		{"marker as tool name", `{"messages":[{"role":"user","content":"x"}],"tools":[{"type":"function","function":{"name":"file"}}]}`, false},
		{"image_url", `{"messages":[{"role":"user","content":[` + imgPart + `]}]}`, true},
		{"file", `{"messages":[{"role":"user","content":[` + pdfPart + `]}]}`, true},
		{"input_image", `{"messages":[{"role":"user","content":[{"type":"input_image","image_url":"x"}]}]}`, true},
		{"escaped type value", `{"messages":[{"role":"user","content":[{"type":"\u0069mage_url","image_url":{"url":"x"}}]}]}`, true},
		{"escaped type value input_image", `{"messages":[{"role":"user","content":[{"type":"input\u005fimage","image_url":"x"}]}]}`, true},
		{"escaped type value file", `{"messages":[{"role":"user","content":[{"type":"\u0066ile","file":{}}]}]}`, true},
		{"escaped keys", `{"\u006dessages":[{"role":"user","\u0063ontent":[{"\u0074ype":"image_url"}]}]}`, true},
		{"audio part", `{"messages":[{"role":"user","content":[{"type":"input_audio"}]}]}`, true},
		{"unparseable", `{"messages":[`, true},
		{"image in later message", `{"messages":[{"role":"user","content":"a"},{"role":"tool","content":[` + imgPart + `]}]}`, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := hasAttachments([]byte(tc.body)); got != tc.want {
				t.Errorf("attachments = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSanitizeBedrockDocName(t *testing.T) {
	t.Parallel()

	tests := []struct{ in, want string }{
		{"My Report.PDF", "My Report"},
		{"report.v2.final.pdf", "report v2 final"},
		{"a   b\t\nc", "a b c"},
		{"../../etc/passwd", "etc passwd"},
		{"résumé.pdf", "r sum"},
		{"[draft] (v1)", "[draft] (v1)"},
		{".pdf", ""},
		{"", ""},
		{strings.Repeat("a", 300), strings.Repeat("a", 100)},
	}
	for _, tc := range tests {
		if got := sanitizeBedrockDocName(tc.in); got != tc.want {
			t.Errorf("sanitizeBedrockDocName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	var n bedrockDocNamer
	if got := n.name(""); got != "document-1" {
		t.Errorf("fallback name = %q, want document-1", got)
	}
	if a, b := n.name("same.pdf"), n.name("same.pdf"); a == b {
		t.Errorf("duplicate names not made unique: %q", a)
	}
}

// ── Anthropic ───────────────────────────────────────────────────────────────

type anthropicOutMsgs struct {
	Messages []struct {
		Role    string `json:"role"`
		Content []struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Title   string `json:"title"`
			Content []struct {
				Type   string `json:"type"`
				Source *struct {
					Type      string `json:"type"`
					MediaType string `json:"media_type"`
					Data      string `json:"data"`
					URL       string `json:"url"`
				} `json:"source"`
			} `json:"content"`
			Source *struct {
				Type      string `json:"type"`
				MediaType string `json:"media_type"`
				Data      string `json:"data"`
				URL       string `json:"url"`
			} `json:"source"`
		} `json:"content"`
	} `json:"messages"`
}

func anthropicOut(t *testing.T, body string) (anthropicOutMsgs, string) {
	t.Helper()
	out, err := (&AnthropicAdapter{}).TransformRequest([]byte(body), Model{})
	if err != nil {
		t.Fatalf("TransformRequest: %v", err)
	}
	var got anthropicOutMsgs
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return got, string(out)
}

func TestAnthropicAttachments(t *testing.T) {
	t.Parallel()

	t.Run("data url image, https image and pdf", func(t *testing.T) {
		t.Parallel()
		got, raw := anthropicOut(t, attReq(`[{"type":"text","text":"look"},`+imgPart+`,`+httpsImg+`,`+pdfPart+`]`))
		c := got.Messages[0].Content
		if len(c) != 4 {
			t.Fatalf("blocks = %d, want 4: %s", len(c), raw)
		}
		if c[1].Type != "image" || c[1].Source.Type != "base64" || c[1].Source.MediaType != "image/png" || c[1].Source.Data != testPNGData {
			t.Errorf("image block = %+v", c[1])
		}
		if c[2].Type != "image" || c[2].Source.Type != "url" || c[2].Source.URL != "https://example.com/a.png" {
			t.Errorf("url image block = %+v", c[2])
		}
		if c[3].Type != "document" || c[3].Source.Type != "base64" || c[3].Source.MediaType != "application/pdf" || c[3].Source.Data != testPDFData {
			t.Errorf("document block = %+v", c[3])
		}
		if strings.Contains(raw, "detail") || strings.Contains(raw, "My Report") {
			t.Errorf("detail or filename leaked upstream: %s", raw)
		}
	})

	t.Run("image in tool result becomes tool_result content", func(t *testing.T) {
		t.Parallel()
		body := `{"model":"m","messages":[{"role":"user","content":"q"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"fn","arguments":"{}"}}]},` +
			`{"role":"tool","tool_call_id":"c1","content":[{"type":"text","text":"shot"},` + imgPart + `]}]}`
		got, raw := anthropicOut(t, body)
		last := got.Messages[len(got.Messages)-1].Content[0]
		if last.Type != "tool_result" || len(last.Content) != 2 || last.Content[1].Type != "image" || last.Content[1].Source.Data != testPNGData {
			t.Errorf("tool_result = %+v\n%s", last, raw)
		}
	})

	t.Run("pdf in tool result becomes a document block", func(t *testing.T) {
		t.Parallel()
		body := `{"model":"m","messages":[{"role":"user","content":"q"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"fn","arguments":"{}"}}]},` +
			`{"role":"tool","tool_call_id":"c1","content":[` + pdfPart + `]}]}`
		got, raw := anthropicOut(t, body)
		last := got.Messages[len(got.Messages)-1].Content[0]
		if last.Type != "tool_result" || len(last.Content) != 1 || last.Content[0].Type != "document" || last.Content[0].Source.Data != testPDFData {
			t.Errorf("tool_result = %+v\n%s", last, raw)
		}
	})

	rejects := []struct{ name, body, msg string }{
		{"image in system", `{"model":"m","messages":[{"role":"system","content":[` + imgPart + `]},{"role":"user","content":"hi"}]}`, "only text content parts are supported for this model"},
		{"image in assistant", `{"model":"m","messages":[{"role":"user","content":"q"},{"role":"assistant","content":[` + imgPart + `]}]}`, "only text content parts are supported for this model"},
		{"file_id", attReq(`[{"type":"file","file":{"file_id":"f1"}}]`), "file_id attachments are not supported; send the file as a base64 data URL"},
	}
	for _, tc := range rejects {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := (&AnthropicAdapter{}).TransformRequest([]byte(tc.body), Model{})
			if err == nil {
				t.Fatal("want error")
			}
			if got := clientMsg(t, err); got != tc.msg {
				t.Errorf("message = %q, want %q", got, tc.msg)
			}
		})
	}
}

// ── Bedrock ─────────────────────────────────────────────────────────────────

func TestBedrockAttachments(t *testing.T) {
	t.Parallel()

	t.Run("image and pdf", func(t *testing.T) {
		t.Parallel()
		doc, _ := bedrockXform(t, attReq(`[{"type":"text","text":"look"},`+imgPart+`,`+pdfPart+`,`+pdfPart+`]`))
		assertJSONEq(t, "messages", doc["messages"], `[{"role":"user","content":[`+
			`{"text":"look"},`+
			`{"image":{"format":"png","source":{"bytes":"`+testPNGData+`"}}},`+
			`{"document":{"format":"pdf","name":"My Report","source":{"bytes":"`+testPDFData+`"}}},`+
			`{"document":{"format":"pdf","name":"My Report (2)","source":{"bytes":"`+testPDFData+`"}}}]}]`)
	})

	t.Run("unnamed pdf gets fallback name", func(t *testing.T) {
		t.Parallel()
		doc, _ := bedrockXform(t, attReq(`[{"type":"file","file":{"file_data":"`+testPDFURL+`"}}]`))
		assertJSONEq(t, "messages", doc["messages"], `[{"role":"user","content":[{"document":{"format":"pdf","name":"document-1","source":{"bytes":"`+testPDFData+`"}}},{"text":"Attached document."}]}]`)
	})

	t.Run("image in tool result", func(t *testing.T) {
		t.Parallel()
		body := `{"model":"m","messages":[{"role":"user","content":"q"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"fn","arguments":"{}"}}]},` +
			`{"role":"tool","tool_call_id":"c1","content":[` + imgPart + `]}]}`
		doc, _ := bedrockXform(t, body)
		if !strings.Contains(string(doc["messages"]), `"toolResult":{"toolUseId":"c1","content":[{"image":{"format":"png","source":{"bytes":"`+testPNGData+`"}}}]}`) {
			t.Errorf("tool result image missing: %s", doc["messages"])
		}
	})

	t.Run("pdf in tool result becomes a document item", func(t *testing.T) {
		t.Parallel()
		body := `{"model":"m","messages":[{"role":"user","content":"q"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"fn","arguments":"{}"}}]},` +
			`{"role":"tool","tool_call_id":"c1","content":[` + pdfPart + `]}]}`
		doc, _ := bedrockXform(t, body)
		if !strings.Contains(string(doc["messages"]), `"toolResult":{"toolUseId":"c1","content":[{"document":{"format":"pdf","name":"My Report","source":{"bytes":"`+testPDFData+`"}}}]}`) {
			t.Errorf("tool result document missing: %s", doc["messages"])
		}
	})

	rejects := []struct{ name, body, msg string }{
		{"https image", attReq(`[` + httpsImg + `]`), "this model does not accept attachment URLs; send the attachment as a base64 data URL"},
		{"bad mime", attReq(`[{"type":"image_url","image_url":{"url":"data:image/bmp;base64,` + testPNGData + `"}}]`), "unsupported attachment type; supported are PNG, JPEG, GIF and WebP images and PDF documents"},
		{"file_id", attReq(`[{"type":"file","file":{"file_id":"f1"}}]`), "file_id attachments are not supported; send the file as a base64 data URL"},
		{"image in system", `{"model":"m","messages":[{"role":"system","content":[` + imgPart + `]},{"role":"user","content":"hi"}]}`, "only text content parts are supported for this model"},
		{"image in assistant", `{"model":"m","messages":[{"role":"user","content":"q"},{"role":"assistant","content":[` + imgPart + `]}]}`, "only text content parts are supported for this model"},
	}
	for _, tc := range rejects {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := (&BedrockAdapter{}).TransformRequest([]byte(tc.body), Model{})
			if err == nil {
				t.Fatal("want error")
			}
			if got := clientMsg(t, err); got != tc.msg {
				t.Errorf("message = %q, want %q", got, tc.msg)
			}
		})
	}
}

// ── Gemini ──────────────────────────────────────────────────────────────────

func TestGeminiAttachments(t *testing.T) {
	t.Parallel()

	t.Run("image and pdf become inlineData", func(t *testing.T) {
		t.Parallel()
		out, err := (&GeminiAdapter{}).TransformRequest([]byte(attReq(`[{"type":"text","text":"look"},`+imgPart+`,`+pdfPart+`]`)), Model{})
		if err != nil {
			t.Fatalf("TransformRequest: %v", err)
		}
		var req struct {
			Contents []struct {
				Parts []struct {
					Text       string `json:"text"`
					InlineData *struct {
						MimeType string `json:"mimeType"`
						Data     string `json:"data"`
					} `json:"inlineData"`
				} `json:"parts"`
			} `json:"contents"`
		}
		if err := json.Unmarshal(out, &req); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		p := req.Contents[0].Parts
		if len(p) != 3 || p[0].Text != "look" {
			t.Fatalf("parts = %+v", p)
		}
		if p[1].InlineData == nil || p[1].InlineData.MimeType != "image/png" || p[1].InlineData.Data != testPNGData {
			t.Errorf("image part = %+v", p[1])
		}
		if p[2].InlineData == nil || p[2].InlineData.MimeType != "application/pdf" || p[2].InlineData.Data != testPDFData {
			t.Errorf("pdf part = %+v", p[2])
		}
		if strings.Contains(string(out), "My Report") {
			t.Errorf("filename leaked upstream: %s", out)
		}
	})

	rejects := []struct{ name, body, msg string }{
		{"https image", attReq(`[` + httpsImg + `]`), "this model does not accept attachment URLs; send the attachment as a base64 data URL"},
		{"bad mime", attReq(`[{"type":"image_url","image_url":{"url":"data:image/bmp;base64,` + testPNGData + `"}}]`), "unsupported attachment type; supported are PNG, JPEG, GIF and WebP images and PDF documents"},
		{"file_id", attReq(`[{"type":"file","file":{"file_id":"f1"}}]`), "file_id attachments are not supported; send the file as a base64 data URL"},
		{"image in system", `{"model":"m","messages":[{"role":"system","content":[` + imgPart + `]},{"role":"user","content":"hi"}]}`, "only text content parts are supported for this model"},
		{"image in assistant", `{"model":"m","messages":[{"role":"user","content":"q"},{"role":"assistant","content":[` + imgPart + `]}]}`, "only text content parts are supported for this model"},
		{"image in tool result", `{"model":"m","messages":[{"role":"user","content":"q"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"fn","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c1","content":[` + imgPart + `]}]}`, "attachments are not supported in tool results for this model"},
	}
	for _, tc := range rejects {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := (&GeminiAdapter{}).TransformRequest([]byte(tc.body), Model{})
			if err == nil {
				t.Fatal("want error")
			}
			if got := clientMsg(t, err); got != tc.msg {
				t.Errorf("message = %q, want %q", got, tc.msg)
			}
		})
	}
}

// hasAttachments reports whether body is refused as carrying attachments.
func hasAttachments(body []byte) bool {
	_, err := uncheckableContent(pii.ShapeOpenAI, body)
	return errors.Is(err, errAttachmentsNotAnonymizable)
}
