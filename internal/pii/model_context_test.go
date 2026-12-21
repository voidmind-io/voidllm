package pii

import (
	"context"
	"strings"
	"testing"
)

// contextLexicon is the lexicon of the context and stoplist tests: a few names
// that are also ordinary words (collision marks), clean names, and the
// embedded stoplist.
func contextLexicon(t *testing.T) *Lexicon {
	t.Helper()
	lex := commonWordLexicon(t)
	lex.add(Gazetteer{Role: RoleFirstName, Terms: []string{"Anna", "Hans"}, CollidingTerms: []string{"Frank"}})
	lex.add(Gazetteer{Role: RoleSurname, Terms: []string{"Müller"}, CollidingTerms: []string{"Schneider", "Wagner", "Koch", "Baker", "Fischer", "Becker"}})
	stop, err := loadStoplist()
	if err != nil {
		t.Fatalf("loadStoplist: %v", err)
	}
	lex.stop = stop
	return lex
}

// maskedByModel reports whether the model span find was masked in text.
func maskedByModel(t *testing.T, text, find string, score float64) bool {
	t.Helper()
	m := &fakeModel{rules: []rule{{find, "NAME", score}}}
	f := modelEngine(t, m, ModelOptions{Lexicon: contextLexicon(t), CommonWordMinScore: 0.9}).NewFilter("org")
	out, err := f.AnonymizeJSONContext(context.Background(), chatJSON(t, text))
	if err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	return !strings.Contains(chatContents(t, out)[0], find)
}

func TestContextRule(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, text, find string
		masked           bool
	}{
		// A single token after a determiner, or determiner plus adjective, is a noun.
		{"de determiner", "Gestern kam der Wagner vorbei.", "Wagner", false},
		{"de determiner at sentence start", "Der Schneider kommt später.", "Schneider", false},
		{"de adjective", "Wir suchen einen erfahrenen Schneider für das Team.", "Schneider", false},
		{"de possessive and adjective", "Das ist unser neuer Koch im Haus.", "Koch", false},
		{"de jeden", "Die Gewerkschaft vertritt jeden Schneider im Betrieb.", "Schneider", false},
		{"en determiner and adjective", "We hired the senior Baker last week.", "Baker", false},
		{"en determiner", "Please call the Becker before Friday.", "Becker", false},
		{"en a", "We met a Fischer yesterday.", "Fischer", false},
		// Only a token that is also a common word (an occupational surname) is
		// dropped. A name no list marks as ordinary stays, whatever precedes it.
		{"unknown name after a dative article", "Gib es dem Quastmeier.", "Quastmeier", true},
		{"unknown name after der", "Gestern kam der Huber vorbei.", "Huber", true},
		{"unknown name after an adjective", "Wir suchen einen erfahrenen Quastmeier hier.", "Quastmeier", true},
		{"given name after a possessive", "Ich hab's meinem Frank erzählt.", "Frank", true},
		{"that is not a determiner", "They said that Frank called.", "Frank", true},
		{"this is not a determiner", "We asked this Wagner again.", "Wagner", true},
		{"an is not a determiner", "Rückruf an Wagner bitte.", "Wagner", true},
		// Name evidence keeps the span.
		{"salutation", "Wir sprechen mit Herr Schneider heute.", "Schneider", true},
		{"title", "Rückruf von Frau Dr. Koch bitte.", "Koch", true},
		{"adjacent given name before", "Rückruf von Anna Schneider bitte.", "Schneider", true},
		{"adjacent given name after", "Kontakt: Schneider Hans, Berlin.", "Schneider", true},
		{"determiner but a given name next to it", "Gestern kam der Schneider Hans vorbei.", "Schneider", true},
		{"clean surname after determiner", "Gestern kam der Müller vorbei.", "Müller", true},
		// Narrow: no determiner, punctuation in between, determiner too far.
		{"no determiner", "Rückruf an Wagner bitte.", "Wagner", true},
		{"punctuation between", "Kunde: der, Wagner kam vorbei.", "Wagner", true},
		{"determiner too far", "Wir sehen der Reihe nach heute Wagner an.", "Wagner", true},
		{"adjective without determiner", "Wir sehen heute erfahrene Wagner an.", "Wagner", true},
		{"newline between", "Wir sehen der\nWagner an.", "Wagner", true},
		{"two tokens are never a single token", "Wir sehen den Hans Wagner an.", "Hans Wagner", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			masked := maskedByModel(t, tc.text, tc.find, 0.99)
			if masked != tc.masked {
				t.Errorf("masked = %v, want %v for %q", masked, tc.masked, tc.text)
			}
		})
	}
}

func TestStoplist(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, text, find string
		masked           bool
	}{
		{"sir", "Dear Sir or Madam, we write about your order.", "Sir", false},
		{"madam", "Dear Sir or Madam we write about your order.", "Madam", false},
		{"regards", "Kind Regards", "Regards", false},
		{"feedback", "Thanks for the Feedback", "Feedback", false},
		{"inbox", "Open your Inbox now", "Inbox", false},
		{"german greeting", "Hallo zusammen, kurze Frage.", "Hallo", false},
		{"german thanks", "Danke für die Hilfe.", "Danke", false},
		{"case insensitive", "GREETINGS from the team.", "GREETINGS", false},
		// A word that is also a given name is not on the list.
		{"mark is a name", "Mark the box if you agree.", "Mark", true},
		{"ernst is a name", "Ernst sagte nichts.", "Ernst", true},
		{"vocative with a comma", "Mark, please approve.", "Mark", true},
		{"signature after a dash", "Thanks for everything. - Mark", "Mark", true},
		// Position: a stop word followed by a comma or a line break, or after a
		// dash, is a vocative or a signature.
		{"stop word then comma", "Hallo, zusammen", "Hallo", true},
		{"stop word then line break", "Danke\nAnna", "Danke", true},
		{"stop word after a dash", "bis morgen - Sir", "Sir", true},
		{"stop word after a long dash", "bis morgen \u2014 Hallo", "Hallo", true},
		// Two tokens are never dropped by the stoplist.
		{"two tokens with a stop word", "Mark Twain wrote it.", "Mark Twain", true},
		{"two stop words are never dropped", "Dear Sir wrote it.", "Dear Sir", true},
		{"two stop words", "Hello Sir please.", "Hello Sir", true},
		// Evidence keeps a stop word.
		{"adjacent clean surname", "Sir Müller wrote it.", "Sir", true},
		// A word that is not on the list.
		{"not a stop word", "Quastmeier schreibt.", "Quastmeier", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if masked := maskedByModel(t, tc.text, tc.find, 0.99); masked != tc.masked {
				t.Errorf("masked = %v, want %v for %q", masked, tc.masked, tc.text)
			}
		})
	}
}

func TestStoplist_LoadsFromEmbeddedPack(t *testing.T) {
	t.Parallel()
	stop, err := loadStoplist()
	if err != nil {
		t.Fatalf("loadStoplist: %v", err)
	}
	if n := len(stop); n < 40 || n > 120 {
		t.Errorf("stoplist has %d entries, want about 50 to 100", n)
	}
	for _, w := range []string{"sir", "madam", "dear", "regards", "greetings", "hello", "thanks", "cheers", "feedback", "inbox", "unread", "hallo", "grüße", "danke", "sehr", "geehrte"} {
		if _, ok := stop[w]; !ok {
			t.Errorf("%q missing from the stoplist", w)
		}
	}
	for w := range stop {
		if w != strings.ToLower(w) || strings.ContainsAny(w, " \t#") {
			t.Errorf("entry %q is not a single lower case token", w)
		}
	}
	lex, err := NewCommonWordLexicon()
	if err != nil {
		t.Fatal(err)
	}
	if len(lex.stop) != len(stop) {
		t.Error("NewCommonWordLexicon does not carry the stoplist")
	}
}

func TestDeterminers(t *testing.T) {
	t.Parallel()
	for _, w := range []string{"der", "die", "das", "den", "dem", "des", "ein", "eine", "einen", "einem", "einer", "eines",
		"kein", "keine", "unser", "unsere", "unseren", "euer", "eure", "mein", "meine", "meinen", "dein", "deine", "sein", "seine", "ihr", "ihre",
		"jeder", "jede", "jedes", "jeden", "dieser", "diese", "dieses", "diesen",
		"the", "a", "our", "your", "my", "his", "her", "their", "every", "each"} {
		if !isDeterminer(w) {
			t.Errorf("%q is not a determiner", w)
		}
	}
	for _, w := range []string{"herr", "frau", "dr", "wir", "und", "bei", "an", "this", "that", "erfahrenen", ""} {
		if isDeterminer(w) {
			t.Errorf("%q is a determiner", w)
		}
	}
	for _, w := range []string{"neuer", "erfahrenen", "senior", "großes"} {
		if !isAttributiveAdjective(w) {
			t.Errorf("%q is not an attributive adjective", w)
		}
	}
	for _, w := range []string{"Neuer", "Senior", ""} {
		if isAttributiveAdjective(w) {
			t.Errorf("%q is an attributive adjective", w)
		}
	}
}

// No entry of the stoplist is a given name or a clean family name of the packs.
func TestStoplist_HasNoNames(t *testing.T) {
	t.Parallel()
	lex, err := NewCommonWordLexicon()
	if err != nil {
		t.Fatal(err)
	}
	for w := range lex.stop {
		flags := lex.lookup(w)
		// A word the packs list only as a family name that is an ordinary word
		// (marked as a collision) is not a name; anything else is.
		if flags&lexFirst != 0 || (flags&lexSurname != 0 && flags&lexSurnameColl == 0) {
			t.Errorf("stoplist word %q is a given name or family name on the packs (flags %b)", w, flags)
		}
	}
}
