package pii

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// levelFragments are values the families disagree about: numbers that pass or
// fail a check, with and without cue words, and shapes that overlap.
var levelFragments = []string{
	"4111111111111111", "4111111111111112", "4111 1111 1111 1111", "4111 1111 1111 1112",
	"1234567812345678", "1700000000000", "9999999999999999999",
	"12345678901", "86095742719", "65929970489", "01234567890", "5133081508159",
	"Steuer-ID", "Kreditkarte", "Kennzeichen", "Personalausweis", "Krankenversichertennummer",
	"Steuernummer", "Rentenversicherungsnummer", "PLZ", "Telefon", "BIC",
	"DE89370400440532013000", "DE12345678901234567890", "DE89 3704 0044 0532 0130 00",
	"181/815/08155", "HH AB 1234", "T22000129", "65170839J003", "A123456789", "756.9217.0769.85",
	"+49 30 12345678", "030/1234567", "(212) 555-1234", "0170 12345678901",
	"192.168.100.200", "2001:db8::1", "10115", "DE123456789", "a@b.example",
}

// levelCorpus returns texts that hold every fragment on its own and random
// neighbours of fragments, some of them joined without a space.
func levelCorpus() []string {
	texts := append([]string(nil), levelFragments...)
	rng := rand.New(rand.NewPCG(1, 2))
	separators := []string{" ", " ", "", ": ", "/", "-", "."}
	for range 250 {
		var b strings.Builder
		for range 2 + rng.IntN(4) {
			b.WriteString(levelFragments[rng.IntN(len(levelFragments))])
			b.WriteString(separators[rng.IntN(len(separators))])
		}
		texts = append(texts, b.String())
	}
	return texts
}

// maskedBytes runs detectors over every text and marks the bytes they report.
func maskedBytes(t *testing.T, detectors []Detector, texts []string) [][]bool {
	t.Helper()
	out := make([][]bool, len(texts))
	for i, text := range texts {
		out[i] = make([]bool, len(text))
		for _, d := range detectors {
			spans, err := d.Find(text)
			if err != nil {
				t.Fatalf("Find: %v", err)
			}
			for _, s := range spans {
				for k := s.Start; k < s.End; k++ {
					out[i][k] = true
				}
			}
		}
	}
	return out
}

// TestPolicyLevelsOnlyAddMatches checks, for every combination of families at
// the global, organization and team level, that everything a level masks is
// masked by the level below it. The one exception is an organization policy
// while PII is off globally, which replaces the global defaults.
func TestPolicyLevelsOnlyAddMatches(t *testing.T) {
	t.Parallel()

	texts := levelCorpus()
	masked := map[Families][][]bool{}
	coverage := func(e *piipolicy.Effective) [][]bool {
		f := Families{
			Checksums: e.Rules.Checksums, GermanIDs: e.Rules.GermanIDs, Names: e.Rules.Names,
			IPAddresses: e.Rules.IPAddresses, Inherited: e.Inherited,
		}
		if m, ok := masked[f]; ok {
			return m
		}
		rules, err := NewRulesDetector(RulesOptions{
			Checksums: f.Checksums, GermanIDs: f.GermanIDs, IPAddresses: f.IPAddresses, Inherited: f.Inherited,
		})
		if err != nil {
			t.Fatalf("NewRulesDetector: %v", err)
		}
		detectors := []Detector{rules}
		if f.Names {
			names, err := NewNameDetector(nil)
			if err != nil {
				t.Fatalf("NewNameDetector: %v", err)
			}
			detectors = append(detectors, names)
		}
		masked[f] = maskedBytes(t, detectors, texts)
		return masked[f]
	}

	type pair struct{ parent, child Families }
	checked := map[pair]bool{}
	familiesOf := func(e *piipolicy.Effective) Families {
		return Families{
			Checksums: e.Rules.Checksums, GermanIDs: e.Rules.GermanIDs, Names: e.Rules.Names,
			IPAddresses: e.Rules.IPAddresses, Inherited: e.Inherited,
		}
	}
	check := func(level string, parent, child *piipolicy.Effective) {
		p := pair{familiesOf(parent), familiesOf(child)}
		if checked[p] {
			return
		}
		checked[p] = true
		above, below := coverage(parent), coverage(child)
		for i := range texts {
			for k := range above[i] {
				if above[i][k] && !below[i][k] {
					t.Errorf("%s level: parent %+v, child %+v: byte %d of %q is no longer masked",
						level, p.parent, p.child, k, texts[i])
					return
				}
			}
		}
	}

	rules := func(n int) piipolicy.Rules {
		return piipolicy.Rules{Checksums: n&1 != 0, GermanIDs: n&2 != 0, Names: n&4 != 0, IPAddresses: n&8 != 0}
	}
	// orgChoice leaves a family unset, turns it on or turns it off.
	orgChoice := func(n int) *piipolicy.Layer {
		var choices [4]*bool
		for i := range choices {
			switch n % 3 {
			case 1:
				on := true
				choices[i] = &on
			case 2:
				off := false
				choices[i] = &off
			}
			n /= 3
		}
		return &piipolicy.Layer{Version: 1, Policy: piipolicy.Policy{Rules: &piipolicy.RulesPolicy{
			Checksums: choices[0], GermanIDs: choices[1], Names: choices[2], IPAddresses: choices[3],
		}}}
	}
	teamChoice := func(n int) *piipolicy.Layer {
		on := func(bit int) *bool {
			if n&bit == 0 {
				return nil
			}
			v := true
			return &v
		}
		return &piipolicy.Layer{Version: 1, Policy: piipolicy.Policy{Rules: &piipolicy.RulesPolicy{
			Checksums: on(1), GermanIDs: on(2), Names: on(4), IPAddresses: on(8),
		}}}
	}

	for _, enabled := range []bool{true, false} {
		for g := range 16 {
			global := piipolicy.Global{Enabled: enabled, Rules: rules(g)}
			base := piipolicy.GlobalEffective(global)
			for o := range 81 {
				org := orgChoice(o)
				orgEff := piipolicy.Merge(global, org, nil)
				if enabled {
					check("organization", base, orgEff)
				}
				for tm := range 16 {
					team := teamChoice(tm)
					check("team", orgEff, piipolicy.Merge(global, org, team))
					if o == 0 {
						check("team without organization policy", base, piipolicy.Merge(global, nil, team))
					}
				}
				if t.Failed() {
					return
				}
			}
		}
	}
}
