// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package piipolicy

import "testing"

func TestCompare(t *testing.T) {
	t.Parallel()

	yes, no := true, false
	low, mid, high := 0.3, 0.5, 0.8
	g := Global{Rules: Rules{Names: true}, NER: NER{MinScore: mid, CommonWordMinScore: 0.9, ContextRule: true}}
	term := func(s string) []Term { return []Term{{Term: s, Type: TypeCustom}} }

	for _, tc := range []struct {
		name          string
		before, after Policy
		want          Direction
	}{
		{"nothing", Policy{}, Policy{}, DirectionNone},
		{"restating the inherited value", Policy{}, Policy{Rules: &RulesPolicy{Names: &yes}}, DirectionNone},
		{"case of a term", Policy{AlwaysMask: term("Abc")}, Policy{AlwaysMask: term("ABC")}, DirectionNone},
		{"enable", Policy{}, Policy{Enabled: &yes}, DirectionTightened},
		{"disable", Policy{Enabled: &yes}, Policy{Enabled: &no}, DirectionLoosened},
		{"rule on", Policy{}, Policy{Rules: &RulesPolicy{IPAddresses: &yes}}, DirectionTightened},
		{"replaced default turned off", Policy{}, Policy{Rules: &RulesPolicy{Names: &no}}, DirectionLoosened},
		{"term added", Policy{}, Policy{AlwaysMask: term("a b")}, DirectionTightened},
		{"term removed", Policy{AlwaysMask: term("a b")}, Policy{}, DirectionLoosened},
		{"term replaced", Policy{AlwaysMask: term("a")}, Policy{AlwaysMask: term("b")}, DirectionBoth},
		{"never_mask added", Policy{}, Policy{NeverMask: []string{"x"}}, DirectionLoosened},
		{"never_mask removed", Policy{NeverMask: []string{"x"}}, Policy{}, DirectionTightened},
		{"score lowered", Policy{}, Policy{NER: &NERPolicy{MinScore: &low}}, DirectionTightened},
		{"score raised", Policy{}, Policy{NER: &NERPolicy{MinScore: &high}}, DirectionLoosened},
		{"context rule off", Policy{}, Policy{NER: &NERPolicy{ContextRule: &no}}, DirectionTightened},
		{"context rule on", Policy{NER: &NERPolicy{ContextRule: &no}}, Policy{}, DirectionLoosened},
		{"mixed", Policy{}, Policy{Enabled: &yes, NeverMask: []string{"x"}}, DirectionBoth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Compare(Merge(g, &Layer{Policy: tc.before}, nil), Merge(g, &Layer{Policy: tc.after}, nil))
			if got != tc.want {
				t.Errorf("Compare = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDiffTermsAndWords(t *testing.T) {
	t.Parallel()

	before := []Term{{Term: "a", Type: TypeName}, {Term: "b", Type: TypeOrg}}
	after := []Term{{Term: "A", Type: TypeName}, {Term: "b", Type: TypeCustom}, {Term: "c", Type: TypeOrg}}
	if added, removed := DiffTerms(before, after); added != 2 || removed != 1 {
		t.Errorf("DiffTerms = +%d -%d, want +2 -1", added, removed)
	}
	if added, removed := DiffWords([]string{"x", "y"}, []string{"X", "z", "z"}); added != 1 || removed != 1 {
		t.Errorf("DiffWords = +%d -%d, want +1 -1", added, removed)
	}
}

func TestCompareTeam(t *testing.T) {
	t.Parallel()
	on := Effective{Enabled: true, Rules: Rules{Checksums: true}}
	onMore := Effective{Enabled: true, Rules: Rules{Checksums: true, IPAddresses: true}}
	off := Effective{Rules: Rules{Checksums: true}}
	offMore := Effective{Rules: Rules{Checksums: true, IPAddresses: true}}
	for _, tc := range []struct {
		name          string
		before, after Effective
		want          Direction
	}{
		{"off stays off", off, offMore, DirectionNone},
		{"off stays off, less", offMore, off, DirectionNone},
		{"switched off with more rules", on, offMore, DirectionLoosened},
		{"switched on with fewer rules", offMore, on, DirectionTightened},
		{"on stays on", on, onMore, DirectionTightened},
		{"on stays on, less", onMore, on, DirectionLoosened},
		{"unchanged", on, on, DirectionNone},
	} {
		if got := CompareTeam(&tc.before, &tc.after); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
