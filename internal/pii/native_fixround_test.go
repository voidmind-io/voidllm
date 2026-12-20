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
	t.Run("escaped unknown pseudonym in arguments is withheld", func(t *testing.T) {
		g, _ := nativeFilterWith(t, "EMAIL", "other@example.com")
		args := nativeJSONString(t, `{"to":"`+esc+`"}`)
		if out, err := g.RestoreNative([]byte(`{"output":[{"type":"function_call","arguments":` + args + `}]}`)); err == nil {
			t.Fatalf("want error, got %s", out)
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
	if _, _, err = feedNative(r, []sseEvent{{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"4"}}`}}); err == nil {
		t.Fatal("completed foreign pseudonym must abort")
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
	f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	frag := func(s string) sseEvent {
		return sseEvent{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + nativeJSONString(t, s) + `}}`}
	}
	tests := []struct {
		name  string
		frags []string
		bad   bool
	}{
		{"escaped P", []string{`{"a":"` + bsu + `0050II_EM_`}, true},
		{"escape split across events", []string{`{"a":"` + bsu + `00`, `50II"}`}, true},
		{"escaped underscore", []string{`{"a":"PII` + bsu + `005f"}`}, true},
		{"escaped umlaut is fine", []string{`{"a":"` + bsu + `00fc` + bsu + `00e9 \n"}`}, false},
		{"escaped quote is fine", []string{`{"a":"say \"hi\""}`}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var events []sseEvent
			for _, fr := range tt.frags {
				events = append(events, frag(fr))
			}
			_, _, err := feedNative(NewNativeStreamRestorer(f, NativeMessages), events)
			if (err != nil) != tt.bad {
				t.Fatalf("err = %v, bad = %t", err, tt.bad)
			}
		})
	}
	_ = fmt.Sprint
}
