package pii

import (
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

// checkSpans verifies the Detector contract: spans are inside the text, start
// and end on rune boundaries, are sorted and do not overlap.
func checkSpans(t *testing.T, name, text string, spans []Span) {
	t.Helper()
	prevEnd := 0
	for _, s := range spans {
		if s.Start < prevEnd || s.End <= s.Start || s.End > len(text) {
			t.Fatalf("%s: bad span %+v (prev end %d) in %q", name, s, prevEnd, text)
		}
		if !utf8.RuneStart(text[s.Start]) || (s.End < len(text) && !utf8.RuneStart(text[s.End])) {
			t.Fatalf("%s: span %+v is not on rune boundaries in %q", name, s, text)
		}
		if s.Type == "" {
			t.Fatalf("%s: span without type in %q", name, text)
		}
		prevEnd = s.End
	}
}

// TestDetectors_SpanContractOnRandomText feeds random multi-byte text to the
// new detectors and checks the span contract. It also covers inputs the
// scans must survive without a panic: lone bytes, long digit runs and empty
// strings.
func TestDetectors_SpanContractOnRandomText(t *testing.T) {
	rules := newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true, IPAddresses: true})
	names := newTestNames(t, largePacks...)
	rng := rand.New(rand.NewSource(3))
	words := []string{
		"Herr", "Frau", "Dr.", "Müller", "Anna", "von", "der", "Jens", "Schwarzkopf", "Name:", "Hallo", "und", "ä", "ß",
		"12345", "DE89370400440532013000", "a@b.de", "jens.schwarzkopf@x.de", "192.168.1.1", "2001:db8::1", "\n", ",", ".",
		"mein", "Name", "ist", "O'Brien", "Anna-Lena", "日本語", "€", "0170", "1234567", "HRB", "Kennzeichen", "M", "XY", "999",
	}
	seps := []string{" ", " ", "", "\n", "\t", "  "}
	detectors := map[string]Detector{"rules": rules, "names": names}
	for iter := 0; iter < 3000; iter++ {
		var sb strings.Builder
		for i := 0; i < rng.Intn(30); i++ {
			sb.WriteString(words[rng.Intn(len(words))])
			sb.WriteString(seps[rng.Intn(len(seps))])
		}
		text := sb.String()
		for name, d := range detectors {
			spans, err := d.Find(text)
			if err != nil {
				t.Fatalf("%s: Find: %v", name, err)
			}
			checkSpans(t, name, text, spans)
		}
	}
	for name, d := range detectors {
		for _, text := range []string{"", "a", "\xff\xfe", strings.Repeat("9", 5000), strings.Repeat("Anna ", 2000), "@@@@", "Herr"} {
			spans, err := d.Find(text)
			if err != nil {
				t.Fatalf("%s: Find: %v", name, err)
			}
			if utf8.ValidString(text) {
				checkSpans(t, name, text, spans)
			}
		}
	}
}

func TestNameDetector_ChunksLongText(t *testing.T) {
	d := newTestNames(t, largePacks...)
	unit := "Heute schreibt Frau Brandt an Herrn Okonkwo wegen der Rechnung. "
	text := strings.Repeat(unit, (3<<20)/len(unit))
	spans, err := d.Find(text)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	checkSpans(t, "names", text, spans)
	want := 2 * (len(text) / len(unit))
	if len(spans) < want-2 || len(spans) > want {
		t.Errorf("found %d spans, want about %d", len(spans), want)
	}
}

// TestTypeAbbrevNewTypes checks that every type the rules detector reports
// has its own fixed two character pseudonym code.
func TestTypeAbbrevNewTypes(t *testing.T) {
	types := []string{
		"EMAIL", "IBAN", "PHONE", "CREDIT_CARD", "TAX_ID", "NAME", "PERSON", "CITY", "LOCATION", "ORG", "COMPANY",
		"IP_ADDRESS", "DE_TAX_NUMBER", "DE_SOCIAL_SECURITY", "DE_KFZ", "DE_ID_CARD", "DE_PASSPORT", "DE_PLZ",
		"DE_HANDELSREGISTER", "DE_VAT_ID", "DE_LANR", "DE_BSNR", "DE_HEALTH_INSURANCE", "DE_FUEHRERSCHEIN",
	}
	seen := map[string]string{}
	for _, typ := range types {
		code := typeAbbrev(typ)
		if len(code) != 2 {
			t.Errorf("%s: code %q is not two characters", typ, code)
		}
		if other, dup := seen[code]; dup {
			t.Errorf("%s and %s share the code %q", typ, other, code)
		}
		seen[code] = typ
	}
}
