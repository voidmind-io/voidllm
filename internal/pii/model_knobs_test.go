package pii

import (
	"context"
	"strings"
	"testing"
)

func neverMaskOpts(t *testing.T, terms ...string) ModelOptions {
	t.Helper()
	nm, err := NewNeverMask(terms)
	if err != nil {
		t.Fatalf("NewNeverMask: %v", err)
	}
	return ModelOptions{NeverMask: nm}
}

func TestNeverMask(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		terms  []string
		text   string
		find   string
		masked bool
	}{
		{"exact word", []string{"Sir"}, "Dear Sir please.", "Sir", false},
		{"case insensitive", []string{"sir"}, "Dear SIR please.", "SIR", false},
		{"phrase covers the span", []string{"Frank Feedback"}, "Danke fuer Frank Feedback heute.", "Frank Feedback", false},
		{"phrase covers a part of the span", []string{"Frank Feedback"}, "Danke fuer Frank Feedback heute.", "Frank", false},
		{"not a whole word", []string{"Quast"}, "Ich bin Quastberg heute.", "Quastberg", true},
		{"a word inside a longer name stays", []string{"Mark"}, "Wir lesen Mark Twain heute.", "Mark Twain", true},
		{"another word is not affected", []string{"Sir"}, "Ich bin Quastmeier heute.", "Quastmeier", true},
		{"no list", nil, "Dear Sir please.", "Sir", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &fakeModel{rules: []rule{{tc.find, "NAME", 0.99}}}
			f := modelEngine(t, m, neverMaskOpts(t, tc.terms...)).NewFilter("org")
			out, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, tc.text))
			if err != nil {
				t.Fatal(err)
			}
			if masked := !strings.Contains(chatContents(t, out)[0], tc.find); masked != tc.masked {
				t.Errorf("masked = %v, want %v: %q", masked, tc.masked, chatContents(t, out)[0])
			}
		})
	}
}

func TestNeverMaskNeverTouchesRuleSpans(t *testing.T) {
	t.Parallel()
	email := "max.mustermann@example.com"
	iban := "DE89 3704 0044 0532 0130 00"
	m := &fakeModel{rules: []rule{{email, "NAME", 0.99}}}
	f := modelEngine(t, m, neverMaskOpts(t, email, iban, "mustermann")).NewFilter("org")
	out, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, "Mail "+email+" und IBAN "+iban))
	if err != nil {
		t.Fatal(err)
	}
	got := chatContents(t, out)[0]
	if strings.Contains(got, "mustermann") || strings.Contains(got, "0044") || !strings.Contains(got, "PII_EM_") || !strings.Contains(got, "PII_IB_") {
		t.Errorf("a rule or checksum span was affected by never_mask: %q", got)
	}
}

func TestNeverMaskAppliesToKeysAndSignedText(t *testing.T) {
	t.Parallel()
	m := &fakeModel{rules: []rule{{"Berlin", "LOCATION", 0.95}}}
	f := modelEngine(t, m, neverMaskOpts(t, "Berlin")).NewFilter("org")
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"Berlin":{"type":"string"}}}}}]}`
	if _, err := f.AnonymizeJSONContext(context.Background(), []byte(body)); err != nil {
		t.Errorf("a never_mask key still rejected: %v", err)
	}
}

func TestNewNeverMaskIsBounded(t *testing.T) {
	t.Parallel()
	if _, err := NewNeverMask([]string{"ok", "  "}); err == nil {
		t.Error("an empty entry was accepted")
	}
	if nm, err := NewNeverMask(nil); err != nil || nm != nil {
		t.Errorf("NewNeverMask(nil) = %v, %v, want nil", nm, err)
	}
}

func TestContextRuleCanBeSwitchedOff(t *testing.T) {
	t.Parallel()
	for _, off := range []bool{false, true} {
		opts := ModelOptions{Lexicon: contextLexicon(t), CommonWordMinScore: 0.9, DisableContextRule: off}
		m := &fakeModel{rules: []rule{{"Schneider", "NAME", 0.99}}}
		f := modelEngine(t, m, opts).NewFilter("org")
		out, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, "Wir suchen einen erfahrenen Schneider hier."))
		if err != nil {
			t.Fatal(err)
		}
		masked := !strings.Contains(chatContents(t, out)[0], "Schneider")
		if masked != off {
			t.Errorf("DisableContextRule=%v: masked = %v", off, masked)
		}
	}
}
