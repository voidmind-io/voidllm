package pii

import (
	"context"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
)

// Signed or unmodifiable text sees the unfiltered hit: the context rule and
// the stoplist only apply where the text can be rewritten.
func TestSignedTextIgnoresContextRuleAndStoplist(t *testing.T) {
	t.Parallel()
	opts := ModelOptions{Lexicon: contextLexicon(t), CommonWordMinScore: 0.9}
	tests := []struct {
		name, find, text string
	}{
		{"context rule", "Schneider", "der Schneider kam"},
		{"stoplist", "Sir", "Dear Sir or Madam"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := `{"model":"m","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"` + tc.text + `","signature":"s"}]}]}`
			m := &fakeModel{rules: []rule{{tc.find, "NAME", 0.99}}}
			f := modelEngine(t, m, opts).NewFilter("org")
			if _, err := f.AnonymizeNativeContext(context.Background(), NativeMessages, []byte(body)); err == nil {
				t.Error("SECURITY: a model hit in signed text was dropped by a rewrite-only rule")
			}
			// The same word in rewritable text is dropped by the rule.
			m2 := &fakeModel{rules: []rule{{tc.find, "NAME", 0.99}}}
			f2 := modelEngine(t, m2, opts).NewFilter("org")
			out, err := f2.AnonymizeJSONContext(context.Background(), chatJSON(t, tc.text))
			if err != nil || !strings.Contains(chatContents(t, out)[0], tc.find) {
				t.Errorf("rewritable text should keep the word unmasked: %v %v", out, err)
			}
		})
	}
}

// Object keys: only a direct model hit on the key rejects. A name propagated
// from other texts into a key does not.
func TestKeysGetNoPropagatedNames(t *testing.T) {
	t.Parallel()
	only := func(marker string) func(texts []string, out [][]ner.Span) [][]ner.Span {
		return func(texts []string, _ [][]ner.Span) [][]ner.Span {
			res := make([][]ner.Span, len(texts))
			for i, t := range texts {
				if strings.Contains(t, marker) {
					at := strings.Index(t, "Friedhelm Quast")
					res[i] = []ner.Span{{Start: at, End: at + len("Friedhelm Quast"), Type: "NAME", Score: 0.95}}
				}
			}
			return res
		}
	}
	body := `{"model":"m","messages":[{"role":"user","content":"Ich heisse Friedhelm Quast."}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"Friedhelm Quast":{"type":"string"}}}}}]}`
	m := &fakeModel{mutate: only("Ich heisse")}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	if _, err := f.AnonymizeJSONContext(context.Background(), []byte(body)); err != nil {
		t.Errorf("a propagated name rejected a schema key: %v", err)
	}
	// A direct hit on the key itself rejects.
	m2 := &fakeModel{mutate: only("properties-key-marker")}
	m2.mutate = func(texts []string, _ [][]ner.Span) [][]ner.Span {
		res := make([][]ner.Span, len(texts))
		for i, t := range texts {
			if t == "Friedhelm Quast" {
				res[i] = []ner.Span{{Start: 0, End: len(t), Type: "NAME", Score: 0.95}}
			}
		}
		return res
	}
	f2 := modelEngine(t, m2, ModelOptions{}).NewFilter("org")
	if _, err := f2.AnonymizeJSONContext(context.Background(), []byte(body)); err == nil {
		t.Error("SECURITY: a key the model reports as a name was forwarded")
	}
	// The same for a native tool payload key.
	nativeBody := `{"model":"m","messages":[{"role":"user","content":"Ich heisse Friedhelm Quast."},{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"x","input":{"Friedhelm Quast":"v"}}]}]}`
	f3 := modelEngine(t, &fakeModel{mutate: only("Ich heisse")}, ModelOptions{}).NewFilter("org")
	if _, err := f3.AnonymizeNativeContext(context.Background(), NativeMessages, []byte(nativeBody)); err != nil {
		t.Errorf("a propagated name rejected a native key: %v", err)
	}
}

func TestLocationKeyRejects(t *testing.T) {
	t.Parallel()
	m := &fakeModel{rules: []rule{{"Berlin", "LOCATION", 0.95}}}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"Berlin":{"type":"string"}}}}}]}`
	if _, err := f.AnonymizeJSONContext(context.Background(), []byte(body)); err == nil {
		t.Error("a key that looks like a place was forwarded")
	}
}

// Chat objects: every remaining string member and every key is scanned.
func TestChatHandledObjectsScanEveryMember(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"function member":        `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}","note":"%s"}}]}]}`,
		"function key":           `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}","%s":"x"}}]}]}`,
		"custom key":             `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"custom","custom":{"name":"n","input":"i","%s":"x"}}]}]}`,
		"tool call key":          `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"},"%s":"x"}]}]}`,
		"message key":            `{"model":"m","messages":[{"role":"user","content":"hi","%s":"x"}]}`,
		"message member":         `{"model":"m","messages":[{"role":"user","content":"hi","note":"%s"}]}`,
		"legacy function member": `{"model":"m","messages":[{"role":"assistant","content":null,"function_call":{"name":"f","arguments":"{}","note":"%s"}}]}`,
		"legacy function key":    `{"model":"m","messages":[{"role":"assistant","content":null,"function_call":{"name":"f","arguments":"{}","%s":"x"}}]}`,
		"text part member":       `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi","note":"%s"}]}]}`,
		"text part key":          `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi","%s":"x"}]}]}`,
	}
	for name, tpl := range cases {
		t.Run(name+" rules", func(t *testing.T) {
			t.Parallel()
			body := strings.ReplaceAll(tpl, "%s", "patient@example.com")
			out, err := newTestFilter(t).AnonymizeJSON([]byte(body))
			if err == nil && strings.Contains(string(out), "patient@example.com") {
				t.Errorf("SECURITY: the email survived: %s", out)
			}
		})
		t.Run(name+" model", func(t *testing.T) {
			t.Parallel()
			m := &fakeModel{rules: []rule{{"Frieda Quast", "NAME", 0.95}}}
			body := strings.ReplaceAll(tpl, "%s", "Frieda Quast")
			out, err := anonWithModel(t, m, body)
			if err == nil && strings.Contains(out, "Quast") {
				t.Errorf("SECURITY: the name survived: %s", out)
			}
		})
	}
}
