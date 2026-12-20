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
		{"after hyphen", "ID-7569217076985", nil},
		{"timestamp", "ms 1700000000123", nil},
		{"order number", "Bestellung 7561234 vom 12.03.2024", nil},
		{"version", "Version 756.1.2.3", nil},
	})
}
