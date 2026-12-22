package piipolicy

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func globalOn() Global {
	return Global{
		Enabled: true,
		Rules:   Rules{Checksums: true, GermanIDs: true, Names: true, IPAddresses: false},
		NER:     NER{MinScore: 0.5, CommonWordMinScore: 0.9, ContextRule: true},
	}
}

func globalOff() Global {
	g := globalOn()
	g.Enabled = false
	return g
}

func TestMerge(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		g     Global
		org   *Policy
		team  *Policy
		check func(t *testing.T, e *Effective)
	}{
		{
			name: "global only",
			g:    globalOn(),
			check: func(t *testing.T, e *Effective) {
				if !e.Enabled || e.Scope != ScopeGlobal || !e.Rules.Checksums || e.Rules.IPAddresses {
					t.Errorf("effective = %+v", e)
				}
			},
		},
		{
			name: "global off nothing set stays off",
			g:    globalOff(),
			check: func(t *testing.T, e *Effective) {
				if e.Enabled {
					t.Error("PII must stay off when nothing enables it")
				}
			},
		},
		{
			name: "org turns on when global off",
			g:    globalOff(),
			org:  &Policy{Enabled: ptr(true)},
			check: func(t *testing.T, e *Effective) {
				if !e.Enabled || e.Scope != ScopeOrg {
					t.Errorf("effective = %+v", e)
				}
			},
		},
		{
			name: "org cannot turn off when global on",
			g:    globalOn(),
			org:  &Policy{Enabled: ptr(false)},
			check: func(t *testing.T, e *Effective) {
				if !e.Enabled {
					t.Error("global floor violated")
				}
			},
		},
		{
			name: "org cannot turn off a global rule family",
			g:    globalOn(),
			org:  &Policy{Rules: &RulesPolicy{Checksums: ptr(false), IPAddresses: ptr(true)}},
			check: func(t *testing.T, e *Effective) {
				if !e.Rules.Checksums || !e.Rules.IPAddresses {
					t.Errorf("rules = %+v", e.Rules)
				}
			},
		},
		{
			name: "org selects families freely when global off",
			g:    globalOff(),
			org:  &Policy{Enabled: ptr(true), Rules: &RulesPolicy{Checksums: ptr(false), IPAddresses: ptr(true)}},
			check: func(t *testing.T, e *Effective) {
				if e.Rules.Checksums || !e.Rules.IPAddresses || !e.Rules.GermanIDs {
					t.Errorf("rules = %+v", e.Rules)
				}
			},
		},
		{
			name: "org loosens thresholds and context rule",
			g:    globalOn(),
			org: &Policy{NER: &NERPolicy{
				MinScore: ptr(0.8), CommonWordMinScore: ptr(0.95), ContextRule: ptr(false),
			}},
			check: func(t *testing.T, e *Effective) {
				if e.NER.MinScore != 0.8 || e.NER.CommonWordMinScore != 0.95 || e.NER.ContextRule {
					t.Errorf("ner = %+v", e.NER)
				}
			},
		},
		{
			name: "team lowers threshold",
			g:    globalOn(),
			org:  &Policy{NER: &NERPolicy{MinScore: ptr(0.7)}},
			team: &Policy{NER: &NERPolicy{MinScore: ptr(0.4)}},
			check: func(t *testing.T, e *Effective) {
				if e.NER.MinScore != 0.4 || e.Scope != ScopeTeam {
					t.Errorf("effective = %+v", e)
				}
			},
		},
		{
			name: "team threshold above org is ignored by the merge",
			g:    globalOn(),
			org:  &Policy{NER: &NERPolicy{MinScore: ptr(0.7)}},
			team: &Policy{NER: &NERPolicy{MinScore: ptr(0.9)}},
			check: func(t *testing.T, e *Effective) {
				if e.NER.MinScore != 0.7 {
					t.Errorf("min score = %v, want 0.7", e.NER.MinScore)
				}
			},
		},
		{
			name: "org later tightens a stored team threshold",
			g:    globalOn(),
			org:  &Policy{NER: &NERPolicy{MinScore: ptr(0.3)}},
			team: &Policy{NER: &NERPolicy{MinScore: ptr(0.6)}},
			check: func(t *testing.T, e *Effective) {
				if e.NER.MinScore != 0.3 {
					t.Errorf("a team can never loosen: min score = %v, want 0.3", e.NER.MinScore)
				}
			},
		},
		{
			name: "team never_mask and context_rule are ignored",
			g:    globalOn(),
			team: &Policy{NeverMask: []string{"Acme"}, NER: &NERPolicy{ContextRule: ptr(false)}},
			check: func(t *testing.T, e *Effective) {
				if len(e.NeverMask) != 0 || !e.NER.ContextRule {
					t.Errorf("effective = %+v", e)
				}
			},
		},
		{
			name: "team turns on PII and rules",
			g:    globalOff(),
			team: &Policy{Enabled: ptr(true), Rules: &RulesPolicy{IPAddresses: ptr(true)}},
			check: func(t *testing.T, e *Effective) {
				if !e.Enabled || !e.Rules.IPAddresses {
					t.Errorf("effective = %+v", e)
				}
			},
		},
		{
			name: "team false values never loosen",
			g:    globalOn(),
			team: &Policy{Enabled: ptr(false), Rules: &RulesPolicy{Names: ptr(false)}},
			check: func(t *testing.T, e *Effective) {
				if !e.Enabled || !e.Rules.Names {
					t.Errorf("effective = %+v", e)
				}
			},
		},
		{
			name: "always_mask is additive and deduplicated",
			g:    globalOn(),
			org:  &Policy{AlwaysMask: []Term{{Term: "Falke", Type: TypeCustom}}},
			team: &Policy{AlwaysMask: []Term{{Term: "falke", Type: TypeCustom}, {Term: "Bremen", Type: TypeLocation}}},
			check: func(t *testing.T, e *Effective) {
				if len(e.AlwaysMask) != 2 {
					t.Errorf("always_mask = %+v", e.AlwaysMask)
				}
			},
		},
		{
			name: "never_mask comes from global and org",
			g:    func() Global { g := globalOn(); g.NeverMask = []string{"Eins"}; return g }(),
			org:  &Policy{NeverMask: []string{"Zwei"}},
			team: &Policy{NeverMask: []string{"Drei"}},
			check: func(t *testing.T, e *Effective) {
				if strings.Join(e.NeverMask, ",") != "Eins,Zwei" {
					t.Errorf("never_mask = %v", e.NeverMask)
				}
			},
		},
		{
			name: "common word score never falls below min score",
			g:    globalOn(),
			org:  &Policy{NER: &NERPolicy{MinScore: ptr(0.95)}},
			check: func(t *testing.T, e *Effective) {
				if e.NER.CommonWordMinScore < e.NER.MinScore {
					t.Errorf("ner = %+v", e.NER)
				}
			},
		},
		{
			name: "versions are carried",
			g:    globalOn(),
			check: func(t *testing.T, e *Effective) {
				if e.OrgVersion != 0 || e.TeamVersion != 0 {
					t.Errorf("effective = %+v", e)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var org, team *Layer
			if tt.org != nil {
				org = &Layer{Policy: *tt.org, Version: 3}
			}
			if tt.team != nil {
				team = &Layer{Policy: *tt.team, Version: 5}
			}
			e := Merge(tt.g, org, team)
			tt.check(t, e)
			if org != nil && e.OrgVersion != 3 {
				t.Errorf("org version = %d", e.OrgVersion)
			}
			if team != nil && e.TeamVersion != 5 {
				t.Errorf("team version = %d", e.TeamVersion)
			}
		})
	}
}

// TestMergeMonotonic checks that no combination of org and team layers makes
// the effective policy looser than the layer above it.
func TestMergeMonotonic(t *testing.T) {
	t.Parallel()
	g := globalOn()
	bools := []*bool{nil, ptr(true), ptr(false)}
	scores := []*float64{nil, ptr(0.2), ptr(0.5), ptr(0.8)}
	for _, oe := range bools {
		for _, or := range bools {
			for _, om := range scores {
				org := Policy{Enabled: oe, Rules: &RulesPolicy{Names: or}, NER: &NERPolicy{MinScore: om}}
				orgEff := Merge(g, &Layer{Policy: org}, nil)
				for _, te := range bools {
					for _, tr := range bools {
						for _, tm := range scores {
							team := Policy{Enabled: te, Rules: &RulesPolicy{Names: tr}, NER: &NERPolicy{MinScore: tm}}
							e := Merge(g, &Layer{Policy: org}, &Layer{Policy: team})
							if orgEff.Enabled && !e.Enabled {
								t.Fatalf("team turned PII off: org=%+v team=%+v", org, team)
							}
							if orgEff.Rules.Names && !e.Rules.Names {
								t.Fatalf("team turned a rule off: org=%+v team=%+v", org, team)
							}
							if e.NER.MinScore > orgEff.NER.MinScore {
								t.Fatalf("team raised the threshold: org=%+v team=%+v", org, team)
							}
							if !e.Enabled || !e.Rules.Names {
								t.Fatalf("global floor lost: org=%+v team=%+v", org, team)
							}
						}
					}
				}
			}
		}
	}
}

func TestFingerprint(t *testing.T) {
	t.Parallel()
	g := globalOn()
	a := Merge(g, &Layer{Policy: Policy{AlwaysMask: []Term{{Term: "A", Type: TypeName}, {Term: "B", Type: TypeOrg}}}, Version: 1}, nil)
	b := Merge(g, &Layer{Policy: Policy{AlwaysMask: []Term{{Term: "b", Type: TypeOrg}, {Term: "a", Type: TypeName}}}, Version: 9}, nil)
	if a.Fingerprint() != b.Fingerprint() {
		t.Error("equal content must give equal fingerprints regardless of order, case and version")
	}
	c := Merge(g, &Layer{Policy: Policy{AlwaysMask: []Term{{Term: "A", Type: TypeName}}}}, nil)
	if a.Fingerprint() == c.Fingerprint() {
		t.Error("different terms must change the fingerprint")
	}
	d := Merge(g, &Layer{Policy: Policy{NER: &NERPolicy{MinScore: ptr(0.6)}}}, nil)
	if d.Fingerprint() == Merge(g, nil, nil).Fingerprint() {
		t.Error("a different threshold must change the fingerprint")
	}
}

func TestNormalize(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", MaxTermRunes+1)
	many := make([]Term, MaxTerms+1)
	for i := range many {
		many[i] = Term{Term: strings.Repeat("a", i%50+1) + string(rune('A'+i%26)), Type: TypeCustom}
	}
	tests := []struct {
		name string
		in   Policy
		want string
	}{
		{"ok", Policy{AlwaysMask: []Term{{Term: " Falke ", Type: "name"}}}, ""},
		{"empty type becomes custom", Policy{AlwaysMask: []Term{{Term: "Falke"}}}, ""},
		{"bad type", Policy{AlwaysMask: []Term{{Term: "Falke", Type: "EMAIL"}}}, "always_mask[0].type"},
		{"empty term", Policy{AlwaysMask: []Term{{Term: "  ", Type: TypeName}}}, "always_mask[0].term"},
		{"long term", Policy{AlwaysMask: []Term{{Term: long, Type: TypeName}}}, "always_mask[0].term"},
		{"control character", Policy{NeverMask: []string{"a\x00b"}}, "never_mask[0]"},
		{"too many always_mask", Policy{AlwaysMask: many}, "always_mask"},
		{"too many never_mask", Policy{NeverMask: make([]string, MaxTerms+1)}, "never_mask"},
		{"empty never_mask entry", Policy{NeverMask: []string{""}}, "never_mask[0]"},
		{"score zero", Policy{NER: &NERPolicy{MinScore: ptr(0.0)}}, "ner.min_score"},
		{"score above one", Policy{NER: &NERPolicy{CommonWordMinScore: ptr(1.1)}}, "ner.common_word_min_score"},
		{"score one", Policy{NER: &NERPolicy{MinScore: ptr(1.0)}}, ""},
		{"common word below min", Policy{NER: &NERPolicy{MinScore: ptr(0.7), CommonWordMinScore: ptr(0.6)}}, "ner.common_word_min_score"},
		{"boundary term count", Policy{AlwaysMask: many[:MaxTerms]}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Normalize(tt.in)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Normalize: %v", err)
				}
				for _, term := range got.AlwaysMask {
					if term.Term != strings.TrimSpace(term.Term) || term.Type == "" || term.Type != strings.ToUpper(term.Type) {
						t.Errorf("not normalized: %+v", term)
					}
				}
				return
			}
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != CodeInvalid || pe.Field != tt.want {
				t.Fatalf("err = %v, want invalid on %s", err, tt.want)
			}
		})
	}
}

func TestNormalizeDeduplicates(t *testing.T) {
	t.Parallel()
	got, err := Normalize(Policy{
		AlwaysMask: []Term{{Term: "Falke", Type: TypeCustom}, {Term: "falke ", Type: "custom"}},
		NeverMask:  []string{"Eins", "eins"},
	})
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if len(got.AlwaysMask) != 1 || len(got.NeverMask) != 1 {
		t.Errorf("got %+v", got)
	}
}

func TestValidateOrg(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		g    Global
		p    Policy
		want string
	}{
		{"turn on when global off", globalOff(), Policy{Enabled: ptr(true)}, ""},
		{"false when global off is harmless", globalOff(), Policy{Enabled: ptr(false)}, ""},
		{"turn off when global on", globalOn(), Policy{Enabled: ptr(false)}, "enabled"},
		{"true when global on", globalOn(), Policy{Enabled: ptr(true)}, ""},
		{"turn off global rule", globalOn(), Policy{Rules: &RulesPolicy{Names: ptr(false)}}, "rules.names"},
		{"turn off checksums", globalOn(), Policy{Rules: &RulesPolicy{Checksums: ptr(false)}}, "rules.checksums"},
		{"turn off german ids", globalOn(), Policy{Rules: &RulesPolicy{GermanIDs: ptr(false)}}, "rules.german_ids"},
		{"false for a family that is off globally", globalOn(), Policy{Rules: &RulesPolicy{IPAddresses: ptr(false)}}, ""},
		{"turn on a family", globalOn(), Policy{Rules: &RulesPolicy{IPAddresses: ptr(true)}}, ""},
		{"turn off rules when global off", globalOff(), Policy{Rules: &RulesPolicy{Names: ptr(false)}}, ""},
		{"loosen everything else", globalOn(), Policy{NeverMask: []string{"x"}, NER: &NERPolicy{MinScore: ptr(0.9), ContextRule: ptr(false)}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateOrg(tt.g, Policy{}, tt.p)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("ValidateOrg: %v", err)
				}
				return
			}
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != CodeFloor || pe.Field != tt.want {
				t.Fatalf("err = %v, want floor violation on %s", err, tt.want)
			}
		})
	}
}

func TestValidateTeam(t *testing.T) {
	t.Parallel()
	orgEff := Merge(globalOn(), &Layer{Policy: Policy{NER: &NERPolicy{MinScore: ptr(0.6), CommonWordMinScore: ptr(0.9)}}}, nil)
	tests := []struct {
		name string
		p    Policy
		want string
	}{
		{"empty", Policy{}, ""},
		{"turn on", Policy{Enabled: ptr(true), Rules: &RulesPolicy{IPAddresses: ptr(true)}}, ""},
		{"turn PII off", Policy{Enabled: ptr(false)}, "enabled"},
		{"turn a rule off", Policy{Rules: &RulesPolicy{Names: ptr(false)}}, "rules.names"},
		{"never_mask", Policy{NeverMask: []string{"x"}}, "never_mask"},
		{"context rule", Policy{NER: &NERPolicy{ContextRule: ptr(true)}}, "ner.context_rule"},
		{"lower threshold", Policy{NER: &NERPolicy{MinScore: ptr(0.3)}}, ""},
		{"equal threshold", Policy{NER: &NERPolicy{MinScore: ptr(0.6)}}, ""},
		{"higher threshold", Policy{NER: &NERPolicy{MinScore: ptr(0.7)}}, "ner.min_score"},
		{"higher common word threshold", Policy{NER: &NERPolicy{CommonWordMinScore: ptr(0.95)}}, "ner.common_word_min_score"},
		{"always_mask", Policy{AlwaysMask: []Term{{Term: "x", Type: TypeName}}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateTeam(orgEff, Policy{}, tt.p)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("ValidateTeam: %v", err)
				}
				return
			}
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != CodeTightenOnly || pe.Field != tt.want {
				t.Fatalf("err = %v, want tighten-only violation on %s", err, tt.want)
			}
			if strings.Contains(err.Error(), "x") && tt.want == "never_mask" {
				t.Error("error must not echo terms")
			}
		})
	}
}

func TestPolicySettingsHoldNoTerms(t *testing.T) {
	t.Parallel()
	p := Policy{
		Enabled:    ptr(true),
		AlwaysMask: []Term{{Term: "Projekt Falke", Type: TypeCustom}},
		NeverMask:  []string{"Schneider"},
		NER:        &NERPolicy{MinScore: ptr(0.4)},
	}
	s := p.Settings()
	if len(s.AlwaysMask) != 0 || len(s.NeverMask) != 0 {
		t.Errorf("settings hold terms: %+v", s)
	}
	if s.NER == nil || *s.NER.MinScore != 0.4 || s.Enabled == nil {
		t.Errorf("settings lost values: %+v", s)
	}
	round := s.WithTerms(p.Terms())
	if len(round.AlwaysMask) != 1 || len(round.NeverMask) != 1 {
		t.Errorf("round trip: %+v", round)
	}
}

func TestLocks(t *testing.T) {
	t.Parallel()
	if got := OrgLocks(globalOff()); len(got) != 0 {
		t.Errorf("no locks expected when global is off: %v", got)
	}
	locks := OrgLocks(globalOn())
	if locks["enabled"] != LockGlobal || locks["rules.checksums"] != LockGlobal || locks["rules.ip_addresses"] != "" {
		t.Errorf("org locks = %v", locks)
	}
	orgEff := Merge(globalOn(), &Layer{Policy: Policy{Rules: &RulesPolicy{IPAddresses: ptr(true)}}}, nil)
	tl := TeamLocks(globalOn(), orgEff)
	if tl["rules.ip_addresses"] != LockOrg || tl["rules.names"] != LockGlobal || tl["never_mask"] != LockOrg || tl["ner.context_rule"] != LockOrg || tl["enabled"] != LockGlobal {
		t.Errorf("team locks = %v", tl)
	}
}

func TestViewCountsOnly(t *testing.T) {
	t.Parallel()
	e := Merge(globalOn(), &Layer{Policy: Policy{AlwaysMask: []Term{{Term: "Falke", Type: TypeCustom}}, NeverMask: []string{"Eins"}}}, nil)
	v := e.View(false)
	if len(v.AlwaysMask) != 0 || len(v.NeverMask) != 0 || v.AlwaysMaskCount != 1 || v.NeverMaskCount != 1 {
		t.Errorf("view = %+v", v)
	}
	full := e.View(true)
	if len(full.AlwaysMask) != 1 || len(full.NeverMask) != 1 {
		t.Errorf("full view = %+v", full)
	}
}

// TestMergeOrgFalseThenTeamTurnsOn: with PII off globally, an org that says
// enabled=false does not block a team from turning PII on for itself.
func TestMergeOrgFalseThenTeamTurnsOn(t *testing.T) {
	t.Parallel()
	org := &Layer{Policy: Policy{Enabled: ptr(false)}, Version: 1}
	if Merge(globalOff(), org, nil).Enabled {
		t.Fatal("org false while global is off must stay off")
	}
	team := &Layer{Policy: Policy{Enabled: ptr(true)}, Version: 1}
	e := Merge(globalOff(), org, team)
	if !e.Enabled || e.Scope != ScopeTeam {
		t.Errorf("the team must be able to turn PII on: %+v", e)
	}
}

// TestMergeMonotonicAllFamilies sweeps every rule family: a team layer never
// turns off what the org-effective policy has on, and never raises the score.
func TestMergeMonotonicAllFamilies(t *testing.T) {
	t.Parallel()
	g := globalOff()
	vals := []*bool{nil, ptr(true), ptr(false)}
	pick := func(i int) *RulesPolicy {
		return &RulesPolicy{Checksums: vals[i%3], GermanIDs: vals[(i/3)%3], Names: vals[(i/9)%3], IPAddresses: vals[(i/27)%3]}
	}
	for oi := 0; oi < 81; oi++ {
		org := &Layer{Policy: Policy{Enabled: ptr(true), Rules: pick(oi)}, Version: 1}
		orgEff := Merge(g, org, nil)
		for ti := 0; ti < 81; ti++ {
			team := &Layer{Policy: Policy{Rules: pick(ti)}, Version: 1}
			e := Merge(g, org, team)
			checks := []struct {
				name     string
				org, eff bool
			}{
				{"checksums", orgEff.Rules.Checksums, e.Rules.Checksums},
				{"german_ids", orgEff.Rules.GermanIDs, e.Rules.GermanIDs},
				{"names", orgEff.Rules.Names, e.Rules.Names},
				{"ip_addresses", orgEff.Rules.IPAddresses, e.Rules.IPAddresses},
			}
			for _, c := range checks {
				if c.org && !c.eff {
					t.Fatalf("team %d turned %s off for org %d", ti, c.name, oi)
				}
			}
		}
	}
}

func TestValidateOrgMergedNeverMaskCap(t *testing.T) {
	t.Parallel()
	g := globalOn()
	for i := 0; i < 600; i++ {
		g.NeverMask = append(g.NeverMask, fmt.Sprintf("global%d", i))
	}
	var own []string
	for i := 0; i < 400; i++ {
		own = append(own, fmt.Sprintf("org%d", i))
	}
	if err := ValidateOrg(g, Policy{}, Policy{NeverMask: own}); err != nil {
		t.Fatalf("1000 merged entries must pass: %v", err)
	}
	own = append(own, "one-too-many")
	var pe *Error
	if err := ValidateOrg(g, Policy{}, Policy{NeverMask: own}); !errors.As(err, &pe) || pe.Code != CodeInvalid || pe.Field != "never_mask" {
		t.Errorf("err = %v, want an invalid never_mask", err)
	}
	// Entries the global list already holds do not count twice.
	if err := ValidateOrg(g, Policy{}, Policy{NeverMask: append(own[:400:400], "GLOBAL1", "global2")}); err != nil {
		t.Errorf("duplicates of the global list must not count: %v", err)
	}
}

func TestValidateTeamNotLooser(t *testing.T) {
	t.Parallel()
	stored := Policy{
		Enabled:    ptr(true),
		Rules:      &RulesPolicy{IPAddresses: ptr(true)},
		AlwaysMask: []Term{{Term: "Falke", Type: TypeCustom}},
		NER:        &NERPolicy{MinScore: ptr(0.4)},
	}
	tests := []struct {
		name string
		next Policy
		want string
	}{
		{"identical", stored, ""},
		{"stricter", Policy{Enabled: ptr(true), Rules: &RulesPolicy{IPAddresses: ptr(true), Names: ptr(true)},
			AlwaysMask: []Term{{Term: "falke", Type: TypeCustom}, {Term: "Adler", Type: TypeName}}, NER: &NERPolicy{MinScore: ptr(0.3)}}, ""},
		{"enabled removed", Policy{Rules: stored.Rules, AlwaysMask: stored.AlwaysMask, NER: stored.NER}, "enabled"},
		{"enabled false", Policy{Enabled: ptr(false), Rules: stored.Rules, AlwaysMask: stored.AlwaysMask, NER: stored.NER}, "enabled"},
		{"rule removed", Policy{Enabled: ptr(true), AlwaysMask: stored.AlwaysMask, NER: stored.NER}, "rules.ip_addresses"},
		{"term removed", Policy{Enabled: ptr(true), Rules: stored.Rules, NER: stored.NER}, "always_mask"},
		{"term type changed", Policy{Enabled: ptr(true), Rules: stored.Rules, AlwaysMask: []Term{{Term: "Falke", Type: TypeName}}, NER: stored.NER}, "always_mask"},
		{"threshold raised", Policy{Enabled: ptr(true), Rules: stored.Rules, AlwaysMask: stored.AlwaysMask, NER: &NERPolicy{MinScore: ptr(0.5)}}, "ner.min_score"},
		{"threshold dropped", Policy{Enabled: ptr(true), Rules: stored.Rules, AlwaysMask: stored.AlwaysMask}, "ner.min_score"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateTeamNotLooser(stored, tt.next)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != CodeTightenOnly || pe.Field != tt.want {
				t.Fatalf("err = %v, want tighten-only on %s", err, tt.want)
			}
		})
	}
	if err := ValidateTeamNotLooser(Policy{}, Policy{}); err != nil {
		t.Errorf("an empty stored policy allows anything: %v", err)
	}
}

// TestTermIdentityUsesSimpleFold: terms are the same exactly when the matcher
// treats them as the same.
func TestTermIdentityUsesSimpleFold(t *testing.T) {
	t.Parallel()
	g := globalOn()

	// Final sigma, sigma and capital sigma are one term.
	merged := Merge(g, &Layer{Policy: Policy{AlwaysMask: []Term{{Term: "ΟΔΥΣΣΕΑΣ", Type: TypeName}}}}, &Layer{Policy: Policy{AlwaysMask: []Term{{Term: "οδυσσεας", Type: TypeName}, {Term: "οδυσσεασ", Type: TypeName}}}})
	if len(merged.AlwaysMask) != 1 {
		t.Errorf("sigma forms must merge to one term: %+v", merged.AlwaysMask)
	}
	norm, err := Normalize(Policy{AlwaysMask: []Term{{Term: "ΟΔΥΣΣΕΑΣ", Type: TypeName}, {Term: "οδυσσεας", Type: TypeName}, {Term: "οδυσσεασ", Type: "name"}}})
	if err != nil || len(norm.AlwaysMask) != 1 {
		t.Errorf("Normalize must de-duplicate fold-equivalent terms: %+v %v", norm.AlwaysMask, err)
	}

	// The fingerprint ignores fold-equivalent spelling ...
	a := Merge(g, &Layer{Policy: Policy{AlwaysMask: []Term{{Term: "ΟΔΥΣΣΕΑΣ", Type: TypeName}}}}, nil)
	b := Merge(g, &Layer{Policy: Policy{AlwaysMask: []Term{{Term: "οδυσσεας", Type: TypeName}}}}, nil)
	if a.Fingerprint() != b.Fingerprint() {
		t.Error("fold-equivalent terms must share a fingerprint")
	}
	// ... and tells apart terms that do not match the same text.
	dotted := Merge(g, &Layer{Policy: Policy{AlwaysMask: []Term{{Term: "İzmir", Type: TypeLocation}}}}, nil)
	plain := Merge(g, &Layer{Policy: Policy{AlwaysMask: []Term{{Term: "izmir", Type: TypeLocation}}}}, nil)
	if dotted.Fingerprint() == plain.Fingerprint() {
		t.Error("İzmir and izmir do not fold together and must not share a fingerprint")
	}
	if got := Merge(g, &Layer{Policy: Policy{AlwaysMask: []Term{{Term: "İzmir", Type: TypeLocation}, {Term: "izmir", Type: TypeLocation}}}}, nil); len(got.AlwaysMask) != 2 {
		t.Errorf("İzmir and izmir stay two terms: %+v", got.AlwaysMask)
	}

	// Tighten-only: a fold-equivalent respelling keeps the term, a swap for a
	// non-equivalent one does not.
	stored := Policy{AlwaysMask: []Term{{Term: "ΟΔΥΣΣΕΑΣ", Type: TypeName}, {Term: "İzmir", Type: TypeLocation}}}
	if err := ValidateTeamNotLooser(stored, Policy{AlwaysMask: []Term{{Term: "οδυσσεας", Type: TypeName}, {Term: "İZMİR", Type: TypeLocation}}}); err == nil {
		t.Error("İZMİR does not fold to İzmir, so the term was swapped and must be rejected")
	}
	if err := ValidateTeamNotLooser(stored, Policy{AlwaysMask: []Term{{Term: "οδυσσεασ", Type: TypeName}, {Term: "iZMIR", Type: TypeLocation}}}); err == nil {
		t.Error("izmir does not fold to İzmir, so the term was swapped and must be rejected")
	}
	if err := ValidateTeamNotLooser(stored, Policy{AlwaysMask: []Term{{Term: "οδυσσεασ", Type: TypeName}, {Term: "İzmir", Type: TypeLocation}}}); err != nil {
		t.Errorf("a fold-equivalent respelling keeps the term: %v", err)
	}
}
