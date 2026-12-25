package pii

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// bsu is the start of a JSON unicode escape.
const bsu = "\\u"

func TestAnonymizeNative_VerbatimTextIsChecked(t *testing.T) {
	t.Parallel()
	msgs := func(thinking string) string {
		return `{"model":"m","messages":[{"role":"user","content":"Continue"},{"role":"assistant","content":[{"type":"thinking","thinking":` + nativeJSONString(t, thinking) + `,"signature":"sig"}]}]}`
	}
	resp := func(summary string) string {
		return `{"model":"m","input":[{"role":"user","content":"Continue"},{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":` + nativeJSONString(t, summary) + `}]}]}`
	}
	tests := []struct {
		name    string
		format  NativeFormat
		body    string
		wantErr bool
	}{
		{"thinking email without other occurrence", NativeMessages, msgs("write to " + nativeTestEmail), true},
		{"thinking iban", NativeMessages, msgs("account DE89370400440532013000"), true},
		{"reasoning summary email", NativeResponses, resp("mail " + nativeTestEmail), true},
		{"reasoning content part", NativeResponses, `{"model":"m","input":[{"type":"reasoning","id":"r","summary":[],"content":[{"type":"reasoning_text","text":"` + nativeTestEmail + `"}]}]}`, true},
		{"thinking with our pseudonym", NativeMessages, msgs("write to PII_EM_0123456789abcdef01234567 now"), false},
		{"thinking plain text", NativeMessages, msgs("I should call the tool"), false},
		{"reasoning plain text", NativeResponses, resp("planning the call"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := anonNative(t, tt.format, tt.body)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %t", err, tt.wantErr)
			}
		})
	}
}

func TestAnonymizeNative_VerbatimOriginalIsCaseInsensitive(t *testing.T) {
	t.Parallel()
	body := `{"model":"m","messages":[{"role":"user","content":"Write to Alice.Jones@Example.COM"},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"mail alice.jones@example.com","signature":"s"}]}]}`
	if _, _, err := anonNative(t, NativeMessages, body); err == nil {
		t.Fatal("case variant of an original must be rejected")
	}
}

func TestAnonymizeNative_VerbatimSkipsNameDetectors(t *testing.T) {
	t.Parallel()
	re, err := NewRegexDetector(DefaultPatterns())
	if err != nil {
		t.Fatal(err)
	}
	gz, err := NewGazetteerDetector([]Gazetteer{{Name: "n", Type: "NAME", Terms: []string{"Anna"}}}, GazetteerOptions{CaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	f := NewEngine(testSecret, []Detector{re, gz}).NewFilter(testOrgID)
	thinking := `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":"Anna is a common name","signature":"s"}]}]}`
	if _, err := f.AnonymizeNative(NativeMessages, []byte(thinking)); err != nil {
		t.Fatalf("name list hit in thinking must not reject: %v", err)
	}
	text := `{"model":"m","messages":[{"role":"user","content":"hi Anna"}]}`
	out, err := f.AnonymizeNative(NativeMessages, []byte(text))
	if err != nil || strings.Contains(string(out), "Anna") {
		t.Fatalf("ordinary text must still be pseudonymized: %s %v", out, err)
	}
}

func TestAnonymizeNative_JSONInStrings(t *testing.T) {
	t.Parallel()
	args := `{"b": 1, "to":"` + bsu + `0061lice@example.com","a":["x","` + nativeTestEmail + `"]}`
	tests := []struct {
		name   string
		format NativeFormat
		body   string
		keep   string
	}{
		{"responses function_call arguments", NativeResponses, `{"model":"m","input":[{"type":"function_call","call_id":"c","name":"f","arguments":` + nativeJSONString(t, args) + `}]}`, `{\"b\": 1, \"to\":\"PII_EM_`},
		{"responses custom_tool_call input", NativeResponses, `{"model":"m","input":[{"type":"custom_tool_call","call_id":"c","name":"f","input":` + nativeJSONString(t, args) + `}]}`, `{\"b\": 1, \"to\":\"PII_EM_`},
		{"responses function_call_output", NativeResponses, `{"model":"m","input":[{"type":"function_call_output","call_id":"c","output":` + nativeJSONString(t, args) + `}]}`, `{\"b\": 1, \"to\":\"PII_EM_`},
		{"messages tool_result string", NativeMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":` + nativeJSONString(t, args) + `}]}]}`, `{\"b\": 1, \"to\":\"PII_EM_`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out, f, err := anonNative(t, tt.format, tt.body)
			if err != nil {
				t.Fatalf("AnonymizeNative: %v", err)
			}
			if strings.Contains(out, nativeTestEmail) || strings.Contains(out, bsu+"0061lice") || strings.Contains(strings.ToLower(out), "alice@example") {
				t.Errorf("original reached the output: %s", out)
			}
			if !strings.Contains(out, tt.keep) {
				t.Errorf("order or formatting lost, want %q in %s", tt.keep, out)
			}
			if len(f.rev) != 2 {
				t.Errorf("want two mappings (the escaped alice and the plain email), got %d", len(f.rev))
			}
		})
	}
}

func TestAnonymizeNative_JSONInStringFallsBackToText(t *testing.T) {
	t.Parallel()
	body := `{"model":"m","input":[{"type":"function_call","call_id":"c","name":"f","arguments":"not json ` + nativeTestEmail + `"}]}`
	out, _, err := anonNative(t, NativeResponses, body)
	if err != nil || strings.Contains(out, nativeTestEmail) {
		t.Fatalf("out=%s err=%v", out, err)
	}
	if _, _, err := anonNative(t, NativeResponses, `{"model":"m","input":[{"type":"function_call","call_id":"c","name":"f","arguments":"{\"`+nativeTestEmail+`\":1}"}]}`); err == nil {
		t.Fatal("PII in a JSON key must be rejected")
	}
}

func TestAnonymizeNative_CompactionRejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		format NativeFormat
		body   string
	}{
		{NativeMessages, `{"model":"m","messages":[],"context_management":{"edits":[{"type":"compact_20260112"}]}}`},
		{NativeMessages, `{"model":"m","messages":[{"role":"assistant","content":[{"type":"compaction","content":"x"}]}]}`},
		{NativeResponses, `{"model":"m","input":"x","context_management":[{"type":"compaction","compact_threshold":1000}]}`},
		{NativeResponses, `{"model":"m","input":[{"type":"compaction","id":"c","encrypted_content":"x"}]}`},
	}
	for i, tt := range tests {
		_, _, err := anonNative(t, tt.format, tt.body)
		if !errors.Is(err, ErrNativeUnsupported) {
			t.Errorf("case %d: err = %v, want ErrNativeUnsupported", i, err)
		}
	}
	// Other edits stay allowed.
	if _, _, err := anonNative(t, NativeMessages, `{"model":"m","messages":[],"context_management":{"edits":[{"type":"clear_tool_uses_20250919"}]}}`); err != nil {
		t.Errorf("clear edits must stay allowed: %v", err)
	}
}

func TestRestoreNative_FixRound(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	esc := strings.Replace(ps[0], "PI", bsu+"0050I", 1)
	t.Run("escaped pseudonym in arguments is restored", func(t *testing.T) {
		args := nativeJSONString(t, `{"to":"`+esc+`"}`)
		out, err := f.RestoreNative([]byte(`{"output":[{"type":"function_call","arguments":` + args + `}]}`))
		if err != nil || !strings.Contains(string(out), nativeTestEmail) || strings.Contains(string(out), "PII_") {
			t.Fatalf("out=%s err=%v", out, err)
		}
	})
	t.Run("escaped unknown pseudonym in arguments is passed on", func(t *testing.T) {
		g, _ := nativeFilterWith(t, "EMAIL", "other@example.com")
		body := `{"output":[{"type":"function_call","arguments":` + nativeJSONString(t, `{"to":"`+esc+`"}`) + `}]}`
		if out, err := g.RestoreNative([]byte(body)); err != nil || string(out) != body {
			t.Fatalf("want the body unchanged, got %s err=%v", out, err)
		}
	})
	t.Run("formatting of arguments is kept", func(t *testing.T) {
		args := nativeJSONString(t, `{"z": 1, "to":"`+ps[0]+`", "a":2}`)
		out, err := f.RestoreNative([]byte(`{"output":[{"type":"function_call","arguments":` + args + `}]}`))
		if err != nil || !strings.Contains(string(out), `{\"z\": 1, \"to\":\"`+nativeTestEmail+`\", \"a\":2}`) {
			t.Fatalf("out=%s err=%v", out, err)
		}
	})
	t.Run("thinking-typed object inside tool input is restored", func(t *testing.T) {
		body := `{"content":[{"type":"tool_use","id":"t","name":"x","input":{"type":"thinking","signature":"` + ps[0] + `","note":"` + ps[0] + `"}}]}`
		out, err := f.RestoreNative([]byte(body))
		if err != nil || strings.Contains(string(out), "PII_") {
			t.Fatalf("out=%s err=%v", out, err)
		}
	})
	t.Run("thinking block at its position stays opaque", func(t *testing.T) {
		out, err := f.RestoreNative([]byte(`{"content":[{"type":"thinking","thinking":"` + ps[0] + `","signature":"s"}]}`))
		if err != nil || !strings.Contains(string(out), ps[0]) {
			t.Fatalf("out=%s err=%v", out, err)
		}
	})
	t.Run("array body", func(t *testing.T) {
		out, err := f.RestoreNative([]byte(`[{"text":"` + ps[0] + `"},{"text":"x"}]`))
		if err != nil || !jsonx.Valid(out) || !strings.Contains(string(out), nativeTestEmail) {
			t.Fatalf("out=%s err=%v", out, err)
		}
	})
	t.Run("array elements do not inherit the key", func(t *testing.T) {
		out, err := f.RestoreNative([]byte(`{"arguments":["` + ps[0] + `"]}`))
		if err != nil || !strings.Contains(string(out), nativeTestEmail) {
			t.Fatalf("out=%s err=%v", out, err)
		}
	})
}

func TestNativeStream_EarlierTurnPseudonymIsHeldBack(t *testing.T) {
	t.Parallel()
	f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	foreign := "PII_EM_0123456789abcdef01234567"
	r := NewNativeStreamRestorer(f, NativeMessages)
	var out strings.Builder
	var err error
	for _, frag := range []string{"see ", foreign[:30]} {
		var o string
		o, _, err = feedNative(r, []sseEvent{{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + nativeJSONString(t, frag) + `}}`}})
		out.WriteString(o)
		if err != nil {
			t.Fatalf("early error: %v", err)
		}
	}
	if strings.Contains(out.String(), "PII") {
		t.Fatalf("part of a foreign pseudonym was emitted: %q", out.String())
	}
	o, _, err := feedNative(r, []sseEvent{{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"7"}}`}})
	out.WriteString(o)
	if err != nil {
		t.Fatalf("completed foreign pseudonym: %v", err)
	}
	if got := deltaText(t, clientEvents(t, out.String()), "content_block_delta", "delta", "text"); got != "see "+foreign {
		t.Fatalf("completed foreign pseudonym must be passed on unchanged, got %q", got)
	}
}

func TestCanonicalHoldBack(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want int
	}{
		{"hello", 0}, {"hello P", 1}, {"PII", 3}, {"PII_", 4}, {"PII_EM", 6}, {"PII_EM_", 7},
		{"x PII_EM_0123", 11}, {"PII_EM_0123456789abcdef0123456", 30}, {"PII_EM_0123456789abcdef01234567", 0},
		{"PII_E!", 0}, {"PII_EM_XYZ", 0}, {"a PIIx", 0},
	}
	for _, tt := range tests {
		if got := canonicalHoldBack([]byte(tt.in)); got != tt.want {
			t.Errorf("canonicalHoldBack(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestNativeStream_EscapedPseudonymCharsInArguments(t *testing.T) {
	t.Parallel()
	const quoted = `Max "Mad" Mustermann`
	_, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail, "NAME", quoted)
	escP := strings.Replace(ps[0], "PI", bsu+"0050I", 1)
	escName := strings.Replace(ps[1], "_", bsu+"005f", 1)
	foreign := strings.Replace("PII_EM_0123456789abcdef01234567", "PI", bsu+"0050I", 1)
	args := func(frags ...string) []sseEvent {
		var evs []sseEvent
		for _, fr := range frags {
			evs = append(evs, sseEvent{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + nativeJSONString(t, fr) + `}}`})
		}
		return append(evs, sseEvent{"content_block_stop", `{"type":"content_block_stop","index":0}`})
	}
	partial := func(out string) string {
		return deltaText(t, clientEvents(t, out), "content_block_delta", "delta", "partial_json")
	}

	t.Run("escaped known pseudonym is restored, split at every position", func(t *testing.T) {
		t.Parallel()
		full := `{"to":"` + escP + `","who":"` + escName + `"}`
		for _, frags := range splitVariants(full) {
			g, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail, "NAME", quoted)
			out, _, err := feedNative(NewNativeStreamRestorer(g, NativeMessages), args(frags...))
			if err != nil {
				t.Fatalf("frags %q: %v", frags, err)
			}
			var parsed struct{ To, Who string }
			if err := jsonx.Unmarshal([]byte(partial(out)), &parsed); err != nil || parsed.To != nativeTestEmail || parsed.Who != quoted {
				t.Fatalf("frags %q: %q (%v)", frags, partial(out), err)
			}
			if strings.Contains(out, "PII_") {
				t.Fatalf("frags %q: pseudonym leaked", frags)
			}
		}
	})
	t.Run("escaped unknown pseudonym is passed on", func(t *testing.T) {
		t.Parallel()
		g, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
		full := `{"a":"` + foreign + `"}`
		out, _, err := feedNative(NewNativeStreamRestorer(g, NativeMessages), args(full))
		var sent, got struct{ A string }
		if err != nil || jsonx.Unmarshal([]byte(full), &sent) != nil || jsonx.Unmarshal([]byte(partial(out)), &got) != nil || got != sent {
			t.Fatalf("out=%q err=%v", out, err)
		}
	})
	t.Run("incomplete escape is held back", func(t *testing.T) {
		t.Parallel()
		g, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
		out, _, err := feedNative(NewNativeStreamRestorer(g, NativeMessages), args(`{"a":"x` + bsu + `00`)[:1])
		if err != nil || strings.Contains(out, bsu) || !strings.Contains(out, `{\"a\":\"x`) {
			t.Fatalf("out=%q err=%v", out, err)
		}
	})
	t.Run("ordinary escapes pass unchanged", func(t *testing.T) {
		t.Parallel()
		g, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
		in := `{"a":"` + bsu + `00fc` + bsu + `00e9 \n \"q\" \\u0041"}`
		out, _, err := feedNative(NewNativeStreamRestorer(g, NativeMessages), args(in))
		if err != nil || partial(out) != in {
			t.Fatalf("got %q want %q (%v)", partial(out), in, err)
		}
	})
	t.Run("custom tool input as JSON is restored with escaping", func(t *testing.T) {
		t.Parallel()
		g, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail, "NAME", quoted)
		full := `{"who":"` + escName + `"}`
		var evs []sseEvent
		for i, fr := range []string{full[:9], full[9:20], full[20:]} {
			evs = append(evs, sseEvent{"response.custom_tool_call_input.delta", fmt.Sprintf(`{"type":"response.custom_tool_call_input.delta","sequence_number":%d,"item_id":"i","output_index":1,"delta":%s}`, i, nativeJSONString(t, fr))})
		}
		out, _, err := feedNative(NewNativeStreamRestorer(g, NativeResponses), evs)
		if err != nil {
			t.Fatal(err)
		}
		got := deltaText(t, clientEvents(t, out), "response.custom_tool_call_input.delta", "", "delta")
		var parsed struct{ Who string }
		if err := jsonx.Unmarshal([]byte(got), &parsed); err != nil || parsed.Who != quoted {
			t.Fatalf("got %q (%v)", got, err)
		}
	})
	t.Run("custom tool input as free text keeps quotes", func(t *testing.T) {
		t.Parallel()
		g, _ := nativeFilterWith(t, "NAME", quoted)
		ps2, _ := g.pseudonymFor("NAME", quoted)
		full := "owner: " + ps2 + "\n"
		ev := sseEvent{"response.custom_tool_call_input.delta", `{"type":"response.custom_tool_call_input.delta","output_index":1,"delta":` + nativeJSONString(t, full) + `}`}
		out, _, err := feedNative(NewNativeStreamRestorer(g, NativeResponses), []sseEvent{ev})
		got := deltaText(t, clientEvents(t, out), "response.custom_tool_call_input.delta", "", "delta")
		if err != nil || got != "owner: "+quoted+"\n" {
			t.Fatalf("got %q (%v)", got, err)
		}
	})
	t.Run("custom tool input with an escaped foreign pseudonym is passed on", func(t *testing.T) {
		t.Parallel()
		g, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
		ev := sseEvent{"response.custom_tool_call_input.delta", `{"type":"response.custom_tool_call_input.delta","output_index":1,"delta":` + nativeJSONString(t, `{"a":"`+foreign+`"}`) + `}`}
		out, _, err := feedNative(NewNativeStreamRestorer(g, NativeResponses), []sseEvent{ev})
		if err != nil {
			t.Fatalf("out=%q err=%v", out, err)
		}
		var sent, got struct{ A string }
		text := deltaText(t, clientEvents(t, out), "response.custom_tool_call_input.delta", "", "delta")
		if jsonx.Unmarshal([]byte(`{"a":"`+foreign+`"}`), &sent) != nil || jsonx.Unmarshal([]byte(text), &got) != nil || got != sent {
			t.Fatalf("got %q", text)
		}
	})
}

func TestAnonymizeNative_JSONTextInParts(t *testing.T) {
	t.Parallel()
	inner := `{"to":"` + bsu + `0061lice@example.com"}`
	tests := []struct {
		name   string
		format NativeFormat
		body   string
	}{
		{"function_call_output parts", NativeResponses, `{"model":"m","input":[{"type":"function_call_output","call_id":"c","output":[{"type":"input_text","text":` + nativeJSONString(t, inner) + `}]}]}`},
		{"custom_tool_call_output parts", NativeResponses, `{"model":"m","input":[{"type":"custom_tool_call_output","call_id":"c","output":[{"type":"input_text","text":` + nativeJSONString(t, inner) + `}]}]}`},
		{"tool_result text blocks", NativeMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"text","text":` + nativeJSONString(t, inner) + `}]}]}]}`},
		{"doubly nested JSON in string", NativeResponses, `{"model":"m","input":[{"type":"function_call","call_id":"c","name":"f","arguments":` + nativeJSONString(t, `{"payload":`+nativeJSONString(t, inner)+`}`) + `}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out, _, err := anonNative(t, tt.format, tt.body)
			if err != nil {
				t.Fatalf("AnonymizeNative: %v", err)
			}
			if strings.Contains(strings.ToLower(out), "alice@example") || strings.Contains(out, "0061lice") || !strings.Contains(out, "PII_EM_") {
				t.Errorf("original reached the output: %s", out)
			}
		})
	}
}

func TestAnonymizeNative_NumbersAndKeys(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		format  NativeFormat
		body    string
		wantErr bool
	}{
		{"card number in tool_use input", NativeMessages, `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"pay","input":{"card_number":4111111111111111}}]}]}`, true},
		{"card number in JSON tool output", NativeResponses, `{"model":"m","input":[{"type":"function_call_output","call_id":"c","output":"{\"card_number\":4111111111111111}"}]}`, true},
		{"card number in tool_result string", NativeMessages, `{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"{\"n\":[4111111111111111]}"}]}]}`, true},
		{"card number in a top-level field", NativeMessages, `{"model":"m","messages":[],"metadata":{"n":4111111111111111}}`, true},
		{"short numbers are fine", NativeMessages, `{"model":"m","max_tokens":4096,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"x","input":{"n":42,"f":1.5e3,"neg":-7}}]}]}`, false},
		{"pseudonym as key is fine", NativeResponses, `{"model":"m","input":[{"type":"function_call_output","call_id":"c","output":"{\"PII_EM_0123456789abcdef01234567\":\"processed\"}"}]}`, false},
		{"pseudonym as key in tool input is fine", NativeMessages, `{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"x","input":{"PII_EM_0123456789abcdef01234567":"processed"}}]}]}`, false},
		{"email as key is rejected", NativeResponses, `{"model":"m","input":[{"type":"function_call_output","call_id":"c","output":"{\"` + nativeTestEmail + `\":1}"}]}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out, _, err := anonNative(t, tt.format, tt.body)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %t (%s)", err, tt.wantErr, out)
			}
		})
	}
}

func TestAnonymizeNative_MalformedContextManagement(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		format  NativeFormat
		body    string
		wantErr bool
	}{
		{"messages as array", NativeMessages, `{"model":"m","messages":[],"context_management":[{"type":"compact_20260112"}]}`, true},
		{"messages as string", NativeMessages, `{"model":"m","messages":[],"context_management":"compact"}`, true},
		{"messages edits as object", NativeMessages, `{"model":"m","messages":[],"context_management":{"edits":{"type":"compact_20260112"}}}`, true},
		{"messages edit without type", NativeMessages, `{"model":"m","messages":[],"context_management":{"edits":[{}]}}`, true},
		{"messages object without edits", NativeMessages, `{"model":"m","messages":[],"context_management":{}}`, false},
		{"messages null", NativeMessages, `{"model":"m","messages":[],"context_management":null}`, false},
		{"responses as object", NativeResponses, `{"model":"m","input":"x","context_management":{"type":"compaction","compact_threshold":1}}`, true},
		{"responses entry without type", NativeResponses, `{"model":"m","input":"x","context_management":[{}]}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := anonNative(t, tt.format, tt.body)
			if tt.wantErr && !errors.Is(err, ErrNativeUnsupported) {
				t.Fatalf("err = %v, want ErrNativeUnsupported", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
