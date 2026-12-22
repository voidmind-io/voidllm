package pii

import (
	"math/rand/v2"
	"slices"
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
	// A license plate an IP address overlaps.
	"Kennzeichen B AB 2001:db8::1",
}

// levelCorpus returns texts that hold every fragment on its own and random
// neighbours of fragments, some of them joined without a space.
func levelCorpus() []string {
	texts := append([]string(nil), levelFragments...)
	rng := rand.New(rand.NewPCG(1, 2))
	separators := []string{" ", " ", "", ": ", "/", "-", "."}
	for range 120 {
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

// levelResult is what one family selection does with the corpus: the bytes it
// masks and, per text, what a check of verbatim text or of a number refuses.
type levelResult struct {
	masked [][]bool
	// text is a structured hit other than an IP address, card a payment card
	// number and number any hit, which refuses a number under a cued key.
	text, card, number []bool
}

// runLevel builds the rules detector of opts and runs it over texts.
func runLevel(t *testing.T, opts RulesOptions, texts []string) levelResult {
	t.Helper()
	rules, err := NewRulesDetector(opts)
	if err != nil {
		t.Fatalf("NewRulesDetector: %v", err)
	}
	r := levelResult{masked: maskedBytes(t, []Detector{rules}, texts)}
	for _, text := range texts {
		spans, err := structuredSpans([]Detector{rules}, text)
		if err != nil {
			t.Fatalf("structuredSpans: %v", err)
		}
		has := func(match func(string) bool) bool {
			return slices.ContainsFunc(spans, func(s Span) bool { return match(s.Type) })
		}
		r.text = append(r.text, has(func(typ string) bool { return typ != "IP_ADDRESS" }))
		r.card = append(r.card, has(func(typ string) bool { return typ == "CREDIT_CARD" }))
		r.number = append(r.number, len(spans) > 0)
	}
	return r
}

// TestPolicyLevelsOnlyAddMatches checks, for every combination of families at
// the global, organization and team level, that everything a level masks is
// masked by the level below it, and that everything it refuses is refused
// there. The one exception is an organization policy while PII is off globally,
// which replaces the global defaults.
func TestPolicyLevelsOnlyAddMatches(t *testing.T) {
	t.Parallel()

	texts := levelCorpus()
	names, err := NewNameDetector(nil)
	if err != nil {
		t.Fatalf("NewNameDetector: %v", err)
	}
	// Name rules only ever add matches and take no part in a refusal, so they
	// run once and the rules detector once per selection without them.
	named := maskedBytes(t, []Detector{names}, texts)
	results := map[RulesOptions]levelResult{}
	optionsOf := func(e *piipolicy.Effective) RulesOptions {
		return RulesOptions{
			Checksums: e.Rules.Checksums, GermanIDs: e.Rules.GermanIDs,
			IPAddresses: e.Rules.IPAddresses, Inherited: e.Inherited,
		}
	}
	result := func(opts RulesOptions) levelResult {
		r, ok := results[opts]
		if !ok {
			r = runLevel(t, opts, texts)
			results[opts] = r
		}
		return r
	}

	type level struct {
		rules RulesOptions
		names bool
	}
	type pair struct{ parent, child level }
	checked := map[pair]bool{}
	check := func(name string, parent, child *piipolicy.Effective) {
		p := pair{level{optionsOf(parent), parent.Rules.Names}, level{optionsOf(child), child.Rules.Names}}
		if checked[p] {
			return
		}
		checked[p] = true
		above, below := result(p.parent.rules), result(p.child.rules)
		fail := func(what, text string) {
			t.Errorf("%s level: parent %+v, child %+v: %s of %q is lost", name, p.parent, p.child, what, text)
		}
		for i, text := range texts {
			for k := range text {
				masked := above.masked[i][k] || p.parent.names && named[i][k]
				if masked && !below.masked[i][k] && (!p.child.names || !named[i][k]) {
					fail("a masked byte", text)
					return
				}
			}
			switch {
			case above.text[i] && !below.text[i]:
				fail("the refusal of verbatim text", text)
			case above.card[i] && !below.card[i]:
				fail("the refusal of a number", text)
			case above.number[i] && !below.number[i]:
				fail("the refusal of a number under a cued key", text)
			default:
				continue
			}
			return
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
