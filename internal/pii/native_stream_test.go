package pii

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// sseEvent is one upstream SSE event of a native stream.
type sseEvent struct{ typ, data string }

// feedNative pushes events through r as SSE lines, one event per blank line, and
// returns the concatenated client output, whether the stream ended, and the
// first error.
func feedNative(r *NativeStreamRestorer, events []sseEvent) (out string, terminal bool, err error) {
	var b strings.Builder
	for _, ev := range events {
		for _, line := range []string{"event: " + ev.typ, "data: " + ev.data, ""} {
			lines, term, perr := r.Push([]byte(line))
			if perr != nil {
				return b.String(), false, perr
			}
			for _, l := range lines {
				b.Write(l)
				b.WriteByte('\n')
			}
			terminal = terminal || term
		}
	}
	return b.String(), terminal, nil
}

// clientEvents parses the output of feedNative into (event name, payload) pairs.
func clientEvents(t *testing.T, out string) []sseEvent {
	t.Helper()
	var evs []sseEvent
	for _, block := range strings.Split(strings.TrimSpace(out), "\n\n") {
		if block == "" {
			continue
		}
		var ev sseEvent
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.typ = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			default:
				t.Fatalf("unexpected line %q in output %q", line, out)
			}
		}
		evs = append(evs, ev)
	}
	return evs
}

// deltaText concatenates the string at path field of the nested object key
// (object may be "" for a top-level field) over all events of type typ.
func deltaText(t *testing.T, evs []sseEvent, typ, object, field string) string {
	t.Helper()
	var b strings.Builder
	for _, ev := range evs {
		if ev.typ != typ {
			continue
		}
		var m map[string]jsonx.RawMessage
		if err := jsonx.Unmarshal([]byte(ev.data), &m); err != nil {
			t.Fatalf("event %q is not JSON: %v", ev.data, err)
		}
		if object != "" {
			var inner map[string]jsonx.RawMessage
			if err := jsonx.Unmarshal(m[object], &inner); err != nil {
				t.Fatalf("event %q has no %s object", ev.data, object)
			}
			m = inner
		}
		var s string
		if err := jsonx.Unmarshal(m[field], &s); err != nil {
			t.Fatalf("event %q has no string %s", ev.data, field)
		}
		b.WriteString(s)
	}
	return b.String()
}

// splitVariants returns s cut into two pieces at every position, plus the
// per-byte variant.
func splitVariants(s string) [][]string {
	var out [][]string
	for i := 0; i <= len(s); i++ {
		out = append(out, []string{s[:i], s[i:]})
	}
	var bytewise []string
	for i := 0; i < len(s); i++ {
		bytewise = append(bytewise, s[i:i+1])
	}
	return append(out, bytewise)
}

func nativeJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := jsonx.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// ── Anthropic Messages ────────────────────────────────────────────────────────

func messagesTextStream(t *testing.T, frags []string) []sseEvent {
	t.Helper()
	evs := []sseEvent{
		{"message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":5,"output_tokens":1}}}`},
		{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
		{"ping", `{"type":"ping"}`},
	}
	for _, fr := range frags {
		evs = append(evs, sseEvent{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + nativeJSONString(t, fr) + `}}`})
	}
	return append(evs,
		sseEvent{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		sseEvent{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":9}}`},
		sseEvent{"message_stop", `{"type":"message_stop"}`},
	)
}

func TestNativeStream_Messages_TextSplitEverywhere(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	full := "Mail " + ps[0] + " now."
	want := "Mail " + nativeTestEmail + " now."
	for _, frags := range splitVariants(full) {
		r := NewNativeStreamRestorer(f, NativeMessages)
		out, terminal, err := feedNative(r, messagesTextStream(t, frags))
		if err != nil || !terminal {
			t.Fatalf("frags %q: terminal=%v err=%v", frags, terminal, err)
		}
		evs := clientEvents(t, out)
		got := deltaText(t, evs, "content_block_delta", "delta", "text")
		if got != want {
			t.Fatalf("frags %q: text = %q, want %q", frags, got, want)
		}
		if strings.Contains(out, "PII_") {
			t.Fatalf("frags %q: pseudonym or fragment leaked: %s", frags, out)
		}
		if evs[0].typ != "message_start" || evs[len(evs)-1].typ != "message_stop" {
			t.Fatalf("frags %q: event framing broken: %v", frags, evs)
		}
	}
}

func TestNativeStream_Messages_NeverEmitsPartialPseudonym(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	r := NewNativeStreamRestorer(f, NativeMessages)
	frags := []string{"a ", ps[0][:5], ps[0][5:20], ps[0][20:], " z"}
	var events []sseEvent
	events = append(events, messagesTextStream(t, frags)...)
	var seen []string
	for _, ev := range events {
		out, _, err := feedNative(r, []sseEvent{ev})
		if err != nil {
			t.Fatalf("push: %v", err)
		}
		seen = append(seen, out)
		if strings.Contains(out, "PII") {
			t.Fatalf("partial pseudonym emitted after %q: %q", ev.typ, out)
		}
	}
	if joined := strings.Join(seen, ""); !strings.Contains(joined, nativeTestEmail) {
		t.Fatalf("original not emitted: %s", joined)
	}
}

func TestNativeStream_Messages_TrailingMarkerPrefixIsFlushed(t *testing.T) {
	t.Parallel()
	f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	for _, tail := range []string{"P", "PI", "PII"} {
		r := NewNativeStreamRestorer(f, NativeMessages)
		out, terminal, err := feedNative(r, messagesTextStream(t, []string{"see HTT", tail}))
		if err != nil || !terminal {
			t.Fatalf("tail %q: terminal=%v err=%v", tail, terminal, err)
		}
		if got := deltaText(t, clientEvents(t, out), "content_block_delta", "delta", "text"); got != "see HTT"+tail {
			t.Errorf("tail %q: text = %q", tail, got)
		}
	}
}

func TestNativeStream_Messages_ToolInputJSON(t *testing.T) {
	t.Parallel()
	const quoted = `Max "Mad" Mustermann`
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail, "NAME", quoted)
	args := `{"to":"` + ps[0] + `","who":"` + ps[1] + `","n":2}`
	for _, frags := range splitVariants(args) {
		evs := []sseEvent{
			{"message_start", `{"type":"message_start","message":{"id":"m","role":"assistant","content":[]}}`},
			{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"send","input":{}}}`},
		}
		for _, fr := range frags {
			evs = append(evs, sseEvent{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":` + nativeJSONString(t, fr) + `}}`})
		}
		evs = append(evs,
			sseEvent{"content_block_stop", `{"type":"content_block_stop","index":1}`},
			sseEvent{"message_stop", `{"type":"message_stop"}`})
		r := NewNativeStreamRestorer(f, NativeMessages)
		out, _, err := feedNative(r, evs)
		if err != nil {
			t.Fatalf("frags %q: %v", frags, err)
		}
		got := deltaText(t, clientEvents(t, out), "content_block_delta", "delta", "partial_json")
		if !jsonx.Valid([]byte(got)) {
			t.Fatalf("frags %q: restored arguments are not valid JSON: %s", frags, got)
		}
		var parsed struct {
			To  string `json:"to"`
			Who string `json:"who"`
		}
		if err := jsonx.Unmarshal([]byte(got), &parsed); err != nil || parsed.To != nativeTestEmail || parsed.Who != quoted {
			t.Fatalf("frags %q: parsed = %+v err=%v (%s)", frags, parsed, err, got)
		}
	}
}

func TestNativeStream_Messages_ThinkingIsNotRestored(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	think := `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"user is ` + ps[0] + `"}}`
	sig := `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"EqQB"}}`
	evs := []sseEvent{
		{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`},
		{"content_block_delta", think},
		{"content_block_delta", sig},
		{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		{"message_stop", `{"type":"message_stop"}`},
	}
	r := NewNativeStreamRestorer(f, NativeMessages)
	out, _, err := feedNative(r, evs)
	if err != nil {
		t.Fatalf("feed: %v", err)
	}
	if !strings.Contains(out, think) || !strings.Contains(out, sig) {
		t.Errorf("thinking events must pass verbatim: %s", out)
	}
	if strings.Contains(out, nativeTestEmail) {
		t.Errorf("thinking was restored: %s", out)
	}
}

func TestNativeStream_Messages_CitationsAndStopSequence(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	evs := []sseEvent{
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"citations_delta","citation":{"type":"search_result_location","cited_text":"` + ps[0] + `"}}}`},
		{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"stop_sequence","stop_sequence":"` + ps[0] + `"},"usage":{"output_tokens":1}}`},
		{"message_stop", `{"type":"message_stop"}`},
	}
	out, _, err := feedNative(NewNativeStreamRestorer(f, NativeMessages), evs)
	if err != nil {
		t.Fatalf("feed: %v", err)
	}
	if strings.Contains(out, "PII_") || strings.Count(out, nativeTestEmail) != 2 {
		t.Errorf("citation and stop_sequence must be restored: %s", out)
	}
}

func TestNativeStream_Messages_ErrorEventIsTerminalAndRestored(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	out, terminal, err := feedNative(NewNativeStreamRestorer(f, NativeMessages), []sseEvent{
		{"error", `{"type":"error","error":{"type":"overloaded_error","message":"bad ` + ps[0] + `"}}`},
	})
	if err != nil || !terminal || !strings.Contains(out, "bad "+nativeTestEmail) {
		t.Fatalf("out=%q terminal=%v err=%v", out, terminal, err)
	}
}

// TestNativeStream_UnknownPseudonymPassedOn verifies that a pseudonym shape that
// was not issued reaches the client unchanged.
func TestNativeStream_UnknownPseudonymPassedOn(t *testing.T) {
	t.Parallel()
	const unknown = "PII_EM_0123456789abcdef01234567"
	tests := []struct {
		name   string
		format NativeFormat
		event  sseEvent
	}{
		{"messages text", NativeMessages, sseEvent{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"see ` + unknown + `"}}`}},
		{"message_start", NativeMessages, sseEvent{"message_start", `{"type":"message_start","message":{"id":"` + unknown + `"}}`}},
		{"responses text", NativeResponses, sseEvent{"response.output_text.delta", `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"` + unknown + `"}`}},
		{"response.created", NativeResponses, sseEvent{"response.created", `{"type":"response.created","response":{"instructions":"` + unknown + `"}}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
			out, _, err := feedNative(NewNativeStreamRestorer(f, tt.format), []sseEvent{tt.event})
			if err != nil || !strings.Contains(out, unknown) {
				t.Fatalf("out=%q err=%v", out, err)
			}
		})
	}
}

func TestNativeStream_Messages_FailClosed(t *testing.T) {
	t.Parallel()
	_, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	text := func(s string) sseEvent {
		return sseEvent{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + nativeJSONString(t, s) + `}}`}
	}
	tests := []struct {
		name   string
		events []sseEvent
	}{
		{"truncated pseudonym at block stop", []sseEvent{text("x " + ps[0][:12]), {"content_block_stop", `{"type":"content_block_stop","index":0}`}}},
		{"truncated pseudonym at message stop", []sseEvent{text("x " + ps[0][:12]), {"message_stop", `{"type":"message_stop"}`}}},
		{"unknown event type", []sseEvent{{"mystery", `{"type":"mystery"}`}}},
		{"unknown delta type", []sseEvent{{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"audio_delta","data":"x"}}`}}},
		{"delta without index", []sseEvent{{"content_block_delta", `{"type":"content_block_delta","delta":{"type":"text_delta","text":"x"}}`}}},
		{"text not a string", []sseEvent{{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":5}}`}}},
		{"event without type", []sseEvent{{"x", `{"index":0}`}}},
		{"payload not JSON", []sseEvent{{"x", `not json`}}},
		{"duplicate keys", []sseEvent{{"content_block_delta", `{"type":"content_block_delta","index":0,"index":1,"delta":{"type":"text_delta","text":"x"}}`}}},
		{"block start with text ending in pseudonym prefix", []sseEvent{{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"PII_EM"}}`}}},
		{"event type with bad charset", []sseEvent{{"x", `{"type":"a b"}`}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
			r := NewNativeStreamRestorer(f, NativeMessages)
			out, _, err := feedNative(r, tt.events)
			if err == nil {
				t.Fatalf("want error, got output %q", out)
			}
			if _, _, again := r.Push([]byte("data: {}")); !errors.Is(again, errStreamAborted) {
				t.Errorf("push after abort = %v, want errStreamAborted", again)
			}
			for _, bad := range []string{"PII_EM_0123456789abcdef01234567", ps[0]} {
				if strings.Contains(out, bad) {
					t.Errorf("pseudonym reached the client: %q", out)
				}
			}
		})
	}
}

func TestNativeStream_Messages_FramingRules(t *testing.T) {
	t.Parallel()

	t.Run("two data lines in one event", func(t *testing.T) {
		t.Parallel()
		f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
		r := NewNativeStreamRestorer(f, NativeMessages)
		_, _, _ = r.Push([]byte(`data: {"type":"ping"}`))
		if _, _, err := r.Push([]byte(`data: {"type":"ping"}`)); err == nil {
			t.Fatal("want error")
		}
	})
	t.Run("comments and ids dropped, event name re-derived", func(t *testing.T) {
		t.Parallel()
		f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
		r := NewNativeStreamRestorer(f, NativeMessages)
		var out []string
		for _, l := range []string{": keepalive PII_EM_x", "event: wrong", "id: 7", `data: {"type":"ping"}`, ""} {
			lines, _, err := r.Push([]byte(l))
			if err != nil {
				t.Fatalf("push %q: %v", l, err)
			}
			for _, o := range lines {
				out = append(out, string(o))
			}
		}
		if got := strings.Join(out, "|"); got != `event: ping|data: {"type":"ping"}|` {
			t.Errorf("output = %q", got)
		}
	})
	t.Run("DONE sentinel", func(t *testing.T) {
		t.Parallel()
		f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
		r := NewNativeStreamRestorer(f, NativeMessages)
		_, _, _ = r.Push([]byte("data: [DONE]"))
		lines, terminal, err := r.Push(nil)
		if err != nil || terminal || len(lines) != 2 || string(lines[0]) != "data: [DONE]" {
			t.Errorf("lines=%q terminal=%v err=%v", lines, terminal, err)
		}
	})
	t.Run("push after terminal", func(t *testing.T) {
		t.Parallel()
		f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
		r := NewNativeStreamRestorer(f, NativeMessages)
		_, terminal, err := feedNative(r, []sseEvent{{"message_stop", `{"type":"message_stop"}`}})
		if err != nil || !terminal {
			t.Fatalf("terminal=%v err=%v", terminal, err)
		}
		if _, _, err := r.Push([]byte("data: {}")); !errors.Is(err, errStreamTerminated) {
			t.Errorf("err = %v", err)
		}
	})
}

// ── OpenAI Responses ──────────────────────────────────────────────────────────

func responsesTextStream(t *testing.T, frags []string, doneText string) []sseEvent {
	t.Helper()
	evs := []sseEvent{
		{"response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","status":"in_progress","output":[]}}`},
		{"response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`},
		{"response.content_part.added", `{"type":"response.content_part.added","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}`},
	}
	for i, fr := range frags {
		evs = append(evs, sseEvent{"response.output_text.delta", fmt.Sprintf(`{"type":"response.output_text.delta","sequence_number":%d,"item_id":"msg_1","output_index":0,"content_index":0,"delta":%s,"logprobs":[{"token":"x"}],"obfuscation":"zz"}`, 3+i, nativeJSONString(t, fr))})
	}
	n := 3 + len(frags)
	return append(evs,
		sseEvent{"response.output_text.done", fmt.Sprintf(`{"type":"response.output_text.done","sequence_number":%d,"item_id":"msg_1","output_index":0,"content_index":0,"text":%s}`, n, nativeJSONString(t, doneText))},
		sseEvent{"response.content_part.done", fmt.Sprintf(`{"type":"response.content_part.done","sequence_number":%d,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":%s}}`, n+1, nativeJSONString(t, doneText))},
		sseEvent{"response.output_item.done", fmt.Sprintf(`{"type":"response.output_item.done","sequence_number":%d,"output_index":0,"item":{"id":"msg_1","type":"message","content":[{"type":"output_text","text":%s}]}}`, n+2, nativeJSONString(t, doneText))},
		sseEvent{"response.completed", fmt.Sprintf(`{"type":"response.completed","sequence_number":%d,"response":{"id":"resp_1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":%s}]}],"usage":{"input_tokens":3,"output_tokens":4}}}`, n+3, nativeJSONString(t, doneText))},
	)
}

func TestNativeStream_Responses_TextSplitEverywhere(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	full := "Mail " + ps[0] + " now."
	want := "Mail " + nativeTestEmail + " now."
	for _, frags := range splitVariants(full) {
		r := NewNativeStreamRestorer(f, NativeResponses)
		out, terminal, err := feedNative(r, responsesTextStream(t, frags, full))
		if err != nil || !terminal {
			t.Fatalf("frags %q: terminal=%v err=%v", frags, terminal, err)
		}
		if strings.Contains(out, "PII_") || strings.Contains(out, `"token"`) || strings.Contains(out, "obfuscation") {
			t.Fatalf("frags %q: pseudonym leaked or field not dropped: %s", frags, out)
		}
		evs := clientEvents(t, out)
		if got := deltaText(t, evs, "response.output_text.delta", "", "delta"); got != want {
			t.Fatalf("frags %q: delta text = %q, want %q", frags, got, want)
		}
		if got := deltaText(t, evs, "response.output_text.done", "", "text"); got != want {
			t.Fatalf("frags %q: done text = %q", frags, got)
		}
		if strings.Count(out, nativeTestEmail) < 4 {
			t.Fatalf("frags %q: done events not restored: %s", frags, out)
		}
	}
}

func TestNativeStream_Responses_TrailingMarkerPrefixIsFlushedBeforeDone(t *testing.T) {
	t.Parallel()
	f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	r := NewNativeStreamRestorer(f, NativeResponses)
	out, _, err := feedNative(r, responsesTextStream(t, []string{"over HTT", "P"}, "over HTTP"))
	if err != nil {
		t.Fatalf("feed: %v", err)
	}
	evs := clientEvents(t, out)
	if got := deltaText(t, evs, "response.output_text.delta", "", "delta"); got != "over HTTP" {
		t.Fatalf("delta text = %q", got)
	}
	var deltaPos, donePos = -1, -1
	for i, ev := range evs {
		if ev.typ == "response.output_text.delta" {
			deltaPos = i
		}
		if ev.typ == "response.output_text.done" {
			donePos = i
		}
	}
	if deltaPos > donePos {
		t.Errorf("flushed delta must precede the done event: %d > %d", deltaPos, donePos)
	}
}

func TestNativeStream_Responses_FunctionArguments(t *testing.T) {
	t.Parallel()
	const quoted = `Max "Mad" Mustermann`
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail, "NAME", quoted)
	args := `{"to":"` + ps[0] + `","who":"` + ps[1] + `"}`
	for _, frags := range splitVariants(args) {
		evs := []sseEvent{
			{"response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"c","name":"send","arguments":""}}`},
		}
		for i, fr := range frags {
			evs = append(evs, sseEvent{"response.function_call_arguments.delta", fmt.Sprintf(`{"type":"response.function_call_arguments.delta","sequence_number":%d,"item_id":"fc_1","output_index":2,"delta":%s}`, 2+i, nativeJSONString(t, fr))})
		}
		evs = append(evs,
			sseEvent{"response.function_call_arguments.done", `{"type":"response.function_call_arguments.done","sequence_number":90,"item_id":"fc_1","output_index":2,"arguments":` + nativeJSONString(t, args) + `}`},
			sseEvent{"response.output_item.done", `{"type":"response.output_item.done","sequence_number":91,"output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"c","name":"send","arguments":` + nativeJSONString(t, args) + `}}`},
			sseEvent{"response.completed", `{"type":"response.completed","sequence_number":92,"response":{"output":[{"type":"function_call","name":"send","arguments":` + nativeJSONString(t, args) + `}]}}`},
		)
		r := NewNativeStreamRestorer(f, NativeResponses)
		out, terminal, err := feedNative(r, evs)
		if err != nil || !terminal {
			t.Fatalf("frags %q: terminal=%v err=%v", frags, terminal, err)
		}
		if strings.Contains(out, "PII_") {
			t.Fatalf("frags %q: pseudonym leaked: %s", frags, out)
		}
		got := deltaText(t, clientEvents(t, out), "response.function_call_arguments.delta", "", "delta")
		var parsed struct{ To, Who string }
		if err := jsonx.Unmarshal([]byte(got), &parsed); err != nil || parsed.To != nativeTestEmail || parsed.Who != quoted {
			t.Fatalf("frags %q: arguments = %s (%v)", frags, got, err)
		}
		doneArgs := deltaText(t, clientEvents(t, out), "response.function_call_arguments.done", "", "arguments")
		if doneArgs != got {
			t.Fatalf("frags %q: done arguments %q differ from streamed %q", frags, doneArgs, got)
		}
	}
}

func TestNativeStream_Responses_CustomToolInput(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	input := "*** Add File: notes.txt\n+owner \"" + ps[0] + "\"\n"
	for _, frags := range splitVariants(input) {
		evs := []sseEvent{}
		for i, fr := range frags {
			evs = append(evs, sseEvent{"response.custom_tool_call_input.delta", fmt.Sprintf(`{"type":"response.custom_tool_call_input.delta","sequence_number":%d,"item_id":"ctc_1","output_index":3,"delta":%s}`, i, nativeJSONString(t, fr))})
		}
		evs = append(evs,
			sseEvent{"response.custom_tool_call_input.done", `{"type":"response.custom_tool_call_input.done","sequence_number":99,"item_id":"ctc_1","output_index":3,"input":` + nativeJSONString(t, input) + `}`},
			sseEvent{"response.completed", `{"type":"response.completed","response":{"output":[{"type":"custom_tool_call","name":"apply_patch","input":` + nativeJSONString(t, input) + `}]}}`})
		out, terminal, err := feedNative(NewNativeStreamRestorer(f, NativeResponses), evs)
		if err != nil || !terminal {
			t.Fatalf("frags %q: terminal=%v err=%v", frags, terminal, err)
		}
		want := "*** Add File: notes.txt\n+owner \"" + nativeTestEmail + "\"\n"
		got := deltaText(t, clientEvents(t, out), "response.custom_tool_call_input.delta", "", "delta")
		if got != want || strings.Contains(out, "PII_") {
			t.Fatalf("frags %q: input = %q (leak: %v)", frags, got, strings.Contains(out, "PII_"))
		}
		if done := deltaText(t, clientEvents(t, out), "response.custom_tool_call_input.done", "", "input"); done != want {
			t.Fatalf("frags %q: done input = %q", frags, done)
		}
	}
}

func TestNativeStream_Responses_ReasoningVerbatim(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	ev := `{"type":"response.reasoning_summary_text.delta","sequence_number":4,"item_id":"rs","output_index":0,"summary_index":0,"delta":"about ` + ps[0] + `"}`
	item := `{"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"about ` + ps[0] + `"}],"encrypted_content":"gAAA"}}`
	out, _, err := feedNative(NewNativeStreamRestorer(f, NativeResponses), []sseEvent{
		{"response.reasoning_summary_text.delta", ev},
		{"response.output_item.done", item},
	})
	if err != nil {
		t.Fatalf("feed: %v", err)
	}
	if !strings.Contains(out, ev) || strings.Contains(out, nativeTestEmail) || strings.Count(out, ps[0]) != 2 {
		t.Errorf("reasoning must stay verbatim: %s", out)
	}
}

func TestNativeStream_Responses_RefusalAndError(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	out, terminal, err := feedNative(NewNativeStreamRestorer(f, NativeResponses), []sseEvent{
		{"response.refusal.delta", `{"type":"response.refusal.delta","sequence_number":1,"output_index":0,"content_index":0,"delta":"no ` + ps[0] + `"}`},
		{"response.refusal.done", `{"type":"response.refusal.done","sequence_number":2,"output_index":0,"content_index":0,"refusal":"no ` + ps[0] + `"}`},
		{"error", `{"type":"error","code":"x","message":"bad ` + ps[0] + `"}`},
	})
	if err != nil || !terminal || strings.Contains(out, "PII_") || strings.Count(out, nativeTestEmail) != 3 {
		t.Fatalf("out=%q terminal=%v err=%v", out, terminal, err)
	}
}

func TestNativeStream_Responses_FailClosed(t *testing.T) {
	t.Parallel()
	_, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	delta := func(s string) sseEvent {
		return sseEvent{"response.output_text.delta", `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":` + nativeJSONString(t, s) + `}`}
	}
	tests := []struct {
		name   string
		events []sseEvent
	}{
		{"truncated pseudonym at done", []sseEvent{delta("x " + ps[0][:10]), {"response.output_text.done", `{"type":"response.output_text.done","output_index":0,"content_index":0,"text":"x"}`}}},
		{"truncated pseudonym at completed", []sseEvent{delta("x " + ps[0][:10]), {"response.completed", `{"type":"response.completed","response":{}}`}}},
		{"truncated pseudonym at item done", []sseEvent{delta("x " + ps[0][:10]), {"response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{}}`}}},
		{"unknown delta event", []sseEvent{{"response.code_interpreter_call_code.delta", `{"type":"response.code_interpreter_call_code.delta","output_index":0,"delta":"x"}`}}},
		{"delta without output index", []sseEvent{{"response.output_text.delta", `{"type":"response.output_text.delta","content_index":0,"delta":"x"}`}}},
		{"delta without content index", []sseEvent{{"response.output_text.delta", `{"type":"response.output_text.delta","output_index":0,"delta":"x"}`}}},
		{"delta not a string", []sseEvent{{"response.output_text.delta", `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":3}`}}},
		{"done without indexes", []sseEvent{{"response.output_text.done", `{"type":"response.output_text.done","text":"x"}`}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
			out, _, err := feedNative(NewNativeStreamRestorer(f, NativeResponses), tt.events)
			if err == nil {
				t.Fatalf("want error, got output %q", out)
			}
			if strings.Contains(out, "PII_") {
				t.Errorf("pseudonym reached the client: %q", out)
			}
		})
	}
}

func TestNativeStream_UnknownFormat(t *testing.T) {
	t.Parallel()
	f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	r := NewNativeStreamRestorer(f, NativeFormat(0))
	if _, _, err := feedNative(r, []sseEvent{{"x", `{"type":"x"}`}}); err == nil {
		t.Fatal("want error")
	}
}

func TestNativeStream_LaneLimit(t *testing.T) {
	t.Parallel()
	f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	r := NewNativeStreamRestorer(f, NativeMessages)
	var err error
	for i := 0; i <= maxNativeLanes && err == nil; i++ {
		_, _, err = feedNative(r, []sseEvent{{"content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"text_delta","text":"x"}}`, i)}})
	}
	if err == nil {
		t.Fatal("want error after exceeding the lane limit")
	}
}
