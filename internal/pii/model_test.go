package pii

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
)

// rule makes the fake model report every occurrence of find as typ with score.
type rule struct {
	find  string
	typ   string
	score float64
}

// fakeModel is an in-process ModelDetector. It records every call.
type fakeModel struct {
	mu    sync.Mutex
	rules []rule
	err   error
	// mutate lets a test corrupt the result.
	mutate func(texts []string, out [][]ner.Span) [][]ner.Span
	calls  [][]string
	orgs   []string
}

func (m *fakeModel) Detect(_ context.Context, orgID string, texts []string) ([][]ner.Span, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, append([]string(nil), texts...))
	m.orgs = append(m.orgs, orgID)
	if m.err != nil {
		return nil, m.err
	}
	out := make([][]ner.Span, len(texts))
	for i, t := range texts {
		for _, r := range m.rules {
			from := 0
			for {
				at := strings.Index(t[from:], r.find)
				if at < 0 {
					break
				}
				start := from + at
				out[i] = append(out[i], ner.Span{Start: start, End: start + len(r.find), Type: r.typ, Score: r.score})
				from = start + len(r.find)
			}
		}
	}
	if m.mutate != nil {
		out = m.mutate(texts, out)
	}
	return out, nil
}

func (m *fakeModel) sentTexts() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []string
	for _, c := range m.calls {
		all = append(all, c...)
	}
	return all
}

// modelEngine returns an engine with the rule detectors of the product (rules
// and name rules) and the given model.
func modelEngine(t *testing.T, m ModelDetector, opts ModelOptions) *Engine {
	t.Helper()
	rules, err := NewRulesDetector(RulesOptions{Checksums: true, GermanIDs: true})
	if err != nil {
		t.Fatalf("NewRulesDetector: %v", err)
	}
	names, err := NewNameDetector(opts.Lexicon)
	if err != nil {
		t.Fatalf("NewNameDetector: %v", err)
	}
	return NewEngine([]byte("model-test-secret-32-bytes-00000"), []Detector{rules, names}).WithModel(m, opts)
}

func chatJSON(t *testing.T, contents ...string) []byte {
	t.Helper()
	type msg struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	var msgs []msg
	for i, c := range contents {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, msg{Role: role, Content: c})
	}
	b, err := json.Marshal(map[string]any{"model": "m", "messages": msgs})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func chatContents(t *testing.T, body []byte) []string {
	t.Helper()
	var doc struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var out []string
	for _, m := range doc.Messages {
		out = append(out, m.Content)
	}
	return out
}

func TestModel_ChatTwoPassAndRestore(t *testing.T) {
	t.Parallel()
	m := &fakeModel{rules: []rule{{"Frieda Quast", "NAME", 0.95}, {"Quastberg", "LOCATION", 0.9}, {"Hollunder GmbH", "ORG", 0.9}}}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org-1")
	body := chatJSON(t,
		"Hallo, ich bin Frieda Quast aus Quastberg.",
		"Guten Tag!",
		"Mein Arbeitgeber ist die Hollunder GmbH.")
	out, err := f.AnonymizeJSONContext(context.Background(), body)
	if err != nil {
		t.Fatalf("AnonymizeJSONContext: %v", err)
	}
	for _, secret := range []string{"Frieda", "Quast", "Quastberg", "Hollunder"} {
		if strings.Contains(string(out), secret) {
			t.Errorf("%q survived: %s", secret, out)
		}
	}
	for _, code := range []string{"PII_NM_", "PII_LO_", "PII_OR_"} {
		if !strings.Contains(string(out), code) {
			t.Errorf("no %s pseudonym in %s", code, out)
		}
	}
	if len(m.calls) != 1 {
		t.Fatalf("model called %d times, want one batch", len(m.calls))
	}
	if len(m.calls[0]) != 3 {
		t.Errorf("batch has %d texts, want the 3 message texts", len(m.calls[0]))
	}
	if m.orgs[0] != "org-1" {
		t.Errorf("model got org %q", m.orgs[0])
	}
	restored := chatContents(t, f.Restore(out))
	want := chatContents(t, body)
	for i := range want {
		if restored[i] != want[i] {
			t.Errorf("message %d restored as %q, want %q", i, restored[i], want[i])
		}
	}
	// The same input gives the same output (prompt caches stay valid).
	out2, err := modelEngine(t, m, ModelOptions{}).NewFilter("org-1").AnonymizeJSONContext(context.Background(), body)
	if err != nil || string(out2) != string(out) {
		t.Errorf("second run differs or fails: %v", err)
	}
}

func TestModel_NoModelIsOnePass(t *testing.T) {
	t.Parallel()
	e := NewEngine([]byte("model-test-secret-32-bytes-00000"), nil)
	f := e.NewFilter("org")
	out, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, "Frieda Quast"))
	if err != nil || !strings.Contains(string(out), "Frieda Quast") {
		t.Errorf("without a model nothing may change: %s, %v", out, err)
	}
}

func TestModel_PrecedenceOfStructuredTypes(t *testing.T) {
	t.Parallel()
	iban := "DE89 3704 0044 0532 0130 00"
	email := "frieda.quast@example.com"
	// The model claims the IBAN and part of the email as a person, with a
	// longer span than the identifier.
	m := &fakeModel{rules: []rule{
		{"Konto von Frieda " + iban, "NAME", 0.99},
		{"Frieda " + email, "NAME", 0.99},
	}}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	body := chatJSON(t, "Konto von Frieda "+iban+" bitte.", "Mail an Frieda "+email+" danke.")
	out, err := f.AnonymizeJSONContext(context.Background(), body)
	if err != nil {
		t.Fatalf("AnonymizeJSONContext: %v", err)
	}
	got := chatContents(t, out)
	if !strings.Contains(got[0], "PII_IB_") {
		t.Errorf("IBAN lost its type to the model span: %q", got[0])
	}
	if !strings.Contains(got[1], "PII_EM_") {
		t.Errorf("email lost its type to the model span: %q", got[1])
	}
	for i, secret := range []string{"Frieda", "Frieda"} {
		if strings.Contains(got[i], secret) || strings.Contains(got[i], "0044") || strings.Contains(got[i], "example.com") {
			t.Errorf("message %d still holds personal data: %q", i, got[i])
		}
	}
	restored := chatContents(t, f.Restore(out))
	want := chatContents(t, body)
	for i := range want {
		if restored[i] != want[i] {
			t.Errorf("message %d restored as %q, want %q", i, restored[i], want[i])
		}
	}
}

func TestModel_PropagationWithinRequest(t *testing.T) {
	t.Parallel()
	// The model finds the name in the first text only.
	m := &fakeModel{}
	m.mutate = func(texts []string, _ [][]ner.Span) [][]ner.Span {
		out := make([][]ner.Span, len(texts))
		if at := strings.Index(texts[0], "Friedhelm Quast"); at >= 0 {
			out[0] = []ner.Span{{Start: at, End: at + len("Friedhelm Quast"), Type: "NAME", Score: 0.9}}
		}
		return out
	}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	body := chatJSON(t,
		"Ich heisse Friedhelm Quast.",
		"Danke, Friedhelm Quast, das notiere ich.",
		"Friedhelm Quasts Haus, Friedhelm Quastigkeit, xFriedhelm Quast")
	out, err := f.AnonymizeJSONContext(context.Background(), body)
	if err != nil {
		t.Fatalf("AnonymizeJSONContext: %v", err)
	}
	got := chatContents(t, out)
	if strings.Contains(got[1], "Friedhelm") {
		t.Errorf("name missed by the model in message 2 was not replaced: %q", got[1])
	}
	if !strings.Contains(got[2], "Friedhelm Quasts Haus") || !strings.Contains(got[2], "xFriedhelm Quast") {
		t.Errorf("a longer word that merely contains the name was replaced: %q", got[2])
	}
	// Same value, same pseudonym.
	pseudo := func(s string) string {
		i := strings.Index(s, "PII_NM_")
		if i < 0 {
			return ""
		}
		return s[i : i+len("PII_NM_")+24]
	}
	if pseudo(got[0]) == "" || pseudo(got[0]) != pseudo(got[1]) {
		t.Errorf("pseudonyms differ: %q vs %q", pseudo(got[0]), pseudo(got[1]))
	}
}

func TestModel_PropagationOnlyForNames(t *testing.T) {
	t.Parallel()
	m := &fakeModel{rules: []rule{{"Quastberg", "LOCATION", 0.9}}}
	m.mutate = func(texts []string, out [][]ner.Span) [][]ner.Span {
		// Only the first text yields a span.
		for i := 1; i < len(out); i++ {
			out[i] = nil
		}
		return out
	}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	out, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, "Ich wohne in Quastberg.", "Quastberg ist schoen."))
	if err != nil {
		t.Fatal(err)
	}
	if got := chatContents(t, out); strings.Contains(got[0], "Quastberg") || !strings.Contains(got[1], "Quastberg") {
		t.Errorf("only NAME values propagate, locations do not: %q", got)
	}
}

func commonWordLexicon(t *testing.T) *Lexicon {
	t.Helper()
	lex := newLexicon()
	lex.add(Gazetteer{Role: RoleFirstName, Terms: []string{"Karl"}, CollidingTerms: []string{"Rose", "Hoffnung"}})
	lex.add(Gazetteer{Role: RoleSurname, Terms: []string{"Brandt"}, CollidingTerms: []string{"Bauer"}})
	return lex
}

func TestModel_CommonWordFilter(t *testing.T) {
	t.Parallel()
	opts := ModelOptions{Lexicon: commonWordLexicon(t), CommonWordMinScore: 0.9}
	tests := []struct {
		name    string
		text    string
		find    string
		score   float64
		wantHid bool
	}{
		{"everyday word below the score", "Mit Hoffnung geht es weiter.", "Hoffnung", 0.7, false},
		{"everyday word at the score", "Mit Hoffnung geht es weiter.", "Hoffnung", 0.9, true},
		{"everyday word above the score", "Mit Hoffnung geht es weiter.", "Hoffnung", 0.97, true},
		{"not an everyday word, low score", "Wir treffen Quast im Buero.", "Quast", 0.55, true},
		{"clean given name next to it", "Wir treffen Karl Bauer im Buero.", "Bauer", 0.6, true},
		{"clean family name before it", "Wir treffen Rose Brandt im Buero.", "Rose", 0.6, true},
		{"two everyday words", "Wir treffen Rose Hoffnung im Buero.", "Rose Hoffnung", 0.6, false},
		{"salutation is evidence", "Wir sprechen mit Herr Bauer im Buero.", "Bauer", 0.6, true},
		{"everyday word with a gap", "Der Bauer pflügt das Feld.", "Bauer", 0.6, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &fakeModel{rules: []rule{{tc.find, "NAME", tc.score}}}
			f := modelEngine(t, m, opts).NewFilter("org")
			out, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, tc.text))
			if err != nil {
				t.Fatalf("AnonymizeJSONContext: %v", err)
			}
			hidden := !strings.Contains(chatContents(t, out)[0], tc.find)
			if hidden != tc.wantHid {
				t.Errorf("hidden = %v, want %v: %q", hidden, tc.wantHid, chatContents(t, out)[0])
			}
		})
	}
}

func TestModel_CommonWordFilterOnlyForNames(t *testing.T) {
	t.Parallel()
	opts := ModelOptions{Lexicon: commonWordLexicon(t), CommonWordMinScore: 0.9}
	m := &fakeModel{rules: []rule{{"Rose", "LOCATION", 0.55}}}
	f := modelEngine(t, m, opts).NewFilter("org")
	out, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, "Wir fahren nach Rose heute."))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(chatContents(t, out)[0], "Rose") {
		t.Error("a location span was filtered as a common word")
	}
}

func TestModel_FilteredNameDoesNotPropagate(t *testing.T) {
	t.Parallel()
	opts := ModelOptions{Lexicon: commonWordLexicon(t), CommonWordMinScore: 0.9}
	m := &fakeModel{rules: []rule{{"Hoffnung", "NAME", 0.6}}}
	f := modelEngine(t, m, opts).NewFilter("org")
	out, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, "Die Hoffnung stirbt zuletzt.", "Ohne Hoffnung geht es nicht."))
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range chatContents(t, out) {
		if !strings.Contains(c, "Hoffnung") {
			t.Errorf("message %d: a filtered common word was masked: %q", i, c)
		}
	}
}

func TestModel_FailClosed(t *testing.T) {
	t.Parallel()
	body := chatJSON(t, "Frieda Quast schreibt.")
	t.Run("model error", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{err: fmt.Errorf("%w: boom", ErrDetectorUnavailable)}
		out, err := modelEngine(t, m, ModelOptions{}).NewFilter("org").AnonymizeJSONContext(context.Background(), body)
		if !errors.Is(err, ErrDetectorUnavailable) || out != nil {
			t.Errorf("out = %q, err = %v", out, err)
		}
	})
	t.Run("native bodies too", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{err: fmt.Errorf("%w: boom", ErrDetectorUnavailable)}
		f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
		out, err := f.AnonymizeNativeContext(context.Background(), NativeMessages, []byte(`{"model":"m","messages":[{"role":"user","content":"Frieda Quast"}]}`))
		if !errors.Is(err, ErrDetectorUnavailable) || out != nil {
			t.Errorf("out = %q, err = %v", out, err)
		}
	})
	t.Run("result count mismatch", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{mutate: func(_ []string, out [][]ner.Span) [][]ner.Span { return append(out, nil) }}
		_, err := modelEngine(t, m, ModelOptions{}).NewFilter("org").AnonymizeJSONContext(context.Background(), body)
		if !errors.Is(err, ErrDetectorUnavailable) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("span outside the text", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{mutate: func(texts []string, out [][]ner.Span) [][]ner.Span {
			out[0] = []ner.Span{{Start: 0, End: len(texts[0]) + 4, Type: "NAME", Score: 0.9}}
			return out
		}}
		_, err := modelEngine(t, m, ModelOptions{}).NewFilter("org").AnonymizeJSONContext(context.Background(), body)
		if !errors.Is(err, ErrDetectorUnavailable) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("error carries no content", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{err: ErrDetectorUnavailable}
		_, err := modelEngine(t, m, ModelOptions{}).NewFilter("org").AnonymizeJSONContext(context.Background(), body)
		if err == nil || strings.Contains(err.Error(), "Frieda") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestModel_ShapeErrorsStillFail(t *testing.T) {
	t.Parallel()
	m := &fakeModel{}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	if _, err := f.AnonymizeJSONContext(context.Background(), []byte(`{"model":"m","messages":[{"role":"user","content":"a"}],"model":"x"}`)); err == nil {
		t.Error("duplicate keys accepted")
	}
	if len(m.calls) != 0 {
		t.Error("the model was called for a body that cannot be processed")
	}
}

func TestModel_TextsWithoutLettersAreNotSent(t *testing.T) {
	t.Parallel()
	m := &fakeModel{}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	if _, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, "12345 67", "...", "Hallo Welt")); err != nil {
		t.Fatal(err)
	}
	sent := m.sentTexts()
	if len(sent) != 1 || sent[0] != "Hallo Welt" {
		t.Errorf("sent = %q", sent)
	}
	m2 := &fakeModel{}
	f2 := modelEngine(t, m2, ModelOptions{}).NewFilter("org")
	if _, err := f2.AnonymizeJSONContext(context.Background(), chatJSON(t, "123", "---")); err != nil {
		t.Fatal(err)
	}
	if len(m2.calls) != 1 || len(m2.calls[0]) != 0 {
		t.Errorf("calls = %v, want one availability call without texts", m2.calls)
	}
}

func TestModel_DuplicateTextsSentOnce(t *testing.T) {
	t.Parallel()
	m := &fakeModel{}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	if _, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, "Hallo Welt", "Hallo Welt", "Hallo Welt")); err != nil {
		t.Fatal(err)
	}
	if got := m.sentTexts(); len(got) != 1 {
		t.Errorf("sent %d texts, want 1", len(got))
	}
}

func TestModel_NativeWalkers(t *testing.T) {
	t.Parallel()
	rules := []rule{{"Frieda Quast", "NAME", 0.95}}
	tests := []struct {
		name   string
		format NativeFormat
		body   string
	}{
		{"messages", NativeMessages, `{"model":"m","system":"Du hilfst Frieda Quast.","messages":[{"role":"user","content":[{"type":"text","text":"Ich bin Frieda Quast."}]},{"role":"assistant","content":"Hallo."},{"role":"user","content":"Danke, Frieda Quast."}],"tools":[{"name":"lookup","description":"Sucht bei Frieda Quast","input_schema":{"type":"object","properties":{"q":{"type":"string","description":"Frieda Quast"}}}}]}`},
		{"responses", NativeResponses, `{"model":"m","instructions":"Du hilfst Frieda Quast.","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Ich bin Frieda Quast."}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hallo."}]},{"type":"message","role":"user","content":"Danke, Frieda Quast."}]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &fakeModel{rules: rules}
			f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
			out, err := f.AnonymizeNativeContext(context.Background(), tc.format, []byte(tc.body))
			if err != nil {
				t.Fatalf("AnonymizeNativeContext: %v", err)
			}
			if strings.Contains(string(out), "Frieda") || strings.Contains(string(out), "Quast") {
				t.Errorf("name survived: %s", out)
			}
			if !strings.Contains(string(out), "PII_NM_") {
				t.Errorf("no pseudonym: %s", out)
			}
			if len(m.calls) != 1 {
				t.Errorf("model called %d times, want 1", len(m.calls))
			}
			if got := string(f.Restore(out)); !strings.Contains(got, "Frieda Quast") {
				t.Errorf("restore lost the name: %s", got)
			}
		})
	}
}

func TestModel_SignedThinkingRejectsModelFoundOriginal(t *testing.T) {
	t.Parallel()
	m := &fakeModel{rules: []rule{{"Frieda Quast", "NAME", 0.95}}}
	f := modelEngine(t, m, ModelOptions{}).NewFilter("org")
	body := `{"model":"m","messages":[{"role":"user","content":"Ich bin Frieda Quast."},{"role":"assistant","content":[{"type":"thinking","thinking":"Frieda Quast schreibt","signature":"sig"}]}]}`
	if _, err := f.AnonymizeNativeContext(context.Background(), NativeMessages, []byte(body)); err == nil {
		t.Error("signed thinking that holds a name the model found was forwarded")
	}
}

func TestModelDetector_UnknownTextFails(t *testing.T) {
	t.Parallel()
	d := &modelDetector{byText: map[string][]Span{"known": nil}}
	if _, err := d.Find("known"); err != nil {
		t.Errorf("known text: %v", err)
	}
	if _, err := d.Find("never collected"); err == nil {
		t.Error("a text outside the first pass was accepted")
	}
	if !IsNameBased(d) || !IsNameBased(&collectDetector{}) {
		t.Error("model and collect detectors must be name based")
	}
}

func TestCollectDetector(t *testing.T) {
	t.Parallel()
	c := &collectDetector{}
	for _, s := range []string{"a", "b", "a", "c", "b"} {
		spans, err := c.Find(s)
		if spans != nil || err != nil {
			t.Fatalf("Find(%q) = %v, %v", s, spans, err)
		}
	}
	if strings.Join(c.texts, ",") != "a,b,c" {
		t.Errorf("texts = %v", c.texts)
	}
}

func TestSubtractSpansAndTrim(t *testing.T) {
	t.Parallel()
	got := subtractSpans(Span{Start: 0, End: 20, Type: "NAME"}, []Span{{Start: 5, End: 8}, {Start: 15, End: 30}, {Start: 40, End: 50}})
	want := []Span{{0, 5, "NAME"}, {8, 15, "NAME"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("subtract = %v, want %v", got, want)
	}
	if got := subtractSpans(Span{Start: 3, End: 6, Type: "NAME"}, []Span{{Start: 0, End: 10}}); len(got) != 0 {
		t.Errorf("fully covered span left %v", got)
	}
	text := "  Anna, "
	if sp, ok := trimSpan(text, Span{Start: 0, End: len(text), Type: "NAME"}); !ok || text[sp.Start:sp.End] != "Anna" {
		t.Errorf("trim = %v %v", sp, ok)
	}
	if _, ok := trimSpan(" , ", Span{Start: 0, End: 3}); ok {
		t.Error("trimmed a span without letters")
	}
	umlaut := "Zoë"
	if sp, ok := trimSpan(umlaut, Span{Start: 0, End: len(umlaut)}); !ok || sp.End != len(umlaut) {
		t.Errorf("multibyte end cut: %v", sp)
	}
}

func TestNewCommonWordLexicon(t *testing.T) {
	t.Parallel()
	lex, err := NewCommonWordLexicon()
	if err != nil {
		t.Fatalf("NewCommonWordLexicon: %v", err)
	}
	if lex.empty() {
		t.Fatal("lexicon is empty")
	}
	// A well known name that is also a word carries a collision mark.
	collides := 0
	for _, w := range []string{"bauer", "hoffmann", "wolf", "august", "rose", "frank"} {
		if lex.lookup(w)&(lexFirstColl|lexSurnameColl) != 0 {
			collides++
		}
	}
	if collides == 0 {
		t.Error("no collision marks found in the common word lexicon")
	}
}
