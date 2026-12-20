package proxy

import (
	"fmt"
	"io"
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

	withUser, err := pii.AddSystemHint(pii.HintChat, []byte(`{"model":"m","messages":[{"role":"system","content":[{"type":"text","text":"U","cache_control":{"type":"ephemeral"}}]},{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	anth, err = (&AnthropicAdapter{}).TransformRequest(withUser, Model{})
	if err != nil {
		t.Fatalf("anthropic array: %v", err)
	}
	var blocks []map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(fieldOf(t, string(anth), "system"), &blocks); err != nil || len(blocks) != 2 {
		t.Fatalf("anthropic array system: %s", fieldOf(t, string(anth), "system"))
	}
	if _, ok := blocks[0]["cache_control"]; !ok {
		t.Errorf("user cache_control lost")
	}
	if _, ok := blocks[1]["cache_control"]; ok {
		t.Errorf("hint block carries cache_control")
	}
}
