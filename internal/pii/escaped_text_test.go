package pii

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// serializedTextFilter returns a filter with the rule and name detectors.
func serializedTextFilter(t *testing.T) *Filter {
	t.Helper()
	rules, err := NewRulesDetector(RulesOptions{Checksums: true, GermanIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	names, err := NewNameDetector(nil)
	if err != nil {
		t.Fatal(err)
	}
	return NewEngine(testSecret, []Detector{rules, names}).NewFilter(testOrgID)
}

func serialized(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestAnonymize_ValuesInSerializedText sends values next to escape sequences in
// text that is itself serialized, on every filtered shape.
func TestAnonymize_ValuesInSerializedText(t *testing.T) {
	t.Parallel()
	values := []string{"DE89370400440532013000", "4111111111111111", "86095742719", "Jens Schwarzkopf"}
	tool := serialized(t, map[string]string{"notiz": "Bankverbindung:\nDE89370400440532013000\nKarte:\t4111111111111111\nSteuer-ID:\n86095742719\nJens Schwarzkopf"})
	twice := serialized(t, map[string]string{"log": tool})

	for name, text := range map[string]string{
		"document":            tool,
		"document after text": "Result: " + tool,
		"document twice":      "Result: " + twice,
	} {
		bodies := map[string]struct {
			format NativeFormat
			body   string
		}{
			"chat user": {0, serialized(t, map[string]any{"model": "m", "messages": []any{map[string]any{"role": "user", "content": text}}})},
			"chat tool arguments": {0, serialized(t, map[string]any{"model": "m", "messages": []any{map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{
				map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "f", "arguments": text}}}}}})},
			"messages tool result": {NativeMessages, serialized(t, map[string]any{"model": "m", "messages": []any{map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": text}}}}})},
			"responses output": {NativeResponses, serialized(t, map[string]any{"model": "m", "input": []any{map[string]any{"type": "function_call_output", "call_id": "c1", "output": text}}})},
		}
		for shape, b := range bodies {
			t.Run(name+"/"+shape, func(t *testing.T) {
				t.Parallel()
				f := serializedTextFilter(t)
				var out []byte
				var err error
				if b.format == 0 {
					out, err = f.AnonymizeJSON([]byte(b.body))
				} else {
					out, err = f.AnonymizeNative(b.format, []byte(b.body))
				}
				if err != nil {
					t.Fatal(err)
				}
				if !json.Valid(out) {
					t.Fatalf("invalid JSON: %s", out)
				}
				for _, v := range values {
					if strings.Contains(string(out), v) {
						t.Errorf("%q in %s", v, out)
					}
				}
				// Only the values are replaced.
				restored := string(out)
				for _, r := range f.Replacements() {
					restored = strings.ReplaceAll(restored, r.Pseudonym, r.Original)
				}
				if restored != b.body {
					t.Errorf("body changed outside the values:\n got %s\nwant %s", restored, b.body)
				}
			})
		}
	}
}

// TestDetect_EscapedText checks where a value in escaped text starts and ends
// and which value its pseudonym stands for.
func TestDetect_EscapedText(t *testing.T) {
	t.Parallel()
	const mail = "erika.beispiel@firma.example"
	pseudonymShape := regexp.MustCompile(`PII_[A-Z]{2}_[0-9a-f]{24}`)
	tests := []struct {
		name, in, want, value string
	}{
		{"newline", `Kontakt:\n` + mail, `Kontakt:\nP`, mail},
		{"two levels", `a\\n` + mail, `a\\nP`, mail},
		{"three levels", `a\\\\n` + mail, `a\\\\nP`, mail},
		{"unicode escape inside", `mail erika.beispiel\u0040firma.example ok`, `mail P ok`, mail},
		{"unicode escape first", `\u0065rika.beispiel@firma.example\u0020ok`, `P\u0020ok`, mail},
		{"lone surrogate before", `Result: {"v":"\ud800` + mail + `"}`, `Result: {"v":"\ud800P"}`, mail},
		{"lone low surrogate after", mail + `\udc00 ok`, `P\udc00 ok`, mail},
		{"invalid escape elsewhere", `\q:{"v":"\u0021` + mail + `"}`, `\q:{"v":"\u0021P"}`, mail},
		{"invalid escape before newline", `\q:{"v":"\n` + mail + `"}`, `\q:{"v":"\nP"}`, mail},
		{"literal backslashes", `C:\Users\thomas.mueller@firma.example\Desktop`, `C:\Users\P\Desktop`, "thomas.mueller@firma.example"},
		{"escaped name", `Herr J\u00fcrgen M\u00fcller`, `Herr P`, "Jürgen Müller"},
		{"surrogate pair and broken escapes", `\ud83d\ude00\n` + mail + ` \ud800 \x \u12`, `\ud83d\ude00\nP \ud800 \x \u12`, mail},
		{"far from the only escape", strings.Repeat("ohne Inhalt ", 200) + mail + strings.Repeat(" ohne Inhalt", 200) + `\\n`, strings.Repeat("ohne Inhalt ", 200) + "P" + strings.Repeat(" ohne Inhalt", 200) + `\\n`, mail},
		{"deep escape far into the text", strings.Repeat("ohne Inhalt ", 200) + `a\\n` + mail, strings.Repeat("ohne Inhalt ", 200) + `a\\nP`, mail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := serializedTextFilter(t)
			out, _, err := newDetectFunc(f.detectors, f.pseudonymFor)(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if got := pseudonymShape.ReplaceAllString(out, "P"); got != tt.want {
				t.Fatalf("got %s, want %s", got, tt.want)
			}
			reps := f.Replacements()
			if len(reps) != 1 || reps[0].Original != tt.value {
				t.Fatalf("replaced %+v, want %q", reps, tt.value)
			}
		})
	}
}

// TestDetect_TooDeeplyEscaped refuses text that stays escaped beyond the limit.
func TestDetect_TooDeeplyEscaped(t *testing.T) {
	t.Parallel()
	f := serializedTextFilter(t)
	detect := newDetectFunc(f.detectors, f.pseudonymFor)
	if _, _, err := detect(strings.Repeat(`\`, 1<<maxJSONNesting-1) + "n"); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	if _, _, err := detect(strings.Repeat(`\`, 1<<maxJSONNesting) + "n"); err == nil {
		t.Error("beyond the limit: want an error")
	}
}

// TestRestoreChat_Escaping restores originals that need escaping into each place
// a chat answer has for them.
func TestRestoreChat_Escaping(t *testing.T) {
	t.Parallel()
	const original = "Max \"Mad\"\tMustermann\n"
	f := newTestFilter(t)
	p, err := f.pseudonymFor("NAME", original)
	if err != nil {
		t.Fatal(err)
	}
	nested := serialized(t, map[string]string{"inner": serialized(t, map[string]string{"who": p})})
	body := serialized(t, map[string]any{"choices": []any{map[string]any{"message": map[string]any{
		"content":    "Hallo " + p,
		"structured": serialized(t, map[string]string{"who": p}),
		"tool_calls": []any{map[string]any{"function": map[string]any{"arguments": nested}}},
	}}}})

	var got struct {
		Choices []struct {
			Message struct {
				Content    string `json:"content"`
				Structured string `json:"structured"`
				ToolCalls  []struct {
					Function struct {
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(f.RestoreChat([]byte(body)), &got); err != nil {
		t.Fatal(err)
	}
	m := got.Choices[0].Message
	var structured, inner struct{ Who, Inner string }
	if m.Content != "Hallo "+original {
		t.Errorf("content = %q", m.Content)
	}
	if err := json.Unmarshal([]byte(m.Structured), &structured); err != nil || structured.Who != original {
		t.Errorf("structured output = %q (%v)", m.Structured, err)
	}
	if err := json.Unmarshal([]byte(m.ToolCalls[0].Function.Arguments), &inner); err != nil {
		t.Fatalf("arguments: %v", err)
	}
	if err := json.Unmarshal([]byte(inner.Inner), &structured); err != nil || structured.Who != original {
		t.Errorf("nested arguments = %q (%v)", inner.Inner, err)
	}

	unknown := `{"content": "PII_NM_4f2c9a1be07d35ac8b61e02d", "n":1.50}`
	if got := string(f.RestoreChat([]byte(unknown))); got != unknown {
		t.Errorf("unknown pseudonym: %s", got)
	}
}

// TestStreamRestorer_FieldsAndSplits feeds an answer with reasoning, content and
// tool arguments, cut at every byte of the pseudonym, and checks that the
// client gets the originals and every other field of the upstream.
func TestStreamRestorer_FieldsAndSplits(t *testing.T) {
	t.Parallel()
	const original = "Max \"Mad\"\tMustermann"
	f := newTestFilter(t)
	p, err := f.pseudonymFor("NAME", original)
	if err != nil {
		t.Fatal(err)
	}
	upper := p[:7] + strings.ToUpper(p[7:])
	chunk := func(delta any, finish any) string {
		return "data: " + serialized(t, map[string]any{
			"id": "up-1", "system_fingerprint": "fp_1", "object": "chat.completion.chunk",
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish, "logprobs": map[string]any{"content": []any{}}}},
		})
	}
	args := `{"who":"` + p + `"}`
	for cut := 1; cut < len(p); cut++ {
		lines := []string{
			chunk(map[string]any{"role": "assistant", "content": ""}, nil),
			chunk(map[string]any{"reasoning_content": "about " + p[:cut]}, nil),
			chunk(map[string]any{"reasoning_content": p[cut:] + " HTTP"}, nil),
			chunk(map[string]any{"content": "hi " + upper[:cut]}, nil),
			chunk(map[string]any{"content": upper[cut:] + " PII"}, nil),
			chunk(map[string]any{"content": "", "tool_calls": []any{map[string]any{"index": 0, "id": "c1", "type": "function", "function": map[string]any{"name": "send", "arguments": args[:8+cut]}}}}, nil),
			chunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "function": map[string]any{"arguments": args[8+cut:]}}}}, nil),
			chunk(map[string]any{}, "stop"),
			`data: {"id":"up-1","choices":[],"usage":{"prompt_tokens":5,"total_tokens":7,"extra":"` + p + `"}}`,
			"data: [DONE]",
		}
		r := NewStreamRestorer(f, "m")
		var out, content, reasoning, arguments strings.Builder
		terminal := false
		for _, line := range lines {
			for _, l := range []string{line, ""} {
				if terminal {
					continue
				}
				emitted, done, err := r.Push([]byte(l))
				if err != nil {
					t.Fatalf("cut %d: %v at %s", cut, err, line)
				}
				terminal = terminal || done
				for _, e := range emitted {
					payload, ok := strings.CutPrefix(string(e), "data: ")
					if !ok {
						continue
					}
					out.WriteString(payload + "\n")
					var c struct {
						ID      string `json:"id"`
						Choices []struct {
							Delta struct {
								Content   string `json:"content"`
								Reasoning string `json:"reasoning_content"`
								ToolCalls []struct {
									Function struct {
										Arguments string `json:"arguments"`
									} `json:"function"`
								} `json:"tool_calls"`
							} `json:"delta"`
						} `json:"choices"`
					}
					if payload == "[DONE]" {
						continue
					}
					if err := json.Unmarshal([]byte(payload), &c); err != nil || c.ID != "up-1" {
						t.Fatalf("cut %d: %v in %s", cut, err, payload)
					}
					for _, ch := range c.Choices {
						content.WriteString(ch.Delta.Content)
						reasoning.WriteString(ch.Delta.Reasoning)
						for _, tc := range ch.Delta.ToolCalls {
							arguments.WriteString(tc.Function.Arguments)
						}
					}
				}
			}
		}
		var parsed struct{ Who string }
		if !terminal || reasoning.String() != "about "+original+" HTTP" || content.String() != "hi "+original+" PII" {
			t.Fatalf("cut %d: terminal=%v reasoning=%q content=%q", cut, terminal, reasoning.String(), content.String())
		}
		if err := json.Unmarshal([]byte(arguments.String()), &parsed); err != nil || parsed.Who != original {
			t.Fatalf("cut %d: arguments = %q (%v)", cut, arguments.String(), err)
		}
		for _, want := range []string{`"system_fingerprint":"fp_1"`, `"logprobs":{"content":[]}`, `"total_tokens":7`, `"finish_reason":"stop"`} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("cut %d: %s missing in %s", cut, want, out.String())
			}
		}
		if strings.Contains(out.String(), "PII_") {
			t.Fatalf("cut %d: pseudonym in %s", cut, out.String())
		}
	}
}
