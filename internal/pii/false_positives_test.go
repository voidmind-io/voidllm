package pii

import (
	"strings"
	"testing"
)

func TestGazetteerShortAbbreviationsExactCase(t *testing.T) {
	t.Parallel()
	d, err := NewGazetteerDetector([]Gazetteer{{
		Name: "forms", Type: "ORG",
		Terms: []string{"AB", "AG", "Oy", "Ltd", "Inc", "mbH", "Jan", "Ulm", "SE", "SA", "GmbH"},
	}}, GazetteerOptions{CaseInsensitive: true})
	if err != nil {
		t.Fatalf("NewGazetteerDetector: %v", err)
	}
	tests := []struct {
		text string
		want int
	}{
		{"Der Zug fährt ab 8 Uhr", 0},
		{"Volvo AB", 1},
		{"Siemens AG", 1},
		{"Nokia Oy", 1},
		{"das ag und oy", 1},
		{"Acme gmbh", 1},
		{"Acme GMBH", 1},
		{"JAN", 1},
		{"ULM", 1},
		{"ACME LTD", 1},
		{"ACME INC", 1},
		{"Acme MBH", 1},
		{"NOKIA OY", 1},
		{"ab 8 Uhr, se und sa", 0},
	}
	for _, tt := range tests {
		spans, err := d.Find(tt.text)
		if err != nil {
			t.Fatalf("Find(%q): %v", tt.text, err)
		}
		if len(spans) != tt.want {
			t.Errorf("Find(%q) = %d spans, want %d", tt.text, len(spans), tt.want)
		}
	}
}

func TestGazetteerExactCaseDoesNotInflateCap(t *testing.T) {
	t.Parallel()
	d, err := NewGazetteerDetector([]Gazetteer{{
		Name: "forms", Type: "ORG", Terms: []string{"AB", "AG", "SE"},
	}}, GazetteerOptions{CaseInsensitive: true})
	if err != nil {
		t.Fatalf("NewGazetteerDetector: %v", err)
	}
	spans, err := d.Find(strings.Repeat("ab ", maxGazetteerMatches/2+1))
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(spans) != 0 {
		t.Errorf("got %d spans, want 0", len(spans))
	}
}

func TestPhoneFalsePositives(t *testing.T) {
	t.Parallel()
	d, err := NewRulesDetector(RulesOptions{})
	if err != nil {
		t.Fatalf("NewRulesDetector: %v", err)
	}
	tests := []struct {
		text string
		want bool
	}{
		{"00000000000", false},
		{"0000012345678", false},
		{"Summe 1234567,0000000", false},
		{"Wert 0.0000123456789", false},
		{"0170 1234567", true},
		{"+49 170 1234567", true},
		{"0049 170 1234567", true},
		{"00 49 170 1234567", true},
		{"030 12345678", true},
		{"Tel. 030/1234567,89", true},
		{"Tel. 044 668 18 00.123", true},
		{"1.+49 30 1234567", true},
		{"Ruf 0170 1234567.", true},
		{"Tel. 030 12345678, bitte", true},
		{"Tel. 0170 1234567", true},
		{"Nr. 030 12345678", true},
		{"00  41 446681800", true},
		{"00  43 12345678", true},
		{"00/49 170 1234567", true},
		{"0001 1234567890", false},
		{"030123456,040123456", true},
		{"030123456, 040123456", true},
	}
	for _, tt := range tests {
		spans, err := d.Find(tt.text)
		if err != nil {
			t.Fatalf("Find(%q): %v", tt.text, err)
		}
		got := false
		for _, s := range spans {
			if s.Type == "PHONE" {
				got = true
			}
		}
		if got != tt.want {
			t.Errorf("Find(%q) phone = %v, want %v", tt.text, got, tt.want)
		}
	}
}
