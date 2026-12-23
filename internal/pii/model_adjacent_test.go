package pii

// model_adjacent_test.go covers the second pass of the common word filter: a
// surname that is also an ordinary word counts when a kept name stands next to
// it. Yorinde is in no word list, Kaltwasser, Hunger and Vogel are family names
// that are also ordinary words.

import (
	"context"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
)

// adjacentEngine returns an engine with the real word lists and a model that
// reports rules.
func adjacentEngine(t *testing.T, never []string, rules ...rule) *Engine {
	t.Helper()
	lex, err := NewCommonWordLexicon()
	if err != nil {
		t.Fatalf("NewCommonWordLexicon: %v", err)
	}
	mask, err := NewNeverMask(never)
	if err != nil {
		t.Fatalf("NewNeverMask: %v", err)
	}
	return modelEngine(t, &fakeModel{rules: rules}, ModelOptions{Lexicon: lex, CommonWordMinScore: 0.9, NeverMask: mask})
}

func TestModel_AdjacentName(t *testing.T) {
	t.Parallel()
	first := rule{"Yorinde", "NAME", 0.95}
	sur := func(score float64) rule { return rule{"Kaltwasser", "NAME", score} }
	tests := []struct {
		name     string
		text     string
		never    []string
		minScore float64
		rules    []rule
		// masked and clear list the words that must and must not be replaced.
		masked, clear []string
	}{
		{name: "surname after, score 0.51", text: "Gestern rief Yorinde Kaltwasser an.", rules: []rule{first, sur(0.51)}, masked: []string{"Yorinde", "Kaltwasser"}},
		{name: "surname after, score 0.75", text: "Gestern rief Yorinde Kaltwasser an.", rules: []rule{first, sur(0.75)}, masked: []string{"Yorinde", "Kaltwasser"}},
		{name: "surname before", text: "Liste: Kaltwasser Yorinde, anwesend.", rules: []rule{first, sur(0.6)}, masked: []string{"Yorinde", "Kaltwasser"}},
		{name: "alone", text: "Das Kaltwasser läuft.", rules: []rule{sur(0.75)}, clear: []string{"Kaltwasser"}},
		{name: "comma", text: "Danke Yorinde, Kaltwasser folgt.", rules: []rule{first, sur(0.75)}, masked: []string{"Yorinde"}, clear: []string{"Kaltwasser"}},
		{name: "line break", text: "Von Yorinde\nKaltwasser folgt.", rules: []rule{first, sur(0.75)}, masked: []string{"Yorinde"}, clear: []string{"Kaltwasser"}},
		{name: "two spaces", text: "Von Yorinde  Kaltwasser.", rules: []rule{first, sur(0.75)}, masked: []string{"Yorinde"}, clear: []string{"Kaltwasser"}},
		{name: "neighbor below min_score", text: "Gestern rief Yorinde Kaltwasser an.", minScore: 0.7, rules: []rule{{"Yorinde", "NAME", 0.6}, sur(0.75)}, clear: []string{"Yorinde", "Kaltwasser"}},
		{name: "neighbor in never_mask", text: "Gestern rief Yorinde Kaltwasser an.", never: []string{"yorinde"}, rules: []rule{first, sur(0.75)}, clear: []string{"Yorinde", "Kaltwasser"}},
		{name: "neighbor of another type", text: "Gestern rief Yorinde Kaltwasser an.", rules: []rule{{"Yorinde", "LOCATION", 0.95}, sur(0.75)}, clear: []string{"Kaltwasser"}},
		{name: "two common words", text: "Es gibt Kaltwasser Hunger dort.", rules: []rule{sur(0.75), {"Hunger", "NAME", 0.75}}, clear: []string{"Kaltwasser", "Hunger"}},
		{name: "no chaining", text: "Hat Yorinde Kaltwasser Hunger?", rules: []rule{first, sur(0.75), {"Hunger", "NAME", 0.75}}, masked: []string{"Yorinde", "Kaltwasser"}, clear: []string{"Hunger"}},
		{name: "stoplist word after a name", text: "Sagt Yorinde Danke dafür.", rules: []rule{first, {"Danke", "NAME", 0.75}}, masked: []string{"Yorinde"}, clear: []string{"Danke"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := adjacentEngine(t, tc.never, tc.rules...).NewFilter("org")
			f.minScore = tc.minScore
			out, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, tc.text))
			if err != nil {
				t.Fatalf("AnonymizeJSONContext: %v", err)
			}
			got := chatContents(t, out)[0]
			for _, w := range tc.masked {
				if strings.Contains(got, w) {
					t.Errorf("%q not replaced: %s", w, got)
				}
			}
			for _, w := range tc.clear {
				if !strings.Contains(got, w) {
					t.Errorf("%q replaced: %s", w, got)
				}
			}
			if back := chatContents(t, f.Restore(out))[0]; back != tc.text {
				t.Errorf("round trip = %q", back)
			}
		})
	}
}

func TestModel_AdjacentNamePropagates(t *testing.T) {
	t.Parallel()
	// The model reports the surname in the first message only.
	m := &fakeModel{mutate: func(texts []string, out [][]ner.Span) [][]ner.Span {
		for i, s := range texts {
			if strings.HasPrefix(s, "Gestern") {
				at := strings.Index(s, "Yorinde")
				out[i] = []ner.Span{
					{Start: at, End: at + len("Yorinde"), Type: "NAME", Score: 0.95},
					{Start: at + len("Yorinde "), End: at + len("Yorinde Kaltwasser"), Type: "NAME", Score: 0.6},
				}
			}
		}
		return out
	}}
	lex, err := NewCommonWordLexicon()
	if err != nil {
		t.Fatalf("NewCommonWordLexicon: %v", err)
	}
	f := modelEngine(t, m, ModelOptions{Lexicon: lex, CommonWordMinScore: 0.9}).NewFilter("org")
	out, err := f.AnonymizeJSONContext(context.Background(),
		chatJSON(t, "Kaltwasser hat zugesagt.", "Gestern rief Yorinde Kaltwasser an."))
	if err != nil {
		t.Fatalf("AnonymizeJSONContext: %v", err)
	}
	for i, c := range chatContents(t, out) {
		if strings.Contains(c, "Kaltwasser") {
			t.Errorf("message %d keeps the surname: %s", i, c)
		}
	}
}

// TestModel_AdjacentNameRefusesNoMore checks the places where a hit refuses the
// request: a name taken back by its neighbor must not add a refusal there.
func TestModel_AdjacentNameRefusesNoMore(t *testing.T) {
	t.Parallel()
	const user = `{"role":"user","content":"Gestern rief Yorinde Kaltwasser an."}`
	thinking := func(text string) string {
		return `{"model":"m","messages":[` + user + `,{"role":"assistant","content":[{"type":"thinking","thinking":"` + text + `","signature":"sig"}]}]}`
	}
	tests := []struct {
		name    string
		body    string
		refused bool
	}{
		{name: "signed text with the surname", body: thinking("Kaltwasser ist gemeint")},
		{name: "signed text with both words", body: thinking("Ein Kaltwasser Zulauf")},
		{name: "key with the surname", body: `{"model":"m","messages":[` + user + `,{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"x","input":{"Kaltwasser":1}}]}]}`},
		{name: "function name with the surname", body: `{"model":"m","messages":[` + user + `],"tools":[{"name":"Kaltwasser","input_schema":{"type":"object"}}]}`},
		{name: "signed text with the first name", body: thinking("Yorinde ist gemeint"), refused: true},
		// A name rule finds the surname in another message, so it refuses as
		// it does without the model.
		{name: "surname also found by a rule", body: `{"model":"m","messages":[{"role":"user","content":"Herr Kaltwasser ist da."},` + thinking("Kaltwasser ist gemeint")[len(`{"model":"m","messages":[`):], refused: true},
	}
	rules := []rule{{"Yorinde", "NAME", 0.95}, {"Kaltwasser", "NAME", 0.6}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := adjacentEngine(t, nil, rules...).NewFilter("org")
			out, err := f.AnonymizeNativeContext(context.Background(), NativeMessages, []byte(tc.body))
			if (err != nil) != tc.refused {
				t.Fatalf("refused = %v, want %v (%v)", err != nil, tc.refused, err)
			}
			if err == nil && strings.Contains(string(out), "Yorinde Kaltwasser") {
				t.Errorf("the name was forwarded: %s", out)
			}
		})
	}
}
