package pii

import "testing"

func TestGazetteerShortAbbreviationsExactCase(t *testing.T) {
	t.Parallel()
	d, err := NewGazetteerDetector([]Gazetteer{{
		Name: "forms", Type: "ORG",
		Terms: []string{"AB", "AG", "Oy", "GmbH", "se"},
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
		{"das ag und oy", 0},
		{"Acme gmbh", 1},
		{"Acme GMBH", 1},
		{"Das ist se", 1},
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
