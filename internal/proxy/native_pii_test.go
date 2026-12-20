package proxy

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// nativePIIBody is a Messages request that carries the test email in the system
// prompt, a user turn, a tool result and the tool definitions.
func nativePIIMessagesBody(stream bool) string {
	return fmt.Sprintf(`{"model":"native-model","max_tokens":50,"stream":%t,`+
		`"system":"You help %[2]s.",`+
		`"messages":[{"role":"user","content":"Write to %[2]s"},`+
		`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"lookup","input":{"who":"%[2]s"}}]},`+
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"found %[2]s"}]}],`+
		`"tools":[{"name":"lookup","description":"look up %[2]s","input_schema":{"type":"object","properties":{}}}]}`, stream, piiTestEmail)
}

// upstreamSpy records the body of the last request an upstream received and the
// number of requests.
type upstreamSpy struct {
	body  atomic.Value
	path  atomic.Value
	calls atomic.Int32
}

func (s *upstreamSpy) record(r *http.Request) string {
	b, _ := io.ReadAll(r.Body)
	s.calls.Add(1)
	s.body.Store(string(b))
	s.path.Store(r.URL.Path)
	return string(b)
}

func (s *upstreamSpy) lastBody() string {
	v, _ := s.body.Load().(string)
	return v
}

func (s *upstreamSpy) lastPath() string {
	v, _ := s.path.Load().(string)
	return v
}

// pseudonymIn returns the first email pseudonym found in s.
func pseudonymIn(t *testing.T, s string) string {
	t.Helper()
	p := piiPseudonymPattern.FindString(s)
	if p == "" {
		t.Fatalf("no pseudonym in %q", s)
	}
	return p
}

// sseWrite writes one SSE event and flushes it.
func sseWrite(w http.ResponseWriter, typ, data string) {
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, data)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func TestNativePII_MessagesNonStreaming(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := pseudonymIn(t, spy.record(r))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"msg_1","type":"message","role":"assistant","content":[`+
			`{"type":"thinking","thinking":"the mail is %[1]s","signature":"sig"},`+
			`{"type":"text","text":"I wrote to %[1]s"},`+
			`{"type":"tool_use","id":"toolu_2","name":"lookup","input":{"who":"%[1]s"}}],`+
			`"usage":{"input_tokens":10,"output_tokens":20}}`, p)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)

	status, _, body := rig.do(t, http.MethodPost, "/v1/messages", nativePIIMessagesBody(false), map[string]string{"x-api-key": rig.key})
	if status != http.StatusOK {
		t.Fatalf("status = %d; body %s", status, body)
	}
	if got := spy.lastBody(); strings.Contains(got, piiTestEmail) || strings.Count(got, "PII_EM_") != 5 {
		t.Errorf("upstream must see pseudonyms only (5 occurrences): %s", got)
	}
	var resp struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
			Input    struct {
				Who string `json:"who"`
			} `json:"input"`
		} `json:"content"`
	}
	if err := jsonx.Unmarshal([]byte(body), &resp); err != nil || len(resp.Content) != 3 {
		t.Fatalf("response not parseable: %v: %s", err, body)
	}
	if resp.Content[1].Text != "I wrote to "+piiTestEmail {
		t.Errorf("text not restored: %q", resp.Content[1].Text)
	}
	if resp.Content[2].Input.Who != piiTestEmail {
		t.Errorf("tool input not restored: %q", resp.Content[2].Input.Who)
	}
	if !strings.Contains(resp.Content[0].Thinking, "PII_EM_") || strings.Contains(resp.Content[0].Thinking, piiTestEmail) {
		t.Errorf("signed thinking must stay pseudonymized: %q", resp.Content[0].Thinking)
	}

	rows := rig.rows(t)
	if len(rows) != 1 || rows[0].prompt != 10 || rows[0].completion != 20 || rows[0].status != 200 {
		t.Errorf("usage rows = %+v", rows)
	}
}

func TestNativePII_MessagesStreamingSplitPseudonym(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := pseudonymIn(t, spy.record(r))
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		sseWrite(w, "message_start", `{"type":"message_start","message":{"id":"msg_1","role":"assistant","content":[],"usage":{"input_tokens":25,"output_tokens":1}}}`)
		sseWrite(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		for _, frag := range []string{"Sent to ", p[:7], p[7:19], p[19:], ". HTTP"} {
			b, _ := jsonx.Marshal(frag)
			sseWrite(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+string(b)+`}}`)
		}
		sseWrite(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
		sseWrite(w, "content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_2","name":"lookup","input":{}}}`)
		args := `{"who":"` + p + `"}`
		for _, frag := range []string{args[:9], args[9:20], args[20:]} {
			b, _ := jsonx.Marshal(frag)
			sseWrite(w, "content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":`+string(b)+`}}`)
		}
		sseWrite(w, "content_block_stop", `{"type":"content_block_stop","index":1}`)
		sseWrite(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":42}}`)
		sseWrite(w, "message_stop", `{"type":"message_stop"}`)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)

	status, hdr, body := rig.do(t, http.MethodPost, "/v1/messages", nativePIIMessagesBody(true), map[string]string{"x-api-key": rig.key})
	if status != http.StatusOK || !strings.HasPrefix(hdr.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status = %d, content-type %q; body %s", status, hdr.Get("Content-Type"), body)
	}
	if got := spy.lastBody(); strings.Contains(got, piiTestEmail) {
		t.Errorf("upstream received the original: %s", got)
	}
	if strings.Contains(body, "PII_") {
		t.Errorf("pseudonym leaked to the client: %s", body)
	}
	var text, args strings.Builder
	for _, block := range strings.Split(strings.TrimSpace(body), "\n\n") {
		var ev struct {
			Type  string `json:"type"`
			Delta struct {
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}
		_, data, ok := strings.Cut(block, "data: ")
		if !ok || jsonx.Unmarshal([]byte(data), &ev) != nil {
			t.Fatalf("unparseable event %q", block)
		}
		text.WriteString(ev.Delta.Text)
		args.WriteString(ev.Delta.PartialJSON)
	}
	if text.String() != "Sent to "+piiTestEmail+". HTTP" {
		t.Errorf("text = %q", text.String())
	}
	if args.String() != `{"who":"`+piiTestEmail+`"}` {
		t.Errorf("tool arguments = %q", args.String())
	}
	if !strings.HasSuffix(body, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n") {
		t.Errorf("stream does not end with message_stop: %q", body)
	}

	rows := rig.rows(t)
	if len(rows) != 1 || rows[0].status != 200 || rows[0].prompt != 25 || rows[0].completion != 42 || !rows[0].ttft.Valid {
		t.Errorf("usage rows = %+v", rows)
	}
}

func TestNativePII_MessagesStreamAbortsOnUnknownPseudonym(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spy.record(r)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		sseWrite(w, "message_start", `{"type":"message_start","message":{"id":"m","content":[],"usage":{"input_tokens":7,"output_tokens":1}}}`)
		sseWrite(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"see PII_EM_0123456789abcdef01234567"}}`)
		sseWrite(w, "message_stop", `{"type":"message_stop"}`)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)

	_, _, body := rig.do(t, http.MethodPost, "/v1/messages", nativePIIMessagesBody(true), map[string]string{"x-api-key": rig.key})
	if strings.Contains(body, "PII_EM_") {
		t.Errorf("unknown pseudonym reached the client: %s", body)
	}
	if !strings.HasSuffix(body, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"response withheld by PII policy\"}}\n\n") {
		t.Errorf("missing PII abort event: %q", body)
	}
	rows := rig.rows(t)
	if len(rows) != 1 || rows[0].status != http.StatusBadGateway {
		t.Errorf("usage rows = %+v, want one 502 row", rows)
	}
}

func TestNativePII_MessagesNonStreamingUnknownPseudonymWithheld(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spy.record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"content":[{"type":"text","text":"PII_EM_0123456789abcdef01234567"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)

	status, _, body := rig.do(t, http.MethodPost, "/v1/messages", nativePIIMessagesBody(false), map[string]string{"x-api-key": rig.key})
	if status != http.StatusBadGateway || strings.Contains(body, "PII_EM_") {
		t.Errorf("status = %d, body = %s", status, body)
	}
}

func TestNativePII_CountTokensIsPseudonymized(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spy.record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"input_tokens":123}`)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)

	status, _, body := rig.do(t, http.MethodPost, "/v1/messages/count_tokens",
		`{"model":"native-model","messages":[{"role":"user","content":"Write to `+piiTestEmail+`"}]}`,
		map[string]string{"x-api-key": rig.key})
	if status != http.StatusOK || body != `{"input_tokens":123}` {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if spy.lastPath() != "/v1/messages/count_tokens" || strings.Contains(spy.lastBody(), piiTestEmail) || !strings.Contains(spy.lastBody(), "PII_EM_") {
		t.Errorf("count_tokens upstream path %q body %s", spy.lastPath(), spy.lastBody())
	}
}

func TestNativePII_ResponsesNonStreaming(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "openai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := pseudonymIn(t, spy.record(r))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"resp_1","output":[`+
			`{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"mail %[1]s"}],"encrypted_content":"gAAA"},`+
			`{"type":"message","content":[{"type":"output_text","text":"Wrote to %[1]s"}]},`+
			`{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{\"who\":\"%[1]s\"}"}],`+
			`"usage":{"input_tokens":8,"output_tokens":9}}`, p)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)

	reqBody := `{"model":"native-model","instructions":"Help ` + piiTestEmail + `","input":[` +
		`{"role":"user","content":"Write to ` + piiTestEmail + `"},` +
		`{"type":"function_call","call_id":"c0","name":"lookup","arguments":"{\"who\":\"` + piiTestEmail + `\"}"},` +
		`{"type":"function_call_output","call_id":"c0","output":"found ` + piiTestEmail + `"}],` +
		`"tools":[{"type":"function","name":"lookup","description":"for ` + piiTestEmail + `","parameters":{"type":"object"}}]}`
	status, _, body := rig.do(t, http.MethodPost, "/v1/responses", reqBody, map[string]string{"Authorization": "Bearer " + rig.key})
	if status != http.StatusOK {
		t.Fatalf("status = %d; body %s", status, body)
	}
	if got := spy.lastBody(); strings.Contains(got, piiTestEmail) || strings.Count(got, "PII_EM_") != 5 {
		t.Errorf("upstream must see pseudonyms only (5 occurrences): %s", got)
	}
	if !strings.Contains(body, "Wrote to "+piiTestEmail) || !strings.Contains(body, `\"who\":\"`+piiTestEmail+`\"`) {
		t.Errorf("output not restored: %s", body)
	}
	if !strings.Contains(body, `"text":"mail PII_EM_`) || !strings.Contains(body, `"encrypted_content":"gAAA"`) {
		t.Errorf("reasoning item must stay untouched: %s", body)
	}
	rows := rig.rows(t)
	if len(rows) != 1 || rows[0].prompt != 8 || rows[0].completion != 9 || rows[0].status != 200 {
		t.Errorf("usage rows = %+v", rows)
	}
}

func TestNativePII_ResponsesStreamingSplitPseudonym(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "openai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := pseudonymIn(t, spy.record(r))
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		seq := 0
		next := func() int { seq++; return seq }
		sseWrite(w, "response.created", fmt.Sprintf(`{"type":"response.created","sequence_number":%d,"response":{"id":"resp_1","output":[]}}`, next()))
		full := "Sent to " + p + " ok P"
		frags := []string{full[:10], full[10:21], full[21:30], full[30:]}
		for _, frag := range frags {
			b, _ := jsonx.Marshal(frag)
			sseWrite(w, "response.output_text.delta", fmt.Sprintf(`{"type":"response.output_text.delta","sequence_number":%d,"item_id":"msg_1","output_index":0,"content_index":0,"delta":%s}`, next(), b))
		}
		b, _ := jsonx.Marshal(full)
		sseWrite(w, "response.output_text.done", fmt.Sprintf(`{"type":"response.output_text.done","sequence_number":%d,"item_id":"msg_1","output_index":0,"content_index":0,"text":%s}`, next(), b))
		args, _ := jsonx.Marshal(`{"who":"` + p + `"}`)
		for _, frag := range []string{`{"who":"`, p[:11], p[11:] + `"}`} {
			fb, _ := jsonx.Marshal(frag)
			sseWrite(w, "response.function_call_arguments.delta", fmt.Sprintf(`{"type":"response.function_call_arguments.delta","sequence_number":%d,"item_id":"fc_1","output_index":1,"delta":%s}`, next(), fb))
		}
		sseWrite(w, "response.function_call_arguments.done", fmt.Sprintf(`{"type":"response.function_call_arguments.done","sequence_number":%d,"item_id":"fc_1","output_index":1,"arguments":%s}`, next(), args))
		sseWrite(w, "response.completed", fmt.Sprintf(`{"type":"response.completed","sequence_number":%d,"response":{"id":"resp_1","output":[{"type":"message","content":[{"type":"output_text","text":%s}]}],"usage":{"input_tokens":50,"input_tokens_details":{"cached_tokens":30},"output_tokens":12,"total_tokens":62}}}`, next(), b))
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)

	status, _, body := rig.do(t, http.MethodPost, "/v1/responses",
		`{"model":"native-model","stream":true,"input":"Write to `+piiTestEmail+`"}`,
		map[string]string{"Authorization": "Bearer " + rig.key})
	if status != http.StatusOK {
		t.Fatalf("status = %d; body %s", status, body)
	}
	if got := spy.lastBody(); strings.Contains(got, piiTestEmail) {
		t.Errorf("upstream received the original: %s", got)
	}
	if strings.Contains(body, "PII_") {
		t.Errorf("pseudonym leaked to the client: %s", body)
	}
	var text, args strings.Builder
	for _, block := range strings.Split(strings.TrimSpace(body), "\n\n") {
		var ev struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
		}
		_, data, ok := strings.Cut(block, "data: ")
		if !ok || jsonx.Unmarshal([]byte(data), &ev) != nil {
			t.Fatalf("unparseable event %q", block)
		}
		switch ev.Type {
		case "response.output_text.delta":
			text.WriteString(ev.Delta)
		case "response.function_call_arguments.delta":
			args.WriteString(ev.Delta)
		}
	}
	if text.String() != "Sent to "+piiTestEmail+" ok P" {
		t.Errorf("text = %q", text.String())
	}
	if args.String() != `{"who":"`+piiTestEmail+`"}` {
		t.Errorf("arguments = %q", args.String())
	}
	if !strings.Contains(body, "event: response.completed\n") {
		t.Errorf("stream lacks the completed event: %s", body)
	}
	rows := rig.rows(t)
	if len(rows) != 1 || rows[0].status != 200 || rows[0].prompt != 50 || rows[0].cachedRead != 30 || rows[0].completion != 12 {
		t.Errorf("usage rows = %+v", rows)
	}
}

func TestNativePII_ResponsesStreamAbortsOnUnknownPseudonym(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "openai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spy.record(r)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		sseWrite(w, "response.output_text.delta", `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"PII_EM_0123456789abcdef01234567"}`)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)

	_, _, body := rig.do(t, http.MethodPost, "/v1/responses",
		`{"model":"native-model","stream":true,"input":"Write to `+piiTestEmail+`"}`,
		map[string]string{"Authorization": "Bearer " + rig.key})
	if strings.Contains(body, "PII_EM_") {
		t.Errorf("unknown pseudonym reached the client: %s", body)
	}
	if !strings.HasSuffix(body, "event: error\ndata: {\"type\":\"error\",\"code\":\"pii_restore_aborted\",\"message\":\"response withheld by PII policy\"}\n\n") {
		t.Errorf("missing PII abort event: %q", body)
	}
}

// TestNativePII_RoutingPrecedence checks that the per-model pii_filter setting
// decides whether a native request is pseudonymized: an explicit false sends the
// original (private upstream), an explicit true or the public default sends
// pseudonyms.
func TestNativePII_RoutingPrecedence(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	tests := []struct {
		name       string
		filter     *bool
		private    bool
		wantOrigin bool
	}{
		{"public default pseudonymizes", nil, false, false},
		{"private default sends original", nil, true, true},
		{"explicit false on public sends original", &no, false, true},
		{"explicit true on private pseudonymizes", &yes, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var spy upstreamSpy
			rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				spy.record(r)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
			}))
			rig.h.PIIEngine = newTestPIIEngine(t)
			m := rig.h.Registry.models["native-model"]
			m.PIIFilter = tt.filter
			m.destPrivate = tt.private

			status, _, body := rig.do(t, http.MethodPost, "/v1/messages", nativePIIMessagesBody(false), map[string]string{"x-api-key": rig.key})
			if status != http.StatusOK {
				t.Fatalf("status = %d; body %s", status, body)
			}
			got := spy.lastBody()
			if tt.wantOrigin != strings.Contains(got, piiTestEmail) {
				t.Errorf("original present = %t, want %t: %s", !tt.wantOrigin, tt.wantOrigin, got)
			}
			if tt.wantOrigin == strings.Contains(got, "PII_EM_") {
				t.Errorf("pseudonym present = %t, want %t: %s", tt.wantOrigin, !tt.wantOrigin, got)
			}
		})
	}
}

func TestNativePII_AttachmentsRejectedOnAnonymizingHop(t *testing.T) {
	t.Parallel()
	image := `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}`
	tests := []struct {
		name, path, body string
		header           map[string]string
	}{
		{"messages image", "/v1/messages", `{"model":"native-model","messages":[{"role":"user","content":[{"type":"text","text":"x"},` + image + `]}]}`, nil},
		{"messages document", "/v1/messages", `{"model":"native-model","messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]}]}`, nil},
		{"messages image in tool_result", "/v1/messages", `{"model":"native-model","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[` + image + `]}]}]}`, nil},
		{"count_tokens image", "/v1/messages/count_tokens", `{"model":"native-model","messages":[{"role":"user","content":[` + image + `]}]}`, nil},
		{"responses input_image", "/v1/responses", `{"model":"native-model","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="}]}]}`, nil},
		{"responses input_file", "/v1/responses", `{"model":"native-model","input":[{"role":"user","content":[{"type":"input_file","file_id":"file_1"}]}]}`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var spy upstreamSpy
			provider := "anthropic"
			hdr := map[string]string{"x-api-key": ""}
			if strings.HasPrefix(tt.path, "/v1/responses") {
				provider = "openai"
			}
			rig := newNativeRig(t, provider, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				spy.record(r)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"usage":{"input_tokens":1,"output_tokens":1}}`)
			}))
			rig.h.PIIEngine = newTestPIIEngine(t)
			hdr["x-api-key"] = rig.key

			status, _, body := rig.do(t, http.MethodPost, tt.path, tt.body, hdr)
			if status != http.StatusBadRequest || !strings.Contains(body, "attachments_not_anonymizable") && !strings.Contains(body, "attachments cannot be sent") {
				t.Fatalf("status = %d, body = %s", status, body)
			}
			if spy.calls.Load() != 0 {
				t.Errorf("upstream was contacted %d times", spy.calls.Load())
			}

			// A hop that does not anonymize still carries the attachment.
			no := false
			rig.h.Registry.models["native-model"].PIIFilter = &no
			status, _, body = rig.do(t, http.MethodPost, tt.path, tt.body, hdr)
			if status != http.StatusOK {
				t.Errorf("non-anonymizing hop: status = %d, body = %s", status, body)
			}
			if spy.calls.Load() != 1 {
				t.Errorf("upstream calls = %d, want 1", spy.calls.Load())
			}
		})
	}
}

func TestNativePII_UninspectableShapeIsRejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, path, provider, body string
	}{
		{"messages server tool block", "/v1/messages", "anthropic", `{"model":"native-model","messages":[{"role":"assistant","content":[{"type":"server_tool_use","id":"s","name":"web_search","input":{}}]}]}`},
		{"messages unknown block", "/v1/messages", "anthropic", `{"model":"native-model","messages":[{"role":"user","content":[{"type":"fancy","text":"` + piiTestEmail + `"}]}]}`},
		{"messages thinking holding original", "/v1/messages", "anthropic", `{"model":"native-model","messages":[{"role":"user","content":"` + piiTestEmail + `"},{"role":"assistant","content":[{"type":"thinking","thinking":"mail ` + piiTestEmail + `","signature":"s"}]}]}`},
		{"responses hosted tool", "/v1/responses", "openai", `{"model":"native-model","input":"x","tools":[{"type":"web_search"}]}`},
		{"responses item reference", "/v1/responses", "openai", `{"model":"native-model","input":[{"type":"item_reference","id":"msg_1"}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var spy upstreamSpy
			rig := newNativeRig(t, tt.provider, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				spy.record(r)
			}))
			rig.h.PIIEngine = newTestPIIEngine(t)
			status, _, body := rig.do(t, http.MethodPost, tt.path, tt.body, map[string]string{"x-api-key": rig.key, "Authorization": "Bearer " + rig.key})
			if status != http.StatusUnprocessableEntity {
				t.Errorf("status = %d, want 422; body %s", status, body)
			}
			if spy.calls.Load() != 0 {
				t.Errorf("upstream was contacted %d times", spy.calls.Load())
			}
			if strings.Contains(body, piiTestEmail) {
				t.Errorf("error echoes content: %s", body)
			}
		})
	}
}

// TestNativePII_NoPIIKeepsRawStream checks that a request without PII keeps the
// verbatim stream passthrough even with the engine active.
func TestNativePII_NoPIIKeepsRawStream(t *testing.T) {
	t.Parallel()
	events := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":5,"output_tokens":1}}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
	var captured atomic.Value
	rig := newNativeRig(t, "anthropic", sseHandler(events, &captured))
	rig.h.PIIEngine = newTestPIIEngine(t)

	_, _, body := rig.do(t, http.MethodPost, "/v1/messages",
		`{"model":"native-model","stream":true,"messages":[{"role":"user","content":"hello"}]}`,
		map[string]string{"x-api-key": rig.key})
	if body != events {
		t.Errorf("stream changed:\n got %q\nwant %q", body, events)
	}
}
