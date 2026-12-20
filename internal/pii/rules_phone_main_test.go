package pii

import (
	"math/rand"
	"strings"
	"testing"
)

// phoneSpans returns the PHONE spans d finds in text.
func phoneSpans(t *testing.T, d *RulesDetector, text string) []Span {
	t.Helper()
	spans, err := d.Find(text)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	var out []Span
	for _, s := range spans {
		if s.Type == "PHONE" {
			out = append(out, s)
		}
	}
	return out
}

// phoneDetectors returns a detector with only the German phone recognizer as
// it was before the extended one was added, and one with all phone recognizers.
func phoneDetectors(t *testing.T) (main, all *RulesDetector) {
	t.Helper()
	specs := baseSpecs()
	main, err := newRulesDetectorFromSpecs(specs[1:2], false)
	if err != nil {
		t.Fatalf("main phone detector: %v", err)
	}
	all, err = newRulesDetectorFromSpecs(specs[1:], false)
	if err != nil {
		t.Fatalf("phone detector: %v", err)
	}
	return main, all
}

// TestPhoneNeverLosesWhatTheGermanRecognizerFinds checks that every number the
// German recognizer finds lies inside a span of the combined phone detector,
// on fixed inputs and on random text.
func TestPhoneNeverLosesWhatTheGermanRecognizerFinds(t *testing.T) {
	t.Parallel()
	main, all := phoneDetectors(t)
	texts := []string{
		"+2024-12-20 03012345678",
		"Tel: +4930123456",
		"+491701234567,030123456",
		"030123456x77/office",
		"Rufen Sie +49170 1234567 oder 030 12345678 an",
		"030/12345678 und 0711/123456",
		"Tel +49 30 1234567, Fax 0049 30 123456",
		"0170-1234567 oder 0170 1234567",
		"00/49 30 123456",
		"Nummer: 0301234567.",
		"IBAN DE89 3704 0044 0532 0130 00 Tel 089 1234567",
		"Tel: +49 30 12345678 2024",
		"Preis +491234567,50 EUR",
	}
	for _, text := range texts {
		assertPhoneCovered(t, main, all, text)
	}
	rng := rand.New(rand.NewSource(11))
	alphabets := []string{"0123456789 -/+", "0123456789 +-(),;=:x  .", "0049 +()/-x;ab0123456789"}
	for n := 0; n < 20000; n++ {
		alpha := []rune(alphabets[n%len(alphabets)])
		var b strings.Builder
		for i, l := 0, 5+rng.Intn(60); i < l; i++ {
			b.WriteRune(alpha[rng.Intn(len(alpha))])
		}
		assertPhoneCovered(t, main, all, b.String())
	}
}

func assertPhoneCovered(t *testing.T, main, all *RulesDetector, text string) {
	t.Helper()
	got := phoneSpans(t, all, text)
	for _, w := range phoneSpans(t, main, text) {
		covered := false
		for _, g := range got {
			if g.Start <= w.Start && w.End <= g.End {
				covered = true
			}
		}
		if !covered {
			t.Fatalf("text %q: German recognizer found %q, combined detector %v", text, text[w.Start:w.End], got)
		}
	}
}

func TestPhoneKeepsGermanNumbersNextToRejectedCandidates(t *testing.T) {
	t.Parallel()
	d := newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true})
	tests := []struct {
		text string
		want []string
	}{
		{"+2024-12-20 03012345678", []string{"PHONE:03012345678"}},
		{"Tel: +4930123456", []string{"PHONE:+4930123456"}},
		{"+491701234567,030123456", []string{"PHONE:+491701234567", "PHONE:030123456"}},
		{"030123456x77/office", []string{"PHONE:030123456"}},
		{"Batch 01 123456789012345", nil},
		{"Stand +2024 12 20", nil},
		{"Stand +2024 12 20", nil},
		{"ts=+1700000000123", nil},
		{"id:+1700000000", nil},
		{"Tel +4179 123 45 67", []string{"PHONE:+4179 123 45 67"}},
	}
	for _, tt := range tests {
		var got []string
		for _, s := range phoneSpans(t, d, tt.text) {
			got = append(got, s.Type+":"+tt.text[s.Start:s.End])
		}
		if strings.Join(got, "|") != strings.Join(tt.want, "|") {
			t.Errorf("Find(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}
