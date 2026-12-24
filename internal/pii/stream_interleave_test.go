package pii

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// assembled is what a client builds from a chat stream.
type assembled struct {
	fields map[string]*strings.Builder
	finish map[int]string
	done   bool
	bytes  int
}

func (a *assembled) add(choice int, field, text string) {
	key := fmt.Sprintf("%d %s", choice, field)
	if a.fields[key] == nil {
		a.fields[key] = &strings.Builder{}
	}
	a.fields[key].WriteString(text)
}

func (a *assembled) text(choice int, field string) string {
	if b := a.fields[fmt.Sprintf("%d %s", choice, field)]; b != nil {
		return b.String()
	}
	return ""
}

// assemble pushes the data payloads through a restorer, followed by [DONE].
func assemble(t *testing.T, f *Filter, payloads []string) *assembled {
	t.Helper()
	r := NewStreamRestorer(f, "m")
	a := &assembled{fields: map[string]*strings.Builder{}, finish: map[int]string{}}
	for _, payload := range append(payloads, "[DONE]") {
		lines := []string{"data: " + payload, ""}
		if payload == "[DONE]" {
			lines = lines[:1]
		}
		for _, line := range lines {
			out, done, err := r.Push([]byte(line))
			if err != nil {
				t.Fatalf("push %s: %v", line, err)
			}
			a.done = a.done || done
			for _, e := range out {
				a.bytes += len(e)
				data, ok := strings.CutPrefix(string(e), "data: ")
				if !ok || data == "[DONE]" {
					continue
				}
				type args struct {
					Arguments string `json:"arguments"`
				}
				var c struct {
					Choices []struct {
						Index  int     `json:"index"`
						Finish *string `json:"finish_reason"`
						Text   string  `json:"text"`
						Delta  struct {
							Reasoning        string `json:"reasoning"`
							ReasoningContent string `json:"reasoning_content"`
							Content          any    `json:"content"`
							Refusal          string `json:"refusal"`
							FunctionCall     *args  `json:"function_call"`
							ToolCalls        []struct {
								Index    int   `json:"index"`
								Function *args `json:"function"`
								Custom   *struct {
									Input string `json:"input"`
								} `json:"custom"`
							} `json:"tool_calls"`
						} `json:"delta"`
					} `json:"choices"`
				}
				if err := json.Unmarshal([]byte(data), &c); err != nil {
					t.Fatalf("event is not JSON: %v: %s", err, data)
				}
				for _, ch := range c.Choices {
					d := ch.Delta
					content, _ := d.Content.(string)
					a.add(ch.Index, "reasoning", d.Reasoning)
					a.add(ch.Index, "reasoning_content", d.ReasoningContent)
					a.add(ch.Index, "content", content)
					a.add(ch.Index, "refusal", d.Refusal)
					a.add(ch.Index, "text", ch.Text)
					if d.FunctionCall != nil {
						a.add(ch.Index, "function_call", d.FunctionCall.Arguments)
					}
					for _, tc := range d.ToolCalls {
						if tc.Function != nil {
							a.add(ch.Index, fmt.Sprint("tool", tc.Index), tc.Function.Arguments)
						}
						if tc.Custom != nil {
							a.add(ch.Index, fmt.Sprint("custom", tc.Index), tc.Custom.Input)
						}
					}
					if ch.Finish != nil {
						a.finish[ch.Index] = *ch.Finish
					}
				}
			}
		}
	}
	return a
}

func chunkOf(t *testing.T, choice int, delta map[string]any, finish any) string {
	t.Helper()
	return serialized(t, map[string]any{"id": "up", "choices": []any{map[string]any{"index": choice, "delta": delta, "finish_reason": finish}}})
}

func callPiece(index int, kind, id, piece string) map[string]any {
	member := "arguments"
	if kind == "custom" {
		member = "input"
	}
	body := map[string]any{member: piece}
	call := map[string]any{"index": index, kind: body}
	if id != "" {
		call["id"], call["type"], body["name"] = id, kind, "f"
	}
	return map[string]any{"tool_calls": []any{call}}
}

// TestStreamRestorer_Interleaved cuts a pseudonym at every byte in every held
// field while other fields, tool calls and choices stream in between.
func TestStreamRestorer_Interleaved(t *testing.T) {
	t.Parallel()
	const original = "Max \"M\" Muster"
	f := newTestFilter(t)
	p, err := f.pseudonymFor("NAME", original)
	if err != nil {
		t.Fatal(err)
	}
	quoted := serialized(t, original)
	quoted = quoted[1 : len(quoted)-1]

	for cut := 1; cut < len(p); cut++ {
		head, tail := p[:cut], p[cut:]
		args := func(s string) string { return `{"w":"` + s }
		a := assemble(t, f, []string{
			chunkOf(t, 0, map[string]any{"reasoning_content": head, "reasoning": head}, nil),
			chunkOf(t, 1, map[string]any{"refusal": head}, nil),
			chunkOf(t, 0, map[string]any{"content": head}, nil),
			chunkOf(t, 0, callPiece(0, "function", "a", args(head)), nil),
			chunkOf(t, 0, callPiece(1, "custom", "b", head), nil),
			chunkOf(t, 0, callPiece(2, "function", "c", args(head)), nil),
			chunkOf(t, 2, map[string]any{"function_call": map[string]any{"name": "f", "arguments": args(head)}}, nil),
			chunkOf(t, 0, callPiece(2, "function", "", tail+`"}`), nil),
			chunkOf(t, 0, callPiece(1, "custom", "", tail), nil),
			chunkOf(t, 0, map[string]any{"content": tail}, nil),
			chunkOf(t, 2, map[string]any{"function_call": map[string]any{"arguments": tail + `"}`}}, nil),
			chunkOf(t, 1, map[string]any{"refusal": tail}, nil),
			chunkOf(t, 0, callPiece(0, "function", "", tail+`"}`), nil),
			chunkOf(t, 0, map[string]any{"reasoning": tail}, nil),
			chunkOf(t, 0, map[string]any{"reasoning_content": tail + " P"}, nil),
			chunkOf(t, 0, map[string]any{}, "tool_calls"),
			chunkOf(t, 1, map[string]any{}, "stop"),
			chunkOf(t, 2, map[string]any{}, "function_call"),
		})
		restoredArgs := `{"w":"` + quoted + `"}`
		for _, want := range []struct {
			choice      int
			field, text string
		}{
			{0, "reasoning", original},
			{0, "reasoning_content", original + " P"},
			{0, "content", original},
			{0, "tool0", restoredArgs},
			{0, "custom1", original},
			{0, "tool2", restoredArgs},
			{1, "refusal", original},
			{2, "function_call", restoredArgs},
		} {
			if got := a.text(want.choice, want.field); got != want.text {
				t.Fatalf("cut %d: choice %d %s = %q, want %q", cut, want.choice, want.field, got, want.text)
			}
		}
		if !a.done || a.finish[0] != "tool_calls" || a.finish[1] != "stop" || a.finish[2] != "function_call" {
			t.Fatalf("cut %d: done=%v finish=%v", cut, a.done, a.finish)
		}
	}
}

// TestStreamRestorer_AcceptedShapes passes every stream shape completely,
// including the finish event and [DONE].
func TestStreamRestorer_AcceptedShapes(t *testing.T) {
	t.Parallel()
	const foreign = "PII_NM_0123456789ABCDEF01234567"
	tests := []struct {
		name   string
		deltas []map[string]any
		finish string
	}{
		{"empty tool_calls next to content", []map[string]any{{"content": "hi", "tool_calls": []any{}}}, "stop"},
		{"null tool_calls and function_call", []map[string]any{{"content": "hi", "tool_calls": nil, "function_call": nil}}, "stop"},
		{"custom tool call", []map[string]any{callPiece(0, "custom", "a", "free text")}, "tool_calls"},
		{"legacy function call", []map[string]any{{"function_call": map[string]any{"name": "f", "arguments": "{}"}}}, "function_call"},
		{"content as array", []map[string]any{{"content": []any{map[string]any{"type": "thinking", "text": "x"}}}}, "stop"},
		{"content null", []map[string]any{{"content": nil}}, "stop"},
		{"tool_calls finish without a call", []map[string]any{{"content": "hi"}}, "tool_calls"},
		{"content between tool calls", []map[string]any{callPiece(0, "function", "a", `{"a":`), {"content": "hi"}, callPiece(0, "function", "", `1}`)}, "tool_calls"},
		{"unissued pseudonym in id and name", []map[string]any{{"tool_calls": []any{map[string]any{"index": 0, "id": foreign, "type": "function", "function": map[string]any{"name": foreign, "arguments": "{}"}}}}}, "tool_calls"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newTestFilter(t)
			if _, err := f.pseudonymFor("NAME", "Max Muster"); err != nil {
				t.Fatal(err)
			}
			var payloads []string
			for _, d := range tt.deltas {
				payloads = append(payloads, chunkOf(t, 0, d, nil))
			}
			payloads = append(payloads, chunkOf(t, 0, map[string]any{}, tt.finish))
			if a := assemble(t, f, payloads); !a.done || a.finish[0] != tt.finish {
				t.Errorf("done=%v finish=%q", a.done, a.finish[0])
			}
		})
	}
}

// TestStreamRestorer_OutputProportional adds no more than a small multiple of
// its input, whatever the number of fields, choices and envelope sizes.
func TestStreamRestorer_OutputProportional(t *testing.T) {
	t.Parallel()
	f := newTestFilter(t)
	if _, err := f.pseudonymFor("NAME", "Max Muster"); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("a", 100_000)

	fields := map[string]any{"content": "P", "reasoning": "P"}
	for i := range 256 {
		fields[fmt.Sprint("x", i)] = "P"
	}
	var choices []any
	for i := range maxStreamChoices {
		choices = append(choices, map[string]any{"index": i, "delta": map[string]any{"content": "P"}})
	}
	for name, payload := range map[string]string{
		"many fields":           serialized(t, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": fields}}, "ext": big}),
		"many choices long id":  serialized(t, map[string]any{"id": big, "system_fingerprint": big, "choices": choices}),
		"many choices long ext": serialized(t, map[string]any{"ext": big, "choices": choices}),
	} {
		a := assemble(t, f, []string{payload})
		if limit := 2*len(payload) + 64*1024; a.bytes > limit {
			t.Errorf("%s: %d bytes in, %d out", name, len(payload), a.bytes)
		}
	}
}

// TestRestoreChat_BraceText restores text that starts like JSON and is none as
// plain text, and cut-off tool arguments with escaping.
func TestRestoreChat_BraceText(t *testing.T) {
	t.Parallel()
	const original = `Max "M" Muster`
	f := newTestFilter(t)
	p, err := f.pseudonymFor("NAME", original)
	if err != nil {
		t.Fatal(err)
	}
	body := serialized(t, map[string]any{"content": "{not json " + p, "arguments": `{"w":"` + p})
	var got struct{ Content, Arguments string }
	if err := json.Unmarshal(f.RestoreChat([]byte(body)), &got); err != nil {
		t.Fatal(err)
	}
	if got.Content != "{not json "+original || got.Arguments != `{"w":"Max \"M\" Muster` {
		t.Errorf("content = %q, arguments = %q", got.Content, got.Arguments)
	}
}

// TestStreamRestorer_ToolCallVariants streams tool calls as some providers send
// them and restores their arguments.
func TestStreamRestorer_ToolCallVariants(t *testing.T) {
	t.Parallel()
	const original = "Max Muster"
	f := newTestFilter(t)
	p, err := f.pseudonymFor("NAME", original)
	if err != nil {
		t.Fatal(err)
	}
	call := func(member map[string]any) map[string]any {
		member["index"] = 0
		return map[string]any{"tool_calls": []any{member}}
	}
	a := assemble(t, f, []string{
		chunkOf(t, 0, map[string]any{"content": "hi ", "tool_calls": []any{map[string]any{
			"index": 0, "id": "functions.send:0", "function": map[string]any{"name": "send", "arguments": p[:9]}}}}, nil),
		chunkOf(t, 0, call(map[string]any{"id": "", "function": map[string]any{"name": "", "arguments": p[9:]}}), nil),
		chunkOf(t, 0, map[string]any{}, "tool_calls"),
	})
	if a.text(0, "content") != "hi " || a.text(0, "tool0") != original || a.finish[0] != "tool_calls" || !a.done {
		t.Errorf("content = %q, arguments = %q, finish = %q", a.text(0, "content"), a.text(0, "tool0"), a.finish[0])
	}
}
