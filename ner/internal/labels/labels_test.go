package labels

import "testing"

func TestFromNative(t *testing.T) {
	for in, want := range map[string]string{"PER": Person, "LOC": Location, "ORG": Org, "private_address": Address, "DATE": Date} {
		if got, ok := FromNative(in); !ok || got != want {
			t.Errorf("FromNative(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
	if _, ok := FromNative("MISC"); ok {
		t.Error("MISC must not map")
	}
}

func TestSplitTag(t *testing.T) {
	for _, tt := range []struct{ in, p, n string }{
		{"B-PER", "B", "PER"}, {"I-LOC", "I", "LOC"}, {"E-ORG", "E", "ORG"}, {"PER", "I", "PER"}, {"private_person", "I", "private_person"},
	} {
		if p, n := SplitTag(tt.in); p != tt.p || n != tt.n {
			t.Errorf("SplitTag(%q) = %q,%q", tt.in, p, n)
		}
	}
}

func TestPromptRoundTrip(t *testing.T) {
	for _, l := range PromptLabels() {
		p, ok := Prompt(l)
		if !ok {
			t.Fatalf("no prompt for %s", l)
		}
		if back, ok := FromPrompt(p); !ok || back != l {
			t.Fatalf("FromPrompt(%q) = %q", p, back)
		}
	}
}

func TestResolve(t *testing.T) {
	s := NewSet(Person, Location, Date)
	def, _, ok := s.Resolve(nil)
	if !ok || def.Len() != 2 || !def.Has(Person) || !def.Has(Location) || def.Has(Date) {
		t.Fatalf("default = %v", def.Sorted())
	}
	got, _, ok := s.Resolve([]string{Date, Person})
	if !ok || got.Len() != 2 {
		t.Fatalf("explicit = %v", got.Sorted())
	}
	if _, bad, ok := s.Resolve([]string{Person, Address}); ok || bad != Address {
		t.Fatalf("unsupported = %q %v", bad, ok)
	}
	if _, _, ok := s.Resolve([]string{""}); ok {
		t.Fatal("the empty label must be unsupported")
	}
	none, _, ok := NewSet(Date).Resolve(nil)
	if !ok || none.Len() != 0 {
		t.Fatalf("no defaults available = %v", none.Sorted())
	}
}
