// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package piipolicy

import (
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Error codes of a rejected policy. They are stable API values.
const (
	// CodeInvalid marks a policy that is malformed or out of bounds.
	CodeInvalid = "pii_policy_invalid"
	// CodeFloor marks a policy that would lower the global floor.
	CodeFloor = "pii_policy_floor"
	// CodeTightenOnly marks a team policy that tries to loosen or to set a
	// setting reserved for the organization.
	CodeTightenOnly = "pii_policy_tighten_only"
)

// Error is a policy rejection. Its message names the field and the rule but
// never a term.
type Error struct {
	// Code is one of CodeInvalid, CodeFloor, CodeTightenOnly.
	Code string
	// Field is the JSON path of the offending field.
	Field string
	// Message explains the rejection.
	Message string
}

// Error returns the message with the field.
func (e *Error) Error() string { return e.Field + ": " + e.Message }

func invalid(field, format string, args ...any) *Error {
	return &Error{Code: CodeInvalid, Field: field, Message: fmt.Sprintf(format, args...)}
}

func floor(field, format string, args ...any) *Error {
	return &Error{Code: CodeFloor, Field: field, Message: fmt.Sprintf(format, args...)}
}

func tighten(field, format string, args ...any) *Error {
	return &Error{Code: CodeTightenOnly, Field: field, Message: fmt.Sprintf(format, args...)}
}

// Normalize trims and validates the structure of p: score ranges, term list
// sizes, term length and type. It returns the cleaned policy: terms trimmed,
// types upper-cased (an empty type becomes CUSTOM) and duplicates removed. The
// returned error is an *Error with CodeInvalid.
func Normalize(p Policy) (Policy, error) {
	out := p.Settings()
	if len(p.AlwaysMask) > MaxTerms {
		return Policy{}, invalid("always_mask", "at most %d entries", MaxTerms)
	}
	seen := make(map[string]struct{}, len(p.AlwaysMask))
	for i, t := range p.AlwaysMask {
		term, err := cleanTerm(t.Term, fmt.Sprintf("always_mask[%d].term", i))
		if err != nil {
			return Policy{}, err
		}
		typ := strings.ToUpper(strings.TrimSpace(t.Type))
		if typ == "" {
			typ = TypeCustom
		}
		switch typ {
		case TypeName, TypeOrg, TypeLocation, TypeCustom:
		default:
			return Policy{}, invalid(fmt.Sprintf("always_mask[%d].type", i), "must be one of NAME, ORG, LOCATION, CUSTOM")
		}
		out.AlwaysMask = appendTerms(out.AlwaysMask, []Term{{Term: term, Type: typ}}, seen)
	}
	if len(p.NeverMask) > MaxTerms {
		return Policy{}, invalid("never_mask", "at most %d entries", MaxTerms)
	}
	never := make([]string, 0, len(p.NeverMask))
	for i, s := range p.NeverMask {
		term, err := cleanTerm(s, fmt.Sprintf("never_mask[%d]", i))
		if err != nil {
			return Policy{}, err
		}
		never = append(never, term)
	}
	out.NeverMask = appendStrings(out.NeverMask, never)
	if out.NER != nil {
		if err := checkScore("ner.min_score", out.NER.MinScore); err != nil {
			return Policy{}, err
		}
		if err := checkScore("ner.common_word_min_score", out.NER.CommonWordMinScore); err != nil {
			return Policy{}, err
		}
		n := out.NER
		if n.MinScore != nil && n.CommonWordMinScore != nil && *n.CommonWordMinScore < *n.MinScore {
			return Policy{}, invalid("ner.common_word_min_score", "must not be below ner.min_score")
		}
	}
	return out, nil
}

// cleanTerm trims a term and checks it is non-empty, short enough and free of
// control characters.
func cleanTerm(raw, field string) (string, error) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return "", invalid(field, "must not be empty")
	}
	if utf8.RuneCountInString(t) > MaxTermRunes {
		return "", invalid(field, "at most %d characters", MaxTermRunes)
	}
	if !utf8.ValidString(t) {
		return "", invalid(field, "must be valid UTF-8")
	}
	for _, r := range t {
		if unicode.IsControl(r) {
			return "", invalid(field, "must not contain control characters")
		}
	}
	return t, nil
}

// checkScore checks an optional score is in (0, 1].
func checkScore(field string, v *float64) error {
	if v == nil {
		return nil
	}
	if math.IsNaN(*v) || *v <= 0 || *v > 1 {
		return invalid(field, "must be in (0, 1]")
	}
	return nil
}

// MaxMergedNeverMask is the largest size of the never_mask list the engine
// compiles: the global list and the organization list together.
const MaxMergedNeverMask = 1000

// ValidateOrg checks a normalized org policy against the global floor. When
// PII is on globally the org cannot turn it off, and cannot turn off a rule
// family that is on globally. stored is the org policy that the write
// replaces, the zero Policy when there is none: a switch that equals its
// stored value is accepted even when the global floor has since overtaken it,
// because Merge keeps the floor whatever the value says, and dropping it would
// lose the choice for the time the floor is lifted again. The list limits
// apply to every write. The returned error is an *Error.
func ValidateOrg(g Global, stored, p Policy) error {
	if n := len(appendStrings(append([]string(nil), g.NeverMask...), p.NeverMask)); n > MaxMergedNeverMask {
		return invalid("never_mask", "at most %d entries together with the global list", MaxMergedNeverMask)
	}
	if !g.Enabled {
		return nil
	}
	if p.Enabled != nil && !*p.Enabled && !unchanged(stored.Enabled, p.Enabled) {
		return floor("enabled", "PII is enabled globally and cannot be turned off")
	}
	was, is := stored.rules(), p.rules()
	checks := []struct {
		field    string
		global   bool
		was, val *bool
	}{
		{"rules.checksums", g.Rules.Checksums, was.Checksums, is.Checksums},
		{"rules.german_ids", g.Rules.GermanIDs, was.GermanIDs, is.GermanIDs},
		{"rules.names", g.Rules.Names, was.Names, is.Names},
		{"rules.ip_addresses", g.Rules.IPAddresses, was.IPAddresses, is.IPAddresses},
	}
	for _, c := range checks {
		if c.global && c.val != nil && !*c.val && !unchanged(c.was, c.val) {
			return floor(c.field, "is enabled globally and cannot be turned off")
		}
	}
	return nil
}

// ValidateTeam checks a normalized team policy against orgEff, the effective
// policy of the team's organization (global merged with the org policy). A team
// can only tighten: it cannot turn anything off, cannot set never_mask or the
// context rule, and can only lower the score thresholds. stored is the team
// policy that the write replaces, the zero Policy when there is none: a switch
// or threshold that equals its stored value is accepted even when a later
// organization change has overtaken it, because Merge only takes what
// tightens. never_mask and the context rule are refused whatever is stored.
// The returned error is an *Error.
func ValidateTeam(orgEff *Effective, stored, p Policy) error {
	if p.Enabled != nil && !*p.Enabled && !unchanged(stored.Enabled, p.Enabled) {
		return tighten("enabled", "a team policy can only turn PII on")
	}
	was, is := stored.rules(), p.rules()
	off := []struct {
		field    string
		was, val *bool
	}{
		{"rules.checksums", was.Checksums, is.Checksums},
		{"rules.german_ids", was.GermanIDs, is.GermanIDs},
		{"rules.names", was.Names, is.Names},
		{"rules.ip_addresses", was.IPAddresses, is.IPAddresses},
	}
	for _, c := range off {
		if c.val != nil && !*c.val && !unchanged(c.was, c.val) {
			return tighten(c.field, "a team policy can only turn rules on")
		}
	}
	if len(p.NeverMask) > 0 {
		return tighten("never_mask", "is reserved for the organization")
	}
	wasNER, isNER := stored.ner(), p.ner()
	if isNER.ContextRule != nil {
		return tighten("ner.context_rule", "is reserved for the organization")
	}
	thresholds := []struct {
		field    string
		org      float64
		was, val *float64
	}{
		{"ner.min_score", orgEff.NER.MinScore, wasNER.MinScore, isNER.MinScore},
		{"ner.common_word_min_score", orgEff.NER.CommonWordMinScore, wasNER.CommonWordMinScore, isNER.CommonWordMinScore},
	}
	for _, c := range thresholds {
		if c.val != nil && *c.val > c.org && !unchanged(c.was, c.val) {
			return tighten(c.field, "must not be above the organization value %g", c.org)
		}
	}
	return nil
}

// unchanged reports whether a submitted field sets exactly the stored value.
func unchanged[T comparable](stored, next *T) bool {
	return stored != nil && next != nil && *stored == *next
}

// rules returns the rule switches of p, all unset when p has none.
func (p Policy) rules() RulesPolicy {
	if p.Rules == nil {
		return RulesPolicy{}
	}
	return *p.Rules
}

// ner returns the model settings of p, all unset when p has none.
func (p Policy) ner() NERPolicy {
	if p.NER == nil {
		return NERPolicy{}
	}
	return *p.NER
}

// ValidateTeamNotLooser checks that next is at least as strict as stored, the
// team policy that is in force now. A caller below org_admin may only
// tighten: the always_mask terms of stored all stay, nothing that stored turns
// on is turned off, and no threshold rises or is dropped. The returned error
// is an *Error with CodeTightenOnly.
func ValidateTeamNotLooser(stored, next Policy) error {
	if isTrue(stored.Enabled) && !isTrue(next.Enabled) {
		return tighten("enabled", "the stored policy turns PII on; only an organization admin can remove that")
	}
	was, kept := stored.rules(), next.rules()
	checks := []struct {
		field   string
		was, is *bool
	}{
		{"rules.checksums", was.Checksums, kept.Checksums},
		{"rules.german_ids", was.GermanIDs, kept.GermanIDs},
		{"rules.names", was.Names, kept.Names},
		{"rules.ip_addresses", was.IPAddresses, kept.IPAddresses},
	}
	for _, c := range checks {
		if isTrue(c.was) && !isTrue(c.is) {
			return tighten(c.field, "the stored policy turns this rule on; only an organization admin can remove that")
		}
	}
	have := make(map[string]struct{}, len(next.AlwaysMask))
	for _, t := range next.AlwaysMask {
		have[termKey(t)] = struct{}{}
	}
	for _, t := range stored.AlwaysMask {
		if _, ok := have[termKey(t)]; !ok {
			return tighten("always_mask", "an existing term would be removed; only an organization admin can remove terms")
		}
	}
	wasNER, keptNER := stored.ner(), next.ner()
	if wasNER.MinScore != nil && (keptNER.MinScore == nil || *keptNER.MinScore > *wasNER.MinScore) {
		return tighten("ner.min_score", "must not be above the stored value %g", *wasNER.MinScore)
	}
	if wasNER.CommonWordMinScore != nil && (keptNER.CommonWordMinScore == nil || *keptNER.CommonWordMinScore > *wasNER.CommonWordMinScore) {
		return tighten("ner.common_word_min_score", "must not be above the stored value %g", *wasNER.CommonWordMinScore)
	}
	return nil
}
