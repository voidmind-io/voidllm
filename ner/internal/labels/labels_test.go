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
	def, bad := s.Resolve(nil)
	if bad != "" || def.Len() != 2 || !def.Has(Person) || !def.Has(Location) || def.Has(Date) {
		t.Fatalf("default = %v bad=%q", def.Sorted(), bad)
	}
	got, bad := s.Resolve([]string{Date, Person})
	if bad != "" || got.Len() != 2 {
		t.Fatalf("explicit = %v bad=%q", got.Sorted(), bad)
	}
	if _, bad := s.Resolve([]string{Person, Address}); bad != Address {
		t.Fatalf("unsupported = %q", bad)
	}
	none, bad := NewSet(Date).Resolve(nil)
	if bad != "" || none.Len() != 0 {
		t.Fatalf("no defaults available = %v", none.Sorted())
	}
}
