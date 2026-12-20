package pii

import (
	"strings"
	"testing"
)

func dachFindCases(t *testing.T, tests []struct {
	name string
	text string
	want []string
}) {
	t.Helper()
	d := newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := spanTexts(t, d, tt.text)
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Errorf("Find(%q) = %v, want %v", tt.text, got, tt.want)
			}
		})
	}
}

// TestAHVValid covers the EAN-13 check of the Swiss AHV number. The valid
// numbers are published examples: 756.9217.0769.85 is the example of the
// python-stdnum ch.ssn module; 756.4349.9214.00 and 756.1256.7829.26 are the
// two example numbers of the German Wikipedia article on the AHV
// (Alters- und Hinterlassenenversicherung).
func TestAHVValid(t *testing.T) {
	t.Parallel()
	valid := []string{"756.9217.0769.85", "7569217076985", "756.4349.9214.00", "756.1256.7829.26", "756 1256 7829 26"}
	for _, v := range valid {
		if ahvValid(v) != validPass {
			t.Errorf("ahvValid(%q) rejected a published example", v)
		}
	}
	invalid := []string{"756.9217.0769.84", "756.4349.9214.01", "123.4567.8910.19", "7569217076986", "755.9217.0769.85"}
	for _, v := range invalid {
		if ahvValid(v) != validFail {
			t.Errorf("ahvValid(%q) accepted", v)
		}
	}
}

func TestRulesDetector_CHAHV(t *testing.T) {
	t.Parallel()
	dachFindCases(t, []struct {
		name string
		text string
		want []string
	}{
		{"dotted", "AHV-Nr. 756.9217.0769.85 gespeichert", []string{"CH_AHV:756.9217.0769.85"}},
		{"compact", "AHV 7569217076985 Ende", []string{"CH_AHV:7569217076985"}},
		{"spaced", "Nr 756 1256 7829 26.", []string{"CH_AHV:756 1256 7829 26"}},
		{"no cue needed", "756.4349.9214.00", []string{"CH_AHV:756.4349.9214.00"}},
		{"bad check digit", "AHV 756.9217.0769.84", nil},
		{"bad check digit compact", "AHV 7569217076986", nil},
		{"longer digit run", "ID 75692170769851234", nil},
		{"inside word", "abc7569217076985", nil},
		{"after hyphen", "AHV-756.9217.0769.85", []string{"CH_AHV:756.9217.0769.85"}},
		{"nbsp groups", "AHV 756\u00a09217\u202f0769 85", []string{"CH_AHV:756\u00a09217\u202f0769 85"}},
		{"spaced groups", "AHV 756 9217 0769 85", []string{"CH_AHV:756 9217 0769 85"}},
		{"letter after", "AHV 7569217076985é", nil},
		{"timestamp", "ms 1700000000123", nil},
		{"order number", "Bestellung 7561234 vom 12.03.2024", nil},
		{"version", "Version 756.1.2.3", nil},
	})
}

// TestUIDValid covers the mod 11 check of the Swiss UID. The valid numbers are
// published: CHE-100.155.212 and CHE-113.690.319 are the examples of the
// python-stdnum ch.uid module, and CHE-101.654.423 and CHE-102.753.938 are the
// UID entries of the German Wikipedia article on Swisscom. CHE-123.456.789 is
// the layout example of the German Wikipedia article on the UID, which marks
// it as not valid.
func TestUIDValid(t *testing.T) {
	t.Parallel()
	valid := []string{"CHE-100.155.212", "CHE-113.690.319", "CHE-101.654.423", "CHE-102.753.938", "CHE100155212", "CHE-100.155.212 MWST"}
	for _, v := range valid {
		if uidValid(v) != validPass {
			t.Errorf("uidValid(%q) rejected a published number", v)
		}
	}
	invalid := []string{"CHE-123.456.789", "CHE-100.155.213", "CHE-100.155.21", "CHE-100.155.2121"}
	for _, v := range invalid {
		if uidValid(v) != validFail {
			t.Errorf("uidValid(%q) accepted", v)
		}
	}
}

func TestRulesDetector_CHUID(t *testing.T) {
	t.Parallel()
	dachFindCases(t, []struct {
		name string
		text string
		want []string
	}{
		{"dotted", "UID: CHE-100.155.212 eingetragen", []string{"CH_UID:CHE-100.155.212"}},
		{"compact", "CHE100155212 ist die UID", []string{"CH_UID:CHE100155212"}},
		{"mwst suffix", "CHE-101.654.423 MWST", []string{"CH_UID:CHE-101.654.423 MWST"}},
		{"tva suffix", "TVA CHE-102.753.938 TVA", []string{"CH_UID:CHE-102.753.938 TVA"}},
		{"iva suffix", "CHE-113.690.319 IVA", []string{"CH_UID:CHE-113.690.319 IVA"}},
		{"unknown suffix stays out", "CHE-113.690.319 HRX", []string{"CH_UID:CHE-113.690.319"}},
		{"layout example is invalid", "Format CHE-123.456.789 gemaess UID", nil},
		{"bad check digit", "CHE-100.155.213", nil},
		{"inside word", "XCHE-100.155.212", nil},
		{"after hyphen", "VAT-CHE-100.155.212", []string{"CH_UID:CHE-100.155.212"}},
		{"nbsp groups", "CHE\u00a0100.155.212", []string{"CH_UID:CHE\u00a0100.155.212"}},
		{"non ascii letter after suffix", "CHE-100.155.212 MWSTé", []string{"CH_UID:CHE-100.155.212"}},
		{"letter after digits", "CHE-100.155.212é", nil},
		{"too many digits", "CHE-100.155.2121", nil},
		{"lower case prefix", "che-100.155.212", nil},
	})
}

// TestSVNRValid covers the check digit of the Austrian Versicherungsnummer.
// 1237 010180 is the worked example of the German Wikipedia article on the
// Sozialversicherungsnummer and the doctest of the python-stdnum at.vnr
// module; 1028 110433 is the example of the German Wikipedia article on the
// Versicherungsnummer (person born 11 April 1933). 4562 150295 is built with
// the algorithm described there (3, 7, 9, check digit, 5, 8, 4, 2, 1, 6).
func TestSVNRValid(t *testing.T) {
	t.Parallel()
	valid := []string{"1237 010180", "1237010180", "1028 110433", "4562 150295"}
	for _, v := range valid {
		if svnrValid(v) != validPass {
			t.Errorf("svnrValid(%q) rejected a valid number", v)
		}
	}
	invalid := []string{"2237 010180", "1238 010180", "0237 010180", "1237 000180", "1237 010080", "1237 01018", "1237 0101800", "1237 01018a", "1239 901980", "1237 013280", "1237 011380"}
	for _, v := range invalid {
		if svnrValid(v) != validFail {
			t.Errorf("svnrValid(%q) accepted", v)
		}
	}
}

func TestRulesDetector_ATSVNR(t *testing.T) {
	t.Parallel()
	dachFindCases(t, []struct {
		name string
		text string
		want []string
	}{
		{"spaced with cue", "SVNR: 1237 010180 laut e-card", []string{"AT_SVNR:1237 010180"}},
		{"compact with cue", "Sozialversicherungsnummer 1237010180", []string{"AT_SVNR:1237010180"}},
		{"other cue", "Versicherungsnummer 1028 110433 bitte", []string{"AT_SVNR:1028 110433"}},
		{"ecard cue", "Meine e-card Nummer ist 1237 010180", []string{"AT_SVNR:1237 010180"}},
		{"nbsp group", "SVNR: 1237\u00a0010180", []string{"AT_SVNR:1237\u00a0010180"}},
		{"narrow nbsp group", "SVNR: 1237\u202f010180", []string{"AT_SVNR:1237\u202f010180"}},
		{"impossible day and month", "SVNR: 1239 901980", nil},
		{"valid without cue", "Nummer 1237 010180 und 1237010180", nil},
		{"bad check digit with cue", "SVNR: 2237 010180", nil},
		{"impossible date with cue", "SVNR: 1237 000180", nil},
		{"unix timestamp with cue", "SV-Nummer ts 1700000000", nil},
		{"developer id", "SVNR Snowflake 1797729593348", nil},
		{"longer run", "SVNR 12370101801", nil},
		{"inside word", "SVNR x1237010180", nil},
		{"order number", "Bestellnummer 4711 081524 geliefert", nil},
	})
}
