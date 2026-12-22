package piipolicy

import (
	"errors"
	"testing"
)

// ruleFamilies gives access to each rule family of a policy and of a result.
var ruleFamilies = []struct {
	field string
	set   func(r *RulesPolicy, v *bool)
	base  func(r *Rules, v bool)
	get   func(r Rules) bool
}{
	{"rules.checksums", func(r *RulesPolicy, v *bool) { r.Checksums = v }, func(r *Rules, v bool) { r.Checksums = v }, func(r Rules) bool { return r.Checksums }},
	{"rules.german_ids", func(r *RulesPolicy, v *bool) { r.GermanIDs = v }, func(r *Rules, v bool) { r.GermanIDs = v }, func(r Rules) bool { return r.GermanIDs }},
	{"rules.names", func(r *RulesPolicy, v *bool) { r.Names = v }, func(r *Rules, v bool) { r.Names = v }, func(r Rules) bool { return r.Names }},
	{"rules.ip_addresses", func(r *RulesPolicy, v *bool) { r.IPAddresses = v }, func(r *Rules, v bool) { r.IPAddresses = v }, func(r Rules) bool { return r.IPAddresses }},
}

// wantRejected fails unless err rejects field with code.
func wantRejected(t *testing.T, err error, code, field string) {
	t.Helper()
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != code || pe.Field != field {
		t.Errorf("err = %v, want %s on %s", err, code, field)
	}
}

func TestStoredSwitchOvertaken(t *testing.T) {
	t.Parallel()
	for _, family := range ruleFamilies {
		t.Run(family.field, func(t *testing.T) {
			t.Parallel()
			off := Policy{Rules: &RulesPolicy{}}
			family.set(off.Rules, ptr(false))
			on, relaxed := globalOn(), globalOn()
			family.base(&on.Rules, true)
			family.base(&relaxed.Rules, false)
			layer := &Layer{Policy: off}

			// Organization: the floor holds, a relaxed floor brings the
			// stored choice back.
			if err := ValidateOrg(on, off, off); err != nil {
				t.Errorf("unchanged org value: %v", err)
			}
			wantRejected(t, ValidateOrg(on, Policy{}, off), CodeFloor, family.field)
			same := Policy{Rules: &RulesPolicy{}}
			family.set(same.Rules, ptr(true))
			wantRejected(t, ValidateOrg(on, same, off), CodeFloor, family.field)
			if !family.get(Merge(on, layer, nil).Rules) {
				t.Error("stored org off lowered the global floor")
			}
			lifted := on
			lifted.Enabled = false
			if family.get(Merge(lifted, layer, nil).Rules) {
				t.Error("stored org off is not in effect without a floor")
			}

			// Team: the organization value holds whatever the team stored.
			orgEff := Merge(on, nil, nil)
			if err := ValidateTeam(orgEff, off, off); err != nil {
				t.Errorf("unchanged team value: %v", err)
			}
			wantRejected(t, ValidateTeam(orgEff, Policy{}, off), CodeTightenOnly, family.field)
			for _, g := range []Global{on, relaxed} {
				if got, parent := family.get(Merge(g, nil, layer).Rules), family.get(Merge(g, nil, nil).Rules); got != parent {
					t.Errorf("team off changed the result: %v, parent %v", got, parent)
				}
			}
		})
	}

	off := Policy{Enabled: ptr(false)}
	if err := ValidateOrg(globalOn(), off, off); err != nil {
		t.Errorf("unchanged org enabled: %v", err)
	}
	wantRejected(t, ValidateOrg(globalOn(), Policy{Enabled: ptr(true)}, off), CodeFloor, "enabled")
	orgEff := Merge(globalOn(), nil, nil)
	if err := ValidateTeam(orgEff, off, off); err != nil {
		t.Errorf("unchanged team enabled: %v", err)
	}
	wantRejected(t, ValidateTeam(orgEff, Policy{}, off), CodeTightenOnly, "enabled")
	layer := &Layer{Policy: off}
	if !Merge(globalOn(), layer, nil).Enabled || !Merge(globalOn(), nil, layer).Enabled {
		t.Error("a stored off switched PII off below the floor")
	}
}

func TestStoredThresholdOvertaken(t *testing.T) {
	t.Parallel()
	tests := []struct {
		field string
		ner   func(v float64) *NERPolicy
		get   func(n NER) float64
		// parent is the organization value after it overtook stored.
		parent, stored, changed, relaxed float64
	}{
		{"ner.min_score", func(v float64) *NERPolicy { return &NERPolicy{MinScore: ptr(v)} },
			func(n NER) float64 { return n.MinScore }, 0.5, 0.6, 0.55, 0.7},
		{"ner.common_word_min_score", func(v float64) *NERPolicy { return &NERPolicy{CommonWordMinScore: ptr(v)} },
			func(n NER) float64 { return n.CommonWordMinScore }, 0.7, 0.8, 0.75, 0.95},
	}
	for _, tt := range tests {
		t.Run(tt.field, func(t *testing.T) {
			t.Parallel()
			stored := Policy{NER: tt.ner(tt.stored)}
			team := &Layer{Policy: stored}
			org := &Layer{Policy: Policy{NER: tt.ner(tt.parent)}}
			orgEff := Merge(globalOn(), org, nil)

			if err := ValidateTeam(orgEff, stored, Policy{NER: tt.ner(tt.stored)}); err != nil {
				t.Errorf("unchanged value: %v", err)
			}
			wantRejected(t, ValidateTeam(orgEff, stored, Policy{NER: tt.ner(tt.changed)}), CodeTightenOnly, tt.field)
			wantRejected(t, ValidateTeam(orgEff, Policy{}, stored), CodeTightenOnly, tt.field)
			if got := tt.get(Merge(globalOn(), org, team).NER); got != tt.parent {
				t.Errorf("effective = %g, want the organization value %g", got, tt.parent)
			}
			relaxed := &Layer{Policy: Policy{NER: tt.ner(tt.relaxed)}}
			if got := tt.get(Merge(globalOn(), relaxed, team).NER); got != tt.stored {
				t.Errorf("after relaxing: effective = %g, want the stored %g", got, tt.stored)
			}
		})
	}
}

// TestTeamNeverWeakerThanParent covers every combination of thresholds, also
// those where one threshold pulls the other along.
func TestTeamNeverWeakerThanParent(t *testing.T) {
	t.Parallel()
	scores := []*float64{nil, ptr(0.1), ptr(0.5), ptr(0.7), ptr(1.0)}
	for _, orgMin := range scores {
		for _, orgCommon := range scores {
			org := &Layer{Policy: Policy{NER: &NERPolicy{MinScore: orgMin, CommonWordMinScore: orgCommon}}}
			parent := Merge(globalOn(), org, nil)
			for _, teamMin := range scores {
				for _, teamCommon := range scores {
					team := &Layer{Policy: Policy{NER: &NERPolicy{MinScore: teamMin, CommonWordMinScore: teamCommon}}}
					got := Merge(globalOn(), org, team)
					if got.NER.MinScore > parent.NER.MinScore || got.NER.CommonWordMinScore > parent.NER.CommonWordMinScore {
						t.Fatalf("team %+v over org %+v: %+v is weaker than %+v", team.Policy.ner(), org.Policy.ner(), got.NER, parent.NER)
					}
				}
			}
		}
	}
}

func TestStoredValueDoesNotOpenReservedFields(t *testing.T) {
	t.Parallel()
	orgEff := Merge(globalOn(), nil, nil)
	reserved := Policy{NeverMask: []string{"x"}}
	wantRejected(t, ValidateTeam(orgEff, reserved, reserved), CodeTightenOnly, "never_mask")
	context := Policy{NER: &NERPolicy{ContextRule: ptr(true)}}
	wantRejected(t, ValidateTeam(orgEff, context, context), CodeTightenOnly, "ner.context_rule")
}
