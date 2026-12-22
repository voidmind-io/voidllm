package pii

import (
	"reflect"
	"testing"
)

func TestFilterCounts(t *testing.T) {
	t.Parallel()

	d, err := NewRegexDetector(DefaultPatterns())
	if err != nil {
		t.Fatalf("NewRegexDetector: %v", err)
	}
	f := NewEngine([]byte("counts-test-secret-0123456789abc"), []Detector{d}).NewFilter("org-1")
	if got := f.Counts(); got.Total() != 0 {
		t.Fatalf("fresh filter has counts: %v", got)
	}
	body := `{"model":"m","messages":[` +
		`{"role":"user","content":"mail Jane@Example.com and jane@example.com or bob@example.org"},` +
		`{"role":"user","content":"iban DE89370400440532013000 again jane@example.com"}]}`
	if _, err := f.AnonymizeJSON([]byte(body)); err != nil {
		t.Fatalf("AnonymizeJSON: %v", err)
	}
	got := f.Counts()
	if got[TypeEmail] != 4 {
		t.Errorf("email count = %d, want 4 (repeats counted)", got[TypeEmail])
	}
	if got[TypeIBAN] != 1 {
		t.Errorf("iban count = %d, want 1", got[TypeIBAN])
	}
	if got.Total() != 5 {
		t.Errorf("total = %d, want 5 (%v)", got.Total(), got)
	}
	// Three unique values were replaced, but four email spans.
	if n := len(f.Replacements()); n != 3 {
		t.Errorf("replacements = %d, want 3", n)
	}
}

func TestFilterCountsClean(t *testing.T) {
	t.Parallel()

	d, err := NewRegexDetector(DefaultPatterns())
	if err != nil {
		t.Fatalf("NewRegexDetector: %v", err)
	}
	f := NewEngine([]byte("counts-test-secret-0123456789abc"), []Detector{d}).NewFilter("org-1")
	if _, err := f.AnonymizeJSON([]byte(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`)); err != nil {
		t.Fatalf("AnonymizeJSON: %v", err)
	}
	if got := f.Counts(); got.Total() != 0 {
		t.Errorf("counts = %v, want none", got)
	}
}

func TestClassifyType(t *testing.T) {
	t.Parallel()

	tests := map[string]Type{
		"NAME": TypeName, "PERSON": TypeName, "CITY": TypeLocation, "LOCATION": TypeLocation,
		"ORG": TypeOrg, "DE_VAT_ID": TypeTaxID, "CH_AHV": TypeNationalID, "CUSTOM": TypeCustom,
		"IP_ADDRESS": TypeIPAddress, "DE_KFZ": TypeOther, "whatever": TypeOther, "": TypeOther,
	}
	for label, want := range tests {
		if got := classifyType(label); got != want {
			t.Errorf("classifyType(%q) = %v, want %v", label, got, want)
		}
	}
	for ty := Type(0); ty < NumTypes; ty++ {
		parsed, ok := ParseType(ty.String())
		if !ok || !reflect.DeepEqual(parsed, ty) {
			t.Errorf("ParseType(%q) = %v, %v", ty.String(), parsed, ok)
		}
	}
	if _, ok := ParseType("nope"); ok {
		t.Error("ParseType accepted an unknown label")
	}
}
