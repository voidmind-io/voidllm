package pii

import (
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// productionChain builds the detector chain the proxy uses with the default
// settings: rules, the small gazetteer packs, then the name rules.
func productionChain(t *testing.T) []Detector {
	t.Helper()
	rules, err := NewRulesDetector(RulesOptions{Checksums: true, GermanIDs: true, IPAddresses: true})
	if err != nil {
		t.Fatalf("NewRulesDetector: %v", err)
	}
	gaz, err := LoadGazetteerDetector(config.PIIGazetteerConfig{Packs: []string{"de-firstnames", "de-cities", "company-forms"}})
	if err != nil {
		t.Fatalf("LoadGazetteerDetector: %v", err)
	}
	names, err := NewNameDetector(gaz.Lexicon())
	if err != nil {
		t.Fatalf("NewNameDetector: %v", err)
	}
	return []Detector{rules, gaz, names}
}

func TestNameDetector_CollidingFirstNameContinuation(t *testing.T) {
	engine := NewEngine(testSecret, productionChain(t))
	tests := []struct {
		text    string
		masked  []string
		visible []string
	}{
		{"Peter Müller braucht ein neues Auto.", []string{"Peter", "Müller"}, []string{"braucht", "Auto"}},
		{"Gestern rief Peter Müller an.", []string{"Peter", "Müller"}, []string{"Gestern", "rief", "an"}},
		{"Peter Müller hat angerufen.", []string{"Peter", "Müller"}, []string{"hat", "angerufen"}},
		{"Gestern hat Anna Schmidt geschrieben.", []string{"Anna", "Schmidt"}, []string{"Gestern", "geschrieben"}},
		{"Laut Peter Müller ist das so.", []string{"Peter", "Müller"}, []string{"Laut", "ist"}},
		{"Peter Müller.", []string{"Peter", "Müller"}, nil},
		{"Hans Mustermann aus Berlin.", []string{"Hans", "Mustermann", "Berlin"}, []string{"aus"}},
		{"Der Müller backt Brot.", nil, []string{"Müller", "backt", "Brot"}},
		{"Peter fährt Auto", []string{"Peter"}, []string{"fährt", "Auto"}},
		{"Art Gallery owners meet on Tuesday.", nil, []string{"Art", "Gallery"}},
		{"The Rose Garden is open from nine to five.", nil, []string{"Rose", "Garden"}},
		{"Peter Fischer kommt morgen.", []string{"Peter", "Fischer"}, []string{"kommt", "morgen"}},
		{"Peter Koch hat angerufen.", []string{"Peter", "Koch"}, []string{"hat", "angerufen"}},
		{"Peter MÜLLER braucht Hilfe.", []string{"Peter", "MÜLLER"}, []string{"braucht", "Hilfe"}},
		{"Peter  Müller braucht Hilfe.", []string{"Peter", "Müller"}, []string{"braucht", "Hilfe"}},
		{"Peter\u00a0Müller braucht Hilfe.", []string{"Peter", "Müller"}, []string{"braucht", "Hilfe"}},
		{"Im August Termin beim Arzt. Morgen habe ich einen Termin.", nil, []string{"August", "Termin beim Arzt", "einen Termin"}},
		{"Ende August Ferien", nil, []string{"August", "Ferien"}},
		{"Der Ernst Lage", nil, []string{"Ernst", "Lage"}},
		{"Max Dauer beträgt zwei Stunden. Die Dauer ist lang.", nil, []string{"Max", "Dauer"}},
		{"Der Wolf Bestand wächst.", nil, []string{"Wolf", "Bestand"}},
		{"Der Roman Kapitel ist spannend.", nil, []string{"Roman", "Kapitel"}},
		{"Die Mark Schwankungen waren groß.", nil, []string{"Mark", "Schwankungen"}},
		{"The Christian Science Monitor", nil, []string{"Christian", "Science", "Monitor"}},
		{"Frank Feedback is welcome", nil, []string{"Frank", "Feedback"}},
		{"Mark All as Read", nil, []string{"Mark", "All"}},
	}
	for _, tc := range tests {
		f := engine.NewFilter(testOrgID)
		out, err := f.AnonymizeJSON([]byte(`{"messages":[{"role":"user","content":"` + tc.text + `"}]}`))
		if err != nil {
			t.Fatalf("AnonymizeJSON(%q): %v", tc.text, err)
		}
		got := string(out)
		for _, w := range tc.masked {
			if strings.Contains(got, w) {
				t.Errorf("%q: %q left in clear text: %s", tc.text, w, got)
			}
		}
		for _, w := range tc.visible {
			if !strings.Contains(got, w) {
				t.Errorf("%q: %q was masked: %s", tc.text, w, got)
			}
		}
	}
}

func TestNameDetector_CollidingFirstNameEmail(t *testing.T) {
	f := NewEngine(testSecret, productionChain(t)).NewFilter(testOrgID)
	out, err := f.AnonymizeJSON([]byte(`{"messages":[{"role":"user","content":"Peter Mueller@example.com replied."}]}`))
	if err != nil {
		t.Fatalf("AnonymizeJSON: %v", err)
	}
	got := string(out)
	if strings.Contains(got, "example.com") || strings.Contains(got, "Mueller") {
		t.Errorf("address left in clear text: %s", got)
	}
	if !strings.Contains(got, "PII_EM_") {
		t.Errorf("want an email pseudonym: %s", got)
	}
}
