package admin

import "testing"

func TestEffectiveRegistration(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"": "auto", "auto": "auto", "cimd": "cimd", "dcr": "dcr"} {
		if got := effectiveRegistration(in); got != want {
			t.Errorf("effectiveRegistration(%q) = %q, want %q", in, got, want)
		}
	}
	for _, v := range []string{"auto", "cimd", "dcr"} {
		if !validClientRegistration(v) {
			t.Errorf("validClientRegistration(%q) = false", v)
		}
	}
	for _, v := range []string{"", "bogus", "AUTO", "manual"} {
		if validClientRegistration(v) {
			t.Errorf("validClientRegistration(%q) = true", v)
		}
	}
}
