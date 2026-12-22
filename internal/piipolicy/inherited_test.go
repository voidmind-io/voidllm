package piipolicy

import (
	"slices"
	"testing"
)

func TestMergeKeepsSelectionsOfTheLevelsAbove(t *testing.T) {
	t.Parallel()

	yes, no := true, false
	layer := func(r RulesPolicy) *Layer { return &Layer{Policy: Policy{Rules: &r}, Version: 1} }
	floor := Global{Enabled: true}
	defaults := Global{Rules: Rules{Checksums: true, GermanIDs: true}}

	tests := []struct {
		name      string
		global    Global
		org, team *Layer
		want      []Rules
	}{
		{name: "global only", global: floor},
		{name: "names only add", global: floor, org: layer(RulesPolicy{Names: &yes})},
		{
			name: "organization turns a family on", global: floor,
			org:  layer(RulesPolicy{Checksums: &yes}),
			want: []Rules{{}},
		},
		{
			name: "team turns a family on", global: floor,
			org:  layer(RulesPolicy{Checksums: &yes}),
			team: layer(RulesPolicy{GermanIDs: &yes}),
			want: []Rules{{}, {Checksums: true}},
		},
		{
			name: "team without organization policy", global: floor,
			team: layer(RulesPolicy{IPAddresses: &yes}),
			want: []Rules{{}},
		},
		{
			name: "organization replaces the defaults while off globally", global: defaults,
			org: layer(RulesPolicy{Checksums: &no, GermanIDs: &no}),
		},
		{
			name: "team below an organization that loosened", global: defaults,
			org:  layer(RulesPolicy{Checksums: &no}),
			team: layer(RulesPolicy{Checksums: &yes}),
			want: []Rules{{GermanIDs: true}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eff := Merge(tc.global, tc.org, tc.team)
			if got := eff.Inherited.List(); !slices.Equal(got, tc.want) {
				t.Errorf("Inherited = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestFingerprintCoversInheritedSelections checks two policies with the same
// switches but a different history never share cached work.
func TestFingerprintCoversInheritedSelections(t *testing.T) {
	t.Parallel()

	yes := true
	turnedOn := Merge(Global{Enabled: true},
		&Layer{Policy: Policy{Rules: &RulesPolicy{Checksums: &yes}}, Version: 1}, nil)
	global := Merge(Global{Enabled: true, Rules: Rules{Checksums: true}},
		&Layer{Policy: Policy{}, Version: 1}, nil)

	if turnedOn.Rules != global.Rules {
		t.Fatalf("rules differ: %+v and %+v", turnedOn.Rules, global.Rules)
	}
	if turnedOn.Fingerprint() == global.Fingerprint() {
		t.Error("equal fingerprints for different matching")
	}
	if !turnedOn.View(false).CardDigitRuns || global.View(false).CardDigitRuns {
		t.Error("CardDigitRuns does not follow the inherited selection")
	}
}
