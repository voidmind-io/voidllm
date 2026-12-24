package pii_test

// Round trip property tests: an answer that repeats the pseudonyms gives the
// client the original values, escaped as the place requires, buffered and
// streamed, for chat, Messages and Responses.

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii"
)

// awkwardValues need escaping or span several bytes per character.
var awkwardValues = []string{
	`Verbund "Blauhecht" Nord`,
	`Ablage QZX\VRM`,
	"Grünspechtkammer Süd",
	"Zeile Eins\nZeile Zwei",
	"Spalte Alpha\tWert",
	"Haus 😀 Quellmann",
	`Konto "A\B"` + "\r\nOst",
	"DE89\t3704\t0044\t0532\t0130\t00",
}

const unissued = "PII_NM_0123456789abcdef01234567"

// restoreFixture is a filter that has issued a pseudonym for every value.
type restoreFixture struct {
	filter *pii.Filter
	pseudo []string
}

func newRestoreFixture(t *testing.T) restoreFixture {
	t.Helper()
	rules, err := pii.NewRulesDetector(pii.RulesOptions{Checksums: true})
	if err != nil {
		t.Fatal(err)
	}
	terms, err := pii.NewGazetteerDetector(
		[]pii.Gazetteer{{Name: "own", Type: "CUSTOM", Terms: awkwardValues[:len(awkwardValues)-1]}},
		pii.GazetteerOptions{CaseInsensitive: true, FullyCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	engine := pii.NewEngine([]byte("restore-test-secret-32-bytes-000"), []pii.Detector{rules, terms})
	f := restoreFixture{filter: engine.NewFilter("o1")}
	for _, v := range awkwardValues {
		out, err := f.filter.AnonymizeJSON([]byte(mustJSON(t, object{"model": "m", "messages": []any{object{"role": "user", "content": v}}})))
		if err != nil {
			t.Fatalf("anonymize %q: %v", v, err)
		}
		var sent struct {
			Messages []struct{ Content string }
		}
		if err := json.Unmarshal(out, &sent); err != nil {
			t.Fatal(err)
		}
		p := sent.Messages[0].Content
		if len(p) != 31 || !strings.HasPrefix(p, "PII_") {
			t.Fatalf("value %q was sent as %q", v, p)
		}
		f.pseudo = append(f.pseudo, p)
	}
	return f
}

type object = map[string]any

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// answer is what a model writes and what the client has to read.
type answer struct{ model, client string }

// textAnswer repeats value i in prose.
func (f restoreFixture) textAnswer(i int, tail string) answer {
	return answer{
		model:  "Ü " + f.pseudo[i] + " (" + unissued + ") " + tail,
		client: "Ü " + awkwardValues[i] + " (" + unissued + ") " + tail,
	}
}

// argsAnswer repeats values i and j in JSON text; wantArgs checks it.
func (f restoreFixture) argsAnswer(t *testing.T, i, j int) answer {
	t.Helper()
	return answer{
		model:  mustJSON(t, object{"a": f.pseudo[i], "b": []any{"x " + f.pseudo[j] + " y", 3}}),
		client: mustJSON(t, object{"a": awkwardValues[i], "b": []any{"x " + awkwardValues[j] + " y", 3}}),
	}
}

func sameJSON(t *testing.T, got, want string) error {
	t.Helper()
	var a, b any
	if err := json.Unmarshal([]byte(got), &a); err != nil {
		return fmt.Errorf("not JSON: %w: %q", err, got)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatal(err)
	}
	if mustJSON(t, a) != mustJSON(t, b) {
		return fmt.Errorf("got %q, want %q", got, want)
	}
	return nil
}

// at walks a decoded JSON document along object keys and array indexes.
func at(v any, path ...any) any {
	for _, step := range path {
		switch s := step.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[s]
		case int:
			a, _ := v.([]any)
			if s >= len(a) {
				return nil
			}
			v = a[s]
		}
	}
	return v
}

func decode(t *testing.T, b []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("not valid JSON: %v: %s", err, b)
	}
	return v
}

func checkText(t *testing.T, label string, got any, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %q, want %q", label, got, want)
	}
}

func checkArgs(t *testing.T, label string, got any, want string) {
	t.Helper()
	s, _ := got.(string)
	if err := sameJSON(t, s, want); err != nil {
		t.Errorf("%s: %v", label, err)
	}
}

func TestRestoreBuffered_Property(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t)

	for i := range awkwardValues {
		t.Run(fmt.Sprintf("value %d", i), func(t *testing.T) {
			j := (i + 3) % len(awkwardValues)
			text := f.textAnswer(i, "PI")
			args := f.argsAnswer(t, i, j)

			chat := f.filter.RestoreChat([]byte(mustJSON(t, object{"id": "c", "choices": []any{
				object{"index": 0, "message": object{"role": "assistant", "content": text.model,
					"tool_calls":    []any{object{"id": "c1", "type": "function", "function": object{"name": "f", "arguments": args.model}}},
					"function_call": object{"name": "f", "arguments": args.model}}},
				object{"index": 1, "message": object{"role": "assistant", "content": args.model}},
				object{"index": 2, "text": text.model},
			}})))
			doc := decode(t, chat)
			checkText(t, "chat content", at(doc, "choices", 0, "message", "content"), text.client)
			checkArgs(t, "chat arguments", at(doc, "choices", 0, "message", "tool_calls", 0, "function", "arguments"), args.client)
			checkArgs(t, "chat function_call", at(doc, "choices", 0, "message", "function_call", "arguments"), args.client)
			checkArgs(t, "chat structured content", at(doc, "choices", 1, "message", "content"), args.client)
			checkText(t, "completion text", at(doc, "choices", 2, "text"), text.client)

			input := decode(t, []byte(args.model))
			out, err := f.filter.RestoreNative([]byte(mustJSON(t, object{"type": "message", "content": []any{
				object{"type": "text", "text": text.model},
				object{"type": "tool_use", "id": "t1", "name": "f", "input": input},
			}})))
			if err != nil {
				t.Fatal(err)
			}
			doc = decode(t, out)
			checkText(t, "messages text", at(doc, "content", 0, "text"), text.client)
			checkArgs(t, "messages input", mustJSON(t, at(doc, "content", 1, "input")), args.client)

			out, err = f.filter.RestoreNative([]byte(mustJSON(t, object{"object": "response", "output": []any{
				object{"type": "message", "content": []any{object{"type": "output_text", "text": text.model}}},
				object{"type": "function_call", "name": "f", "arguments": args.model},
				object{"type": "custom_tool_call", "name": "f", "input": args.model},
				object{"type": "custom_tool_call", "name": "f", "input": text.model},
			}})))
			if err != nil {
				t.Fatal(err)
			}
			doc = decode(t, out)
			checkText(t, "responses text", at(doc, "output", 0, "content", 0, "text"), text.client)
			checkArgs(t, "responses arguments", at(doc, "output", 1, "arguments"), args.client)
			checkArgs(t, "responses custom JSON input", at(doc, "output", 2, "input"), args.client)
			checkText(t, "responses custom text input", at(doc, "output", 3, "input"), text.client)
		})
	}
}

// TestRestoreStream_EscapedPseudonym has the model write a character of the
// pseudonym as an escape in tool arguments, cut at every byte.
func TestRestoreStream_EscapedPseudonym(t *testing.T) {
	t.Parallel()
	for _, c := range streamCases() {
		if !strings.Contains(c.name, "arguments") && !strings.Contains(c.name, "tool input") {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newRestoreFixture(t)
			want := f.argsAnswer(t, 0, 1)
			want.model = strings.Replace(want.model, "PII_", `P\u0049I\u005f`, 2)
			for cut := 1; cut < len(want.model); cut++ {
				if err := checkStream(t, f, c, want, []string{want.model[:cut], want.model[cut:]}); err != nil {
					t.Fatalf("cut at %d of %q: %v", cut, want.model, err)
				}
			}
		})
	}
}

// pusher is the common interface of the two stream restorers.
type pusher interface {
	Push(line []byte) ([][]byte, bool, error)
}

// run feeds the events through r and returns the data payloads it emitted.
func run(t *testing.T, r pusher, events []string) ([]any, error) {
	t.Helper()
	var out []any
	for _, e := range events {
		for _, line := range [][]byte{[]byte("data: " + e), {}} {
			lines, terminal, err := r.Push(line)
			if err != nil {
				return out, fmt.Errorf("at %s: %w", e, err)
			}
			for _, l := range lines {
				if data, ok := strings.CutPrefix(string(l), "data: "); ok && data != "[DONE]" {
					out = append(out, decode(t, []byte(data)))
				}
			}
			if terminal {
				return out, nil
			}
		}
	}
	return out, nil
}

func joined(events []any, path ...any) string {
	var b strings.Builder
	for _, e := range events {
		if s, ok := at(e, path...).(string); ok {
			b.WriteString(s)
		}
	}
	return b.String()
}

// streamCase builds the events of one stream from the fragments of its two
// fields and checks what the client assembled.
type streamCase struct {
	name   string
	args   bool // the first field is JSON text
	new    func(f *pii.Filter) pusher
	events func(t *testing.T, frags []string) []string
	got    func(t *testing.T, events []any) string
}

func chatStream(f *pii.Filter) pusher { return pii.NewStreamRestorer(f, "m") }

func nativeStream(format pii.NativeFormat) func(*pii.Filter) pusher {
	return func(f *pii.Filter) pusher { return pii.NewNativeStreamRestorer(f, format) }
}

func chatChunk(t *testing.T, delta object, finish any) string {
	t.Helper()
	return mustJSON(t, object{"id": "c", "object": "chat.completion.chunk", "choices": []any{object{"index": 0, "delta": delta, "finish_reason": finish}}})
}

func streamCases() []streamCase {
	chatText := func(t *testing.T, frags []string) []string {
		out := []string{chatChunk(t, object{"role": "assistant", "content": ""}, nil)}
		for _, f := range frags {
			out = append(out, chatChunk(t, object{"content": f}, nil))
		}
		return append(out, chatChunk(t, object{}, "stop"), "[DONE]")
	}
	chatContent := func(_ *testing.T, ev []any) string { return joined(ev, "choices", 0, "delta", "content") }
	blocks := func(blockType, deltaType, field string) func(t *testing.T, frags []string) []string {
		return func(t *testing.T, frags []string) []string {
			block := object{"type": blockType, "text": ""}
			if blockType == "tool_use" {
				block = object{"type": blockType, "id": "t1", "name": "f", "input": object{}}
			}
			out := []string{
				mustJSON(t, object{"type": "message_start", "message": object{"id": "m", "content": []any{}}}),
				mustJSON(t, object{"type": "content_block_start", "index": 0, "content_block": block}),
			}
			for _, f := range frags {
				out = append(out, mustJSON(t, object{"type": "content_block_delta", "index": 0, "delta": object{"type": deltaType, field: f}}))
			}
			return append(out,
				mustJSON(t, object{"type": "content_block_stop", "index": 0}),
				mustJSON(t, object{"type": "message_stop"}))
		}
	}
	// responses builds delta events followed by the closing events, which
	// repeat the whole text.
	responses := func(delta, done, field string, content bool) func(t *testing.T, frags []string) []string {
		return func(t *testing.T, frags []string) []string {
			var out []string
			event := func(typ, key, value string) string {
				o := object{"type": typ, "output_index": 0, "item_id": "i", key: value}
				if content {
					o["content_index"] = 0
				}
				return mustJSON(t, o)
			}
			for _, f := range frags {
				out = append(out, event(delta, "delta", f))
			}
			return append(out, event(done, field, strings.Join(frags, "")),
				mustJSON(t, object{"type": "response.completed", "response": object{"id": "r"}}))
		}
	}
	responsesGot := func(delta, done, field string) func(t *testing.T, events []any) string {
		return func(t *testing.T, events []any) string {
			var text, whole string
			for _, e := range events {
				switch at(e, "type") {
				case delta:
					s, _ := at(e, "delta").(string)
					text += s
				case done:
					whole, _ = at(e, field).(string)
				}
			}
			if whole != text {
				t.Errorf("%s holds %q, the deltas %q", done, whole, text)
			}
			return text
		}
	}
	return []streamCase{
		{name: "chat content", new: chatStream, events: chatText, got: chatContent},
		{name: "chat structured content", args: true, new: chatStream, events: chatText, got: chatContent},
		{name: "chat tool arguments", args: true, new: chatStream,
			events: func(t *testing.T, frags []string) []string {
				call := func(o object) object { return object{"tool_calls": []any{o}} }
				out := []string{chatChunk(t, call(object{"index": 0, "id": "c1", "type": "function", "function": object{"name": "f", "arguments": ""}}), nil)}
				for _, f := range frags {
					out = append(out, chatChunk(t, call(object{"index": 0, "function": object{"arguments": f}}), nil))
				}
				return append(out, chatChunk(t, object{}, "tool_calls"), "[DONE]")
			},
			got: func(_ *testing.T, ev []any) string {
				return joined(ev, "choices", 0, "delta", "tool_calls", 0, "function", "arguments")
			}},
		{name: "messages text", new: nativeStream(pii.NativeMessages), events: blocks("text", "text_delta", "text"),
			got: func(_ *testing.T, ev []any) string { return joined(ev, "delta", "text") }},
		{name: "messages tool input", args: true, new: nativeStream(pii.NativeMessages), events: blocks("tool_use", "input_json_delta", "partial_json"),
			got: func(_ *testing.T, ev []any) string { return joined(ev, "delta", "partial_json") }},
		{name: "responses text", new: nativeStream(pii.NativeResponses),
			events: responses("response.output_text.delta", "response.output_text.done", "text", true),
			got:    responsesGot("response.output_text.delta", "response.output_text.done", "text")},
		{name: "responses arguments", args: true, new: nativeStream(pii.NativeResponses),
			events: responses("response.function_call_arguments.delta", "response.function_call_arguments.done", "arguments", false),
			got:    responsesGot("response.function_call_arguments.delta", "response.function_call_arguments.done", "arguments")},
		{name: "responses custom input", args: true, new: nativeStream(pii.NativeResponses),
			events: responses("response.custom_tool_call_input.delta", "response.custom_tool_call_input.done", "input", false),
			got:    responsesGot("response.custom_tool_call_input.delta", "response.custom_tool_call_input.done", "input")},
	}
}

// checkStream runs one fragmentation and returns why it failed.
func checkStream(t *testing.T, f restoreFixture, c streamCase, want answer, frags []string) error {
	t.Helper()
	events, err := run(t, c.new(f.filter), c.events(t, frags))
	if err != nil {
		return err
	}
	got := c.got(t, events)
	if c.args {
		return sameJSON(t, got, want.client)
	}
	if got != want.client {
		return fmt.Errorf("got %q, want %q", got, want.client)
	}
	return nil
}

// TestRestoreStream_EveryCut cuts a short answer at every byte that starts a
// character, and into single characters.
func TestRestoreStream_EveryCut(t *testing.T) {
	t.Parallel()

	for _, c := range streamCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// A filter belongs to one request and is not safe for
			// concurrent use.
			f := newRestoreFixture(t)
			// Two values per stream case keep the run short; the buffered
			// test covers every value.
			for n := range 2 {
				i := (n*3 + len(c.name)) % len(awkwardValues)
				want := f.textAnswer(i, "PII")
				if c.args {
					want = f.argsAnswer(t, i, (i+1)%len(awkwardValues))
				}
				var single []string
				for _, r := range want.model {
					single = append(single, string(r))
				}
				if err := checkStream(t, f, c, want, single); err != nil {
					t.Fatalf("value %d, one character per event: %v", i, err)
				}
				for cut := range want.model {
					if cut == 0 {
						continue
					}
					if err := checkStream(t, f, c, want, []string{want.model[:cut], want.model[cut:]}); err != nil {
						t.Fatalf("value %d, cut at %d of %q: %v", i, cut, want.model, err)
					}
				}
			}
		})
	}
}

// TestRestoreStream_RandomCuts cuts longer answers at random places.
// PII_PROPERTY_ROUNDS and PII_PROPERTY_SEED choose a larger or another run.
func TestRestoreStream_RandomCuts(t *testing.T) {
	t.Parallel()
	rounds := envInt(t, "PII_PROPERTY_ROUNDS", 12)
	seed := uint64(envInt(t, "PII_PROPERTY_SEED", 20261224))

	for n, c := range streamCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newRestoreFixture(t)
			r := rand.New(rand.NewPCG(seed, uint64(n)))
			for round := range rounds {
				var want answer
				if c.args {
					var model, client []any
					for range 2 + r.IntN(6) {
						a := f.argsAnswer(t, r.IntN(len(awkwardValues)), r.IntN(len(awkwardValues)))
						model = append(model, json.RawMessage(a.model))
						client = append(client, json.RawMessage(a.client))
					}
					want = answer{mustJSON(t, object{"l": model}), mustJSON(t, object{"l": client})}
				} else {
					for range 2 + r.IntN(6) {
						a := f.textAnswer(r.IntN(len(awkwardValues)), []string{"", "P", "PI ", "\n", "{", `"`, `\`, "PII_x"}[r.IntN(8)])
						want.model += a.model
						want.client += a.client
					}
				}
				runes := []rune(want.model)
				var frags []string
				for from := 0; from < len(runes); {
					to := min(len(runes), from+1+r.IntN(1+r.IntN(40)))
					frags = append(frags, string(runes[from:to]))
					from = to
				}
				if err := checkStream(t, f, c, want, frags); err != nil {
					t.Fatalf("seed=%d round=%d: %v\nfragments %q", seed, round, err, frags)
				}
			}
		})
	}
}

func envInt(t *testing.T, name string, def int) int {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return n
}
