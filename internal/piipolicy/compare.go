// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package piipolicy

import "strings"

// Direction says how a policy change moved the protection that applies.
type Direction string

// The directions of a policy change.
const (
	// DirectionNone marks a change that leaves the effective policy as it was.
	DirectionNone Direction = "none"
	// DirectionLoosened marks a change that removes protection.
	DirectionLoosened Direction = "loosened"
	// DirectionTightened marks a change that adds protection.
	DirectionTightened Direction = "tightened"
	// DirectionBoth marks a change that removes some protection and adds some.
	DirectionBoth Direction = "both"
	// DirectionUnknown marks a change whose previous state could not be read.
	DirectionUnknown Direction = "unknown"
)

// CompareTeam reports the direction of a change to a team policy. Nothing
// below a team inherits its policy, so the filter switch decides first: off
// before and after is no change, whatever else differs, switching it off
// loosens and switching it on tightens. While it stays on, Compare applies.
func CompareTeam(before, after *Effective) Direction {
	switch {
	case !before.Enabled && !after.Enabled:
		return DirectionNone
	case before.Enabled && !after.Enabled:
		return DirectionLoosened
	case !before.Enabled:
		return DirectionTightened
	}
	return Compare(before, after)
}

// Compare reports how the effective policy after differs from before. It
// judges the settings only, not whether a name recognition model is installed
// that would act on them. All settings count, also while the filter is off,
// because teams can switch it on and inherit them. It
// applies the tighten-only rules of ValidateTeamNotLooser to both effective
// policies, in both directions, and adds the two organization settings those
// rules do not cover: a new never_mask word and switching the context rule on
// both remove protection.
func Compare(before, after *Effective) Direction {
	loosened, tightened := looser(before, after), looser(after, before)
	switch {
	case loosened && tightened:
		return DirectionBoth
	case loosened:
		return DirectionLoosened
	case tightened:
		return DirectionTightened
	}
	return DirectionNone
}

// looser reports whether to protects less than from in some respect.
func looser(from, to *Effective) bool {
	if ValidateTeamNotLooser(from.document(), to.document()) != nil {
		return true
	}
	if to.NER.ContextRule && !from.NER.ContextRule {
		return true
	}
	added, _ := DiffWords(from.NeverMask, to.NeverMask)
	return added > 0
}

// document returns e as a policy document that sets every field.
func (e *Effective) document() Policy {
	return Policy{
		Enabled: &e.Enabled,
		Rules: &RulesPolicy{
			Checksums:   &e.Rules.Checksums,
			GermanIDs:   &e.Rules.GermanIDs,
			Names:       &e.Rules.Names,
			IPAddresses: &e.Rules.IPAddresses,
		},
		AlwaysMask: e.AlwaysMask,
		NER: &NERPolicy{
			MinScore:           &e.NER.MinScore,
			CommonWordMinScore: &e.NER.CommonWordMinScore,
		},
	}
}

// DiffTerms counts the always_mask terms that after adds to and removes from
// before. Terms are the same when they match the same text and carry the same
// type.
func DiffTerms(before, after []Term) (added, removed int) {
	return diffKeys(before, after, termKey)
}

// DiffWords counts the never_mask words that after adds to and removes from
// before, comparing case-insensitively.
func DiffWords(before, after []string) (added, removed int) {
	return diffKeys(before, after, strings.ToLower)
}

// diffKeys counts the distinct keys only after has and only before has.
func diffKeys[T any](before, after []T, key func(T) string) (added, removed int) {
	old := make(map[string]struct{}, len(before))
	for _, v := range before {
		old[key(v)] = struct{}{}
	}
	seen := make(map[string]struct{}, len(after))
	for _, v := range after {
		k := key(v)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		if _, ok := old[k]; !ok {
			added++
		}
	}
	for k := range old {
		if _, ok := seen[k]; !ok {
			removed++
		}
	}
	return added, removed
}
