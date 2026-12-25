package pii

import (
	"bytes"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

func TestPolicyTermsAnySpelling(t *testing.T) {
	t.Parallel()
	d, err := newPolicyGazetteer([]piipolicy.Term{
		{Term: "Projekt Möwe", Type: piipolicy.TypeCustom},
		// Stored decomposed, as pasted on macOS.
		{Term: "Ju\u0308rgen", Type: piipolicy.TypeName},
		{Term: "Mo", Type: piipolicy.TypeName},
		{Term: "Bau\u00a0 Amt", Type: piipolicy.TypeOrg},
		{Term: "한글", Type: piipolicy.TypeCustom},
	})
	if err != nil {
		t.Fatalf("newPolicyGazetteer: %v", err)
	}
	tests := []struct {
		name, text string
		want       []string
	}{
		{"composed", "Status Projekt Möwe.", []string{"Projekt Möwe"}},
		{"decomposed", "Status Projekt Mo\u0308we.", []string{"Projekt Mo\u0308we"}},
		{"non-breaking space", "x Projekt\u00a0Möwe y", []string{"Projekt\u00a0Möwe"}},
		{"thin and ideographic space", "Projekt\u2009\u3000Möwe", []string{"Projekt\u2009\u3000Möwe"}},
		{"two spaces", "Projekt  Möwe", []string{"Projekt  Möwe"}},
		{"line break", "Projekt\r\nMöwe", []string{"Projekt\r\nMöwe"}},
		{"all at once, upper case", "PROJEKT \n\u00a0MO\u0308WE!", []string{"PROJEKT \n\u00a0MO\u0308WE"}},
		{"decomposed term, composed text", "Hallo Jürgen", []string{"Jürgen"}},
		{"term with irregular spacing", "das Bau Amt", []string{"Bau Amt"}},
		{"decomposed hangul", "a \u1112\u1161\u11ab\u1100\u1173\u11af b", []string{"\u1112\u1161\u11ab\u1100\u1173\u11af"}},
		{"term is not part of an accented word", "Mo\u0308bel und Mo\u0301", nil},
		{"accented letter before is a letter", "A\u030aMo ist kein Treffer", nil},
		{"mark that does not compose stays with its letter", "Mo\u0336 und q\u0308Mo", nil},
		{"no word boundary", "Projekt Möwenweg", nil},
		{"zero width space is not a space", "Projekt\u200bMöwe", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			spans, err := d.Find(tt.text)
			if err != nil {
				t.Fatalf("Find: %v", err)
			}
			var got []string
			for _, s := range spans {
				got = append(got, tt.text[s.Start:s.End])
			}
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Errorf("found %q, want %q", got, tt.want)
			}
		})
	}
}

// TestPolicyTermSpellingsRestoreExactly checks that every spelling of a term is
// replaced, in escaped text too, and comes back byte for byte. Each spelling is
// its own original and so has its own pseudonym.
func TestPolicyTermSpellingsRestoreExactly(t *testing.T) {
	t.Parallel()
	eff := piipolicy.Merge(piipolicy.Global{Enabled: true}, &piipolicy.Layer{Policy: piipolicy.Policy{
		AlwaysMask: []piipolicy.Term{{Term: "Projekt Möwe", Type: piipolicy.TypeCustom}},
	}}, nil)
	e := NewEngine([]byte("test-secret-32-bytes-000000000000"), nil)
	f, err := e.NewFilterWithPolicy("o", eff)
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	content := "A Projekt Möwe B Projekt Mo\u0308we C Projekt\u00a0Möwe D Projekt\n  Möwe " +
		`E {"note":"Projekt\nMöwe"} F Projekt\u00a0M\u00f6we G Projekt Mo\u0308we`
	body, err := jsonx.Marshal(map[string]any{"model": "m", "messages": []map[string]string{{"role": "user", "content": content}}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	anon, err := f.AnonymizeJSON(body)
	if err != nil {
		t.Fatalf("AnonymizeJSON: %v", err)
	}
	for _, left := range []string{"Projekt", "we ", "M\u00f6we"} {
		if bytes.Contains(anon, []byte(left)) {
			t.Errorf("%q left in %s", left, anon)
		}
	}
	replacements := f.Replacements()
	if len(replacements) < 4 {
		t.Errorf("spellings share pseudonyms: %v", replacements)
	}
	var out struct {
		Messages []struct{ Content string }
	}
	if err := jsonx.Unmarshal(anon, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// The escaped spellings stand for the decoded value, like every other
	// value in escaped text.
	want := "A Projekt Möwe B Projekt Mo\u0308we C Projekt\u00a0Möwe D Projekt\n  Möwe " +
		"E {\"note\":\"Projekt\nMöwe\"} F Projekt\u00a0Möwe G Projekt Mo\u0308we"
	restored := out.Messages[0].Content
	for _, r := range replacements {
		restored = strings.ReplaceAll(restored, r.Pseudonym, r.Original)
	}
	if restored != want {
		t.Errorf("restored %q\nwant     %q", restored, want)
	}
}

// TestCheckPolicy checks that a term list the automaton cannot hold is refused,
// that the engine refuses it the same way without building it again, and that
// its build holds no lock other policies need.
func TestCheckPolicy(t *testing.T) {
	t.Parallel()
	bad := piipolicy.Merge(piipolicy.Global{Enabled: true}, &piipolicy.Layer{Policy: piipolicy.Policy{AlwaysMask: unbuildableTerms()}}, nil)
	good := piipolicy.Merge(piipolicy.Global{Enabled: true}, &piipolicy.Layer{Policy: piipolicy.Policy{
		AlwaysMask: []piipolicy.Term{{Term: "Falke", Type: piipolicy.TypeCustom}},
	}}, nil)
	if err := CheckPolicy(good); err != nil {
		t.Errorf("CheckPolicy(good) = %v", err)
	}
	if err := CheckPolicy(bad); err == nil || strings.Contains(err.Error(), "xxx") {
		t.Errorf("CheckPolicy(bad) = %v, want an error without terms", err)
	}

	e := NewEngine([]byte("test-secret-32-bytes-000000000000"), nil)
	_, first := e.NewFilterWithPolicy("o", bad)
	_, second := e.NewFilterWithPolicy("o", bad)
	if first == nil || first != second {
		t.Errorf("errors %v and %v, want the cached one", first, second)
	}
	if _, err := e.NewFilterWithPolicy("o", piipolicy.Refused(piipolicy.ScopeOrg)); err == nil {
		t.Error("a policy that cannot be read must be refused")
	}

	// An entry whose build never ends does not stop another policy.
	release := make(chan struct{})
	started := make(chan struct{})
	entry := e.compiledEntryFor("slow")
	go entry.once.Do(func() { close(started); <-release })
	<-started
	defer close(release)
	if _, err := e.NewFilterWithPolicy("o", good); err != nil {
		t.Errorf("NewFilterWithPolicy: %v", err)
	}
}

// unbuildableTerms passes the limits of a term list and exceeds the output
// bound of the automaton: many long terms end in all of fifty short ones.
func unbuildableTerms() []piipolicy.Term {
	var terms []piipolicy.Term
	for k := 1; k <= 50; k++ {
		terms = append(terms, piipolicy.Term{Term: strings.Repeat("x", k), Type: piipolicy.TypeCustom})
	}
	for i := 0; len(terms) < piipolicy.MaxTerms; i++ {
		p := string(rune('a'+i/23%23)) + string(rune('a'+i%23))
		terms = append(terms, piipolicy.Term{Term: p + strings.Repeat("x", 98), Type: piipolicy.TypeCustom})
	}
	return terms
}
