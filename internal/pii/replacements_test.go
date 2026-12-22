package pii

import "testing"

func TestFilterReplacements(t *testing.T) {
	t.Parallel()

	d, err := NewRegexDetector(DefaultPatterns())
	if err != nil {
		t.Fatalf("NewRegexDetector: %v", err)
	}
	f := NewEngine([]byte("replacements-test-secret-32-byte"), []Detector{d}).NewFilter("org-1")
	if got := f.Replacements(); len(got) != 0 {
		t.Fatalf("fresh filter has replacements: %+v", got)
	}
	out, err := f.AnonymizeJSON([]byte(`{"model":"m","messages":[{"role":"user","content":"mail Jane@Example.com and jane@example.com"}]}`))
	if err != nil {
		t.Fatalf("AnonymizeJSON: %v", err)
	}
	got := f.Replacements()
	if len(got) != 1 {
		t.Fatalf("replacements = %+v, want one", got)
	}
	r := got[0]
	if r.Type != "EMAIL" || r.Original != "Jane@Example.com" || r.Pseudonym == "" {
		t.Errorf("replacement = %+v", r)
	}
	if want := pseudonym([]byte("replacements-test-secret-32-byte"), "org-1", "EMAIL", "jane@example.com"); r.Pseudonym != want {
		t.Errorf("pseudonym = %q, want %q", r.Pseudonym, want)
	}
	if len(out) == 0 {
		t.Error("empty output")
	}

	got[0].Original = "changed"
	if f.Replacements()[0].Original != "Jane@Example.com" {
		t.Error("the returned slice aliases filter state")
	}
}
