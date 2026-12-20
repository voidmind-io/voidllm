package proxy

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/pii"
)

const hintOtherEmail = "other.person@piitest.example"

func hintUpstreamJSON(spy *upstreamSpy, resp string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spy.record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, resp)
	})
}

// jsonString decodes a raw JSON string value.
func jsonString(t *testing.T, raw jsonx.RawMessage) string {
	t.Helper()
	var s string
	if err := jsonx.Unmarshal(raw, &s); err != nil {
		t.Fatalf("not a JSON string: %s", raw)
	}
	return s
}

func fieldOf(t *testing.T, body, key string) jsonx.RawMessage {
	t.Helper()
	var doc map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("upstream body is not JSON: %v", err)
	}
	return doc[key]
}

func TestPIIHint_Messages(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		var spy upstreamSpy
		rig := newNativeRig(t, "anthropic", hintUpstreamJSON(&spy, `{"content":[],"input_tokens":1,"usage":{"input_tokens":1,"output_tokens":1}}`))
		rig.h.PIIEngine = newTestPIIEngine(t)
		rig.h.PIISystemHint = true
		hdr := map[string]string{"x-api-key": rig.key}

		var systems []string
		for _, email := range []string{piiTestEmail, hintOtherEmail} {
			body := fmt.Sprintf(`{"model":"native-model","max_tokens":5,"system":"Fixed.","messages":[{"role":"user","content":"mail %s"}]}`, email)
			if status, _, resp := rig.do(t, http.MethodPost, path, body, hdr); status != http.StatusOK {
				t.Fatalf("%s: status %d: %s", path, status, resp)
			}
			got := spy.lastBody()
			if strings.Contains(got, email) {
				t.Errorf("%s: original forwarded", path)
			}
			systems = append(systems, jsonString(t, fieldOf(t, got, "system")))
		}
		if systems[0] != "Fixed.\n\n"+pii.SystemHint || systems[0] != systems[1] {
			t.Errorf("%s: system not stable or wrong: %q vs %q", path, systems[0], systems[1])
		}
	}
}

func TestPIIHint_MessagesArraySystemKeepsCacheControl(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", hintUpstreamJSON(&spy, `{"content":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	rig.h.PIIEngine = newTestPIIEngine(t)
	rig.h.PIISystemHint = true
	body := `{"model":"native-model","max_tokens":5,"system":[{"type":"text","text":"Fixed.","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"mail ` + piiTestEmail + `"}]}`
	if status, _, resp := rig.do(t, http.MethodPost, "/v1/messages", body, map[string]string{"x-api-key": rig.key}); status != http.StatusOK {
		t.Fatalf("status %d: %s", status, resp)
	}
	var blocks []map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(fieldOf(t, spy.lastBody(), "system"), &blocks); err != nil || len(blocks) != 2 {
		t.Fatalf("system: %s", fieldOf(t, spy.lastBody(), "system"))
	}
	if _, ok := blocks[0]["cache_control"]; !ok {
		t.Errorf("user cache_control lost")
	}
	if _, ok := blocks[1]["cache_control"]; ok || jsonString(t, blocks[1]["text"]) != pii.SystemHint {
		t.Errorf("hint block wrong: %v", blocks[1])
	}
}

func TestPIIHint_Responses(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "openai", hintUpstreamJSON(&spy, `{"output":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	rig.h.PIIEngine = newTestPIIEngine(t)
	rig.h.PIISystemHint = true
	hdr := map[string]string{"Authorization": "Bearer " + rig.key}
	var got []string
	for _, email := range []string{piiTestEmail, hintOtherEmail} {
		body := fmt.Sprintf(`{"model":"native-model","instructions":"Fixed.","input":"mail %s"}`, email)
		if status, _, resp := rig.do(t, http.MethodPost, "/v1/responses", body, hdr); status != http.StatusOK {
			t.Fatalf("status %d: %s", status, resp)
		}
		got = append(got, jsonString(t, fieldOf(t, spy.lastBody(), "instructions")))
	}
	if got[0] != "Fixed.\n\n"+pii.SystemHint || got[0] != got[1] {
		t.Errorf("instructions wrong or unstable: %q vs %q", got[0], got[1])
	}
	body := `{"model":"native-model","input":"no pii here"}`
	if status, _, resp := rig.do(t, http.MethodPost, "/v1/responses", body, hdr); status != http.StatusOK {
		t.Fatalf("status %d: %s", status, resp)
	}
	if jsonString(t, fieldOf(t, spy.lastBody(), "instructions")) != pii.SystemHint {
		t.Errorf("hint missing when nothing was replaced")
	}
}

func TestPIIHint_DisabledAndNonAnonymizingHop(t *testing.T) {
	t.Parallel()
	body := `{"model":"native-model","max_tokens":5,"messages":[{"role":"user","content":"mail ` + piiTestEmail + `"}]}`

	var off upstreamSpy
	rig := newNativeRig(t, "anthropic", hintUpstreamJSON(&off, `{"content":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	rig.h.PIIEngine = newTestPIIEngine(t)
	rig.h.PIISystemHint = false
	rig.do(t, http.MethodPost, "/v1/messages", body, map[string]string{"x-api-key": rig.key})
	if strings.Contains(off.lastBody(), "Privacy note") || strings.Contains(off.lastBody(), `"system"`) {
		t.Errorf("hint inserted although disabled: %s", off.lastBody())
	}
	if !strings.Contains(off.lastBody(), "PII_EM_") {
		t.Errorf("body not anonymized: %s", off.lastBody())
	}

	var skip upstreamSpy
	rig = newNativeRig(t, "anthropic", hintUpstreamJSON(&skip, `{"content":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	rig.h.PIIEngine = newTestPIIEngine(t)
	rig.h.PIISystemHint = true
	no := false
	rig.h.Registry.models["native-model"].PIIFilter = &no
	rig.do(t, http.MethodPost, "/v1/messages", body, map[string]string{"x-api-key": rig.key})
	if strings.Contains(skip.lastBody(), "Privacy note") || !strings.Contains(skip.lastBody(), piiTestEmail) {
		t.Errorf("non-anonymizing hop must be forwarded untouched: %s", skip.lastBody())
	}
}

func TestPIIHint_UnexpectedShapeForwardsWithoutHint(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", hintUpstreamJSON(&spy, `{"content":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	rig.h.PIIEngine = newTestPIIEngine(t)
	rig.h.PIISystemHint = true
	out := rig.h.withSystemHint(t.Context(), formatMessages, []byte(`{"system":{"x":1}}`))
	if string(out) != `{"system":{"x":1}}` {
		t.Errorf("body changed on unexpected shape: %s", out)
	}
	if got := rig.h.withSystemHint(t.Context(), formatOther, []byte(`{"input":"x"}`)); string(got) != `{"input":"x"}` {
		t.Errorf("non system-prompt endpoint modified: %s", got)
	}
}

func TestPIIHint_Chat(t *testing.T) {
	t.Parallel()
	var captured []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		captured = append(captured, string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"c","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	t.Cleanup(upstream.Close)

	for _, withHint := range []bool{true, false} {
		captured = nil
		h := piiHandler(t, piiRegistryExternal(t, upstream.URL))
		h.PIISystemHint = withHint
		app := testApp(t, h)
		for _, email := range []string{piiTestEmail, hintOtherEmail} {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
				strings.NewReader(chatBody("ext-model", "contact "+email)))
			req.Header.Set("Content-Type", "application/json")
			resp, err := app.Test(req, testTimeout)
			if err != nil {
				t.Fatalf("app.Test: %v", err)
			}
			_ = resp.Body.Close()
		}
		if len(captured) != 2 {
			t.Fatalf("captured %d requests", len(captured))
		}
		var first []string
		for _, b := range captured {
			var msgs []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			}
			if err := jsonx.Unmarshal(fieldOf(t, b, "messages"), &msgs); err != nil {
				t.Fatal(err)
			}
			if !withHint {
				if len(msgs) != 1 {
					t.Errorf("hint inserted although disabled: %s", b)
				}
				continue
			}
			if len(msgs) != 2 || msgs[0].Role != "system" || msgs[0].Content != pii.SystemHint {
				t.Fatalf("messages = %+v", msgs)
			}
			first = append(first, msgs[0].Content)
		}
		if withHint && first[0] != first[1] {
			t.Errorf("hint bytes differ between requests")
		}
	}
}

func TestPIIHint_AdaptersCarryHintAsSystemPrompt(t *testing.T) {
	t.Parallel()
	body, err := pii.AddSystemHint(pii.HintChat, []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}

	anth, err := (&AnthropicAdapter{}).TransformRequest(body, Model{})
	if err != nil {
		t.Fatalf("anthropic: %v", err)
	}
	if got := jsonString(t, fieldOf(t, string(anth), "system")); got != pii.SystemHint {
		t.Errorf("anthropic system = %q", got)
	}

	gem, err := (&GeminiAdapter{}).TransformRequest(body, Model{})
	if err != nil {
		t.Fatalf("gemini: %v", err)
	}
	var si struct {
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	}
	if err := jsonx.Unmarshal(fieldOf(t, string(gem), "systemInstruction"), &si); err != nil || len(si.Parts) != 1 || si.Parts[0].Text != pii.SystemHint {
		t.Errorf("gemini systemInstruction = %s", fieldOf(t, string(gem), "systemInstruction"))
	}

	bed, err := (&BedrockAdapter{}).TransformRequest(body, Model{})
	if err != nil {
		t.Fatalf("bedrock: %v", err)
	}
	var sys []struct {
		Text string `json:"text"`
	}
	if err := jsonx.Unmarshal(fieldOf(t, string(bed), "system"), &sys); err != nil || len(sys) != 1 || sys[0].Text != pii.SystemHint {
		t.Errorf("bedrock system = %s", fieldOf(t, string(bed), "system"))
	}

	withUser, err := pii.AddSystemHint(pii.HintChat, []byte(`{"model":"m","messages":[{"role":"system","content":"S"},{"role":"developer","content":[{"type":"text","text":"D","cache_control":{"type":"ephemeral"}}]},{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	anth, err = (&AnthropicAdapter{}).TransformRequest(withUser, Model{})
	if err != nil {
		t.Fatalf("anthropic system+developer: %v", err)
	}
	var blocks []map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(fieldOf(t, string(anth), "system"), &blocks); err != nil || len(blocks) != 3 {
		t.Fatalf("anthropic system: %s", fieldOf(t, string(anth), "system"))
	}
	if jsonString(t, blocks[1]["text"]) != "D" {
		t.Errorf("cache-marked block must precede the hint: %s", fieldOf(t, string(anth), "system"))
	}
	if _, ok := blocks[1]["cache_control"]; !ok {
		t.Errorf("user cache_control lost")
	}
	if _, ok := blocks[2]["cache_control"]; ok || jsonString(t, blocks[2]["text"]) != pii.SystemHint {
		t.Errorf("hint must be the last block without cache_control: %s", fieldOf(t, string(anth), "system"))
	}

	sysThenSys, err := pii.AddSystemHint(pii.HintChat, []byte(`{"model":"m","messages":[{"role":"system","content":"S"},{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	gem, err = (&GeminiAdapter{}).TransformRequest(sysThenSys, Model{})
	if err != nil {
		t.Fatalf("gemini: %v", err)
	}
	if err := jsonx.Unmarshal(fieldOf(t, string(gem), "systemInstruction"), &si); err != nil || len(si.Parts) != 2 || si.Parts[1].Text != pii.SystemHint {
		t.Errorf("gemini: hint must be last: %s", fieldOf(t, string(gem), "systemInstruction"))
	}
	bed, err = (&BedrockAdapter{}).TransformRequest(sysThenSys, Model{})
	if err != nil {
		t.Fatalf("bedrock: %v", err)
	}
	sys = nil
	if err := jsonx.Unmarshal(fieldOf(t, string(bed), "system"), &sys); err != nil || len(sys) != 2 || sys[1].Text != pii.SystemHint {
		t.Errorf("bedrock: hint must be last: %s", fieldOf(t, string(bed), "system"))
	}
}

func TestPIIHint_FallbackOnlyAnonymizingHopGetsHint(t *testing.T) {
	t.Parallel()
	var primary, fallback upstreamSpy
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primary.record(r)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)
	rig.h.PIISystemHint = true
	no := false
	rig.h.Registry.models["native-model"].PIIFilter = &no
	srv := httptest.NewServer(hintUpstreamJSON(&fallback, `{"content":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	t.Cleanup(srv.Close)
	rig.h.Registry.models["native-model"].FallbackModelName = "fb-model"
	rig.h.Registry.models["fb-model"] = &Model{Name: "fb-model", Provider: "anthropic", BaseURL: srv.URL, APIKey: "k"}
	rig.h.Registry.rebuildSorted()
	rig.h.FallbackMaxDepth = 1

	body := `{"model":"native-model","max_tokens":5,"messages":[{"role":"user","content":"mail ` + piiTestEmail + `"}]}`
	if status, _, resp := rig.do(t, http.MethodPost, "/v1/messages", body, map[string]string{"x-api-key": rig.key}); status != http.StatusOK {
		t.Fatalf("status %d: %s", status, resp)
	}
	if got := primary.lastBody(); !strings.Contains(got, piiTestEmail) || strings.Contains(got, "Privacy note") {
		t.Errorf("non-anonymizing hop 1 must be untouched: %s", got)
	}
	got := fallback.lastBody()
	if strings.Contains(got, piiTestEmail) || jsonString(t, fieldOf(t, got, "system")) != pii.SystemHint {
		t.Errorf("anonymizing hop 2 must carry the hint and no original: %s", got)
	}
}

func TestPIIHint_LegacyCompletionsGetsNoHintAndIsNotRejected(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	upstream := httptest.NewServer(hintUpstreamJSON(&spy, `{"id":"c","object":"text_completion","choices":[{"text":"ok"}]}`))
	t.Cleanup(upstream.Close)
	h := piiHandler(t, piiRegistryExternal(t, upstream.URL))
	h.PIISystemHint = true
	app := testApp(t, h)
	req := httptest.NewRequest(http.MethodPost, "/v1/completions",
		strings.NewReader(fmt.Sprintf(`{"model":"ext-model","prompt":"mail %s"}`, piiTestEmail)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	got := spy.lastBody()
	if strings.Contains(got, piiTestEmail) || !strings.Contains(got, "PII_EM_") {
		t.Errorf("prompt not anonymized: %s", got)
	}
	if strings.Contains(got, "Privacy note") || strings.Contains(got, `"messages"`) {
		t.Errorf("legacy completions must not get a hint: %s", got)
	}
}

func TestPIIHint_ResponsesNullInstructions(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "openai", hintUpstreamJSON(&spy, `{"output":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	rig.h.PIIEngine = newTestPIIEngine(t)
	rig.h.PIISystemHint = true
	body := `{"model":"native-model","instructions":null,"input":"mail ` + piiTestEmail + `"}`
	if status, _, resp := rig.do(t, http.MethodPost, "/v1/responses", body, map[string]string{"Authorization": "Bearer " + rig.key}); status != http.StatusOK {
		t.Fatalf("status %d: %s", status, resp)
	}
	if jsonString(t, fieldOf(t, spy.lastBody(), "instructions")) != pii.SystemHint {
		t.Errorf("null instructions must become the hint: %s", spy.lastBody())
	}
}

// streamChatWithEcho sends a streaming chat request to a model whose upstream
// answers with the given SSE data payloads and returns the client body.
func streamChatWithEcho(t *testing.T, payloads ...string) string {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		for _, p := range payloads {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", p)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	t.Cleanup(upstream.Close)
	h := NewProxyHandler(piiRegistryExternal(t, upstream.URL), slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.PIIEngine = newTestPIIEngine(t)
	h.PIISystemHint = true
	baseURL := startTestServer(t, h)
	body := fmt.Sprintf(`{"model":"ext-model","messages":[{"role":"user","content":"mail %s"}],"stream":true}`, piiTestEmail)
	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: testTimeout.Timeout}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// TestPIIHint_EchoedPlaceholderShapeInStream documents the existing restorer
// behaviour for a model that quotes the placeholder shape of the hint: in plain
// content it passes through, inside tool-call arguments the stream is aborted
// fail-closed.
func TestPIIHint_EchoedPlaceholderShapeInStream(t *testing.T) {
	t.Parallel()
	const frag = "PII_<type>_<id>"

	content := streamChatWithEcho(t,
		fmt.Sprintf(`{"id":"s","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":%q},"finish_reason":null}]}`, "form "+frag),
		`{"id":"s","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`[DONE]`)
	// The client body is JSON, which escapes the angle brackets.
	if !strings.Contains(content, `PII_\u003ctype\u003e_\u003cid\u003e`) || strings.Contains(content, "withheld") {
		t.Errorf("fragment in plain content must pass through: %s", content)
	}

	args := fmt.Sprintf(`{"x":%q}`, frag)
	tool := streamChatWithEcho(t,
		fmt.Sprintf(`{"id":"s","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"f","arguments":%q}}]},"finish_reason":null}]}`, args),
		`{"id":"s","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`[DONE]`)
	if !strings.Contains(tool, "pii_restore_aborted") || strings.Contains(tool, "tool_calls") {
		t.Errorf("fragment in tool-call arguments must abort the stream fail-closed: %s", tool)
	}
}
