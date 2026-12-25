package pii

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/voidmind-io/voidllm/internal/config"
)

func newTestNames(t *testing.T, packs ...string) *NameDetector {
	t.Helper()
	var lex *Lexicon
	if len(packs) > 0 {
		g, err := LoadGazetteerDetector(config.PIIGazetteerConfig{Packs: packs})
		if err != nil {
			t.Fatalf("LoadGazetteerDetector: %v", err)
		}
		lex = g.Lexicon()
	}
	d, err := NewNameDetector(lex)
	if err != nil {
		t.Fatalf("NewNameDetector: %v", err)
	}
	return d
}

func TestNameDetector_Rules(t *testing.T) {
	d := newTestNames(t, largePacks...)
	tests := []struct {
		name string
		text string
		want []string
	}{
		{"herr surname", "Sehr geehrter Herr Müller, vielen Dank.", []string{"NAME:Müller"}},
		{"frau titles", "Frau Prof. Dr. Okonkwo hat angerufen.", []string{"NAME:Okonkwo"}},
		{"dr med", "Bitte an Herr Dr. med. Hartmann weiterleiten.", []string{"NAME:Hartmann"}},
		{"dipl ing", "Dipl.-Ing. Schwarzkopf prüft das.", []string{"NAME:Schwarzkopf"}},
		{"first name via title", "Frau Dr. Anna Maria Schmidt kommt.", []string{"NAME:Anna Maria Schmidt"}},
		{"english honorific", "Mr. Brown and Mrs Johnson met Ms Okafor.", []string{"NAME:Brown", "NAME:Johnson", "NAME:Okafor"}},
		{"mx", "Please ask Mx Taylor to join.", []string{"NAME:Taylor"}},
		{"particle after title", "Herr von Neumann ist da.", []string{"NAME:von Neumann"}},
		{"hyphen surname", "Frau Müller-Lüdenscheidt ist krank.", []string{"NAME:Müller-Lüdenscheidt"}},
		{"first plus surname", "Gestern hat Jens Schwarzkopf angerufen.", []string{"NAME:Jens Schwarzkopf"}},
		{"hyphen first name", "Anna-Lena Berger hat das erledigt.", []string{"NAME:Anna-Lena Berger"}},
		{"particle name", "Ich habe Karl von der Heide gesprochen.", []string{"NAME:Karl von der Heide"}},
		{"apostrophe", "We hired John O'Callaghan last week.", []string{"NAME:John O'Callaghan"}},
		{"cue mein name", "Hallo, mein Name ist Okonkwo Chidi und ich suche Hilfe.", []string{"NAME:Okonkwo Chidi"}},
		{"cue ich heisse", "Ich heiße Zbigniew.", []string{"NAME:Zbigniew"}},
		{"cue my name", "Hi, my name is Priya Nair and I need help.", []string{"NAME:Priya Nair"}},
		{"cue label name", "Name: Jens Schwarzkopf\nAdresse: Hauptstraße 5", []string{"NAME:Jens Schwarzkopf"}},
		{"cue ansprechpartner", "Ansprechpartner: Okonkwo, Tel. folgt", []string{"NAME:Okonkwo"}},
		{"cue greeting", "Hallo Anna, kannst du helfen?", []string{"NAME:Anna"}},
		{"cue signoff", "Danke!\n\nMit freundlichen Grüßen\nJens Schwarzkopf", []string{"NAME:Jens Schwarzkopf"}},
		{"email local part", "Mail an jens.schwarzkopf@example.com. Schwarzkopf ruft zurück.", []string{"NAME:Schwarzkopf"}},
		{"propagation", "Herr Okonkwo ist da. Später sagte Okonkwo, dass er geht.", []string{"NAME:Okonkwo", "NAME:Okonkwo"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := spanTexts(t, d, tc.text)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNameDetector_HardNegatives(t *testing.T) {
	d := newTestNames(t, largePacks...)
	texts := []string{
		"Der Koch kommt später.",
		"Herr der Ringe ist ein Film.",
		"Wir brauchen mehr Fischer im Hafen.",
		"Der Bauer fährt auf das Feld.",
		"Name: Datei ist leer",
		"Hallo Welt, das ist ein Test.",
		"Ich bin Lehrer und arbeite gern.",
		"Art Gallery opens at nine.",
		"Dear Sir or Madam, we write to you.",
		"Frau hat gesagt, dass es regnet.",
		"Die Familie hat ein Haus gekauft.",
		"Peter ging nach Hause.",
		"Er sagte: Müller und Schmidt sind Berufe.",
		"Montag Dienstag Mittwoch sind Wochentage.",
		"Das Wetter in Berlin ist schön.",
		"The quick brown fox jumps over the lazy dog.",
		"Mit freundlichen Grüßen\nIhr Kundenservice",
	}
	for _, text := range texts {
		if got := spanTexts(t, d, text); len(got) != 0 {
			t.Errorf("text %q: unexpected spans %v", text, got)
		}
	}
}

// TestAbbreviationLength keeps maxSentenceAbbrevRunes in step with the list.
func TestAbbreviationLength(t *testing.T) {
	t.Parallel()
	for word := range abbreviations {
		if n := utf8.RuneCountInString(word); n > maxSentenceAbbrevRunes {
			t.Errorf("%q has %d runes, more than %d", word, n, maxSentenceAbbrevRunes)
		}
	}
}
