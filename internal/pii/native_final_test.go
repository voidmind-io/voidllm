package pii

import (
	"strings"
	"testing"
)

func upperHex(p string) string { return p[:7] + strings.ToUpper(p[7:]) }

func TestRestoreNative_UppercaseHex(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	up := upperHex(ps[0])
	if up == ps[0] {
		t.Fatal("test pseudonym has no hex letters")
	}
	out, err := f.RestoreNative([]byte(`{"content":[{"type":"text","text":"mail ` + up + `"},{"type":"tool_use","id":"t","name":"x","input":{"a":"` + up + `"}}],"output":[{"type":"function_call","arguments":"{\"to\":\"` + up + `\"}"}]}`))
	if err != nil || strings.Contains(strings.ToUpper(string(out)), "PII_") || strings.Count(string(out), nativeTestEmail) != 3 {
		t.Fatalf("out=%s err=%v", out, err)
	}
	g, _ := nativeFilterWith(t, "EMAIL", "other@example.com")
	for _, body := range []string{
		`{"content":[{"type":"text","text":"` + up + `"}]}`,
		`{"content":[{"type":"tool_use","id":"t","name":"x","input":{"` + up + `":1}}]}`,
	} {
		if out, err := g.RestoreNative([]byte(body)); err != nil || string(out) != body {
			t.Fatalf("unknown uppercase pseudonym must be passed on unchanged, got %s err=%v", out, err)
		}
	}
}

func TestNativeStream_UppercaseHex(t *testing.T) {
	t.Parallel()
	_, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	up := upperHex(ps[0])
	full := "Mail " + up + " now."
	for _, frags := range splitVariants(full) {
		f, _ := nativeFilterWith(t, "EMAIL", nativeTestEmail)
		out, _, err := feedNative(NewNativeStreamRestorer(f, NativeMessages), messagesTextStream(t, frags))
		if err != nil {
			t.Fatalf("frags %q: %v", frags, err)
		}
		if got := deltaText(t, clientEvents(t, out), "content_block_delta", "delta", "text"); got != "Mail "+nativeTestEmail+" now." || strings.Contains(strings.ToUpper(out), "PII_") {
			t.Fatalf("frags %q: text %q", frags, got)
		}
	}
	g, _ := nativeFilterWith(t, "EMAIL", "other@example.com")
	out, _, err := feedNative(NewNativeStreamRestorer(g, NativeMessages), messagesTextStream(t, []string{"x ", up[:12], up[12:]}))
	if err != nil {
		t.Fatalf("unknown uppercase pseudonym: %v", err)
	}
	if got := deltaText(t, clientEvents(t, out), "content_block_delta", "delta", "text"); got != "x "+up {
		t.Fatalf("unknown uppercase pseudonym must be passed on unchanged: %q", got)
	}
	for _, in := range []string{"PII_EM_0123456789ABCDEF0123456", "PII_EM_ABC"} {
		if canonicalHoldBack([]byte(in)) != len(in) {
			t.Errorf("canonicalHoldBack(%q) must hold all", in)
		}
	}
}

func TestNativeStream_LogprobsAreNeverForwarded(t *testing.T) {
	t.Parallel()
	f, ps := nativeFilterWith(t, "EMAIL", nativeTestEmail)
	lp := `[{"token":"` + ps[0][:9] + `","logprob":-0.1,"bytes":[1],"top_logprobs":[]}]`
	out, _, err := feedNative(NewNativeStreamRestorer(f, NativeResponses), []sseEvent{
		{"response.output_text.delta", `{"type":"response.output_text.delta","sequence_number":1,"item_id":"i","output_index":0,"content_index":0,"delta":"hi","logprobs":` + lp + `}`},
		{"response.output_text.done", `{"type":"response.output_text.done","sequence_number":2,"item_id":"i","output_index":0,"content_index":0,"text":"hi","logprobs":` + lp + `}`},
		{"response.completed", `{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"hi","logprobs":` + lp + `}]}]}}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "PII") || strings.Contains(out, "logprob\"") || strings.Count(out, `"logprobs":[]`) != 3 {
		t.Errorf("logprobs must be emitted empty everywhere: %s", out)
	}
	body, err := f.RestoreNative([]byte(`{"output":[{"type":"message","content":[{"type":"output_text","text":"hi","logprobs":` + lp + `}]}]}`))
	if err != nil || strings.Contains(string(body), "PII") || !strings.Contains(string(body), `"logprobs":[]`) {
		t.Errorf("buffered: %s %v", body, err)
	}
}

func TestAnonymizeNative_PromptTemplateRejected(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"model":"m","input":"x","prompt":{"id":"pmpt_1","variables":{"f":{"type":"input_file","file_data":"data:application/pdf;base64,AAAA"}}}}`,
		`{"model":"m","input":"x","prompt":{"id":"pmpt_1"}}`,
	} {
		if _, _, err := anonNative(t, NativeResponses, body); err == nil {
			t.Errorf("prompt must be rejected: %s", body)
		}
	}
	if _, _, err := anonNative(t, NativeResponses, `{"model":"m","input":"x","prompt":null}`); err != nil {
		t.Errorf("null prompt: %v", err)
	}
}
