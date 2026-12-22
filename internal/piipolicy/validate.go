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
		out.AlwaysMask = appendTerms(out.AlwaysMask, []Term{{Term: term, Type: typ}})
	}
	if len(p.NeverMask) > MaxTerms {
		return Policy{}, invalid("never_mask", "at most %d entries", MaxTerms)
	}
	for i, s := range p.NeverMask {
		term, err := cleanTerm(s, fmt.Sprintf("never_mask[%d]", i))
		if err != nil {
			return Policy{}, err
		}
		out.NeverMask = appendStrings(out.NeverMask, []string{term})
	}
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

// ValidateOrg checks a normalized org policy against the global floor. When
// PII is on globally the org cannot turn it off, and cannot turn off a rule
// family that is on globally. The returned error is an *Error.
func ValidateOrg(g Global, p Policy) error {
	if g.Enabled && p.Enabled != nil && !*p.Enabled {
		return floor("enabled", "PII is enabled globally and cannot be turned off")
	}
	if g.Enabled && p.Rules != nil {
		checks := []struct {
			field  string
			global bool
			val    *bool
		}{
			{"rules.checksums", g.Rules.Checksums, p.Rules.Checksums},
			{"rules.german_ids", g.Rules.GermanIDs, p.Rules.GermanIDs},
			{"rules.names", g.Rules.Names, p.Rules.Names},
			{"rules.ip_addresses", g.Rules.IPAddresses, p.Rules.IPAddresses},
		}
		for _, c := range checks {
			if c.global && c.val != nil && !*c.val {
				return floor(c.field, "is enabled globally and cannot be turned off")
			}
		}
	}
	return nil
}

// ValidateTeam checks a normalized team policy against orgEff, the effective
// policy of the team's organization (global merged with the org policy). A team
// can only tighten: it cannot turn anything off, cannot set never_mask or the
// context rule, and can only lower the score thresholds. The returned error is
// an *Error.
func ValidateTeam(orgEff *Effective, p Policy) error {
	if p.Enabled != nil && !*p.Enabled {
		return tighten("enabled", "a team policy can only turn PII on")
	}
	if p.Rules != nil {
		off := []struct {
			field string
			val   *bool
		}{
			{"rules.checksums", p.Rules.Checksums},
			{"rules.german_ids", p.Rules.GermanIDs},
			{"rules.names", p.Rules.Names},
			{"rules.ip_addresses", p.Rules.IPAddresses},
		}
		for _, c := range off {
			if c.val != nil && !*c.val {
				return tighten(c.field, "a team policy can only turn rules on")
			}
		}
	}
	if len(p.NeverMask) > 0 {
		return tighten("never_mask", "is reserved for the organization")
	}
	if p.NER != nil {
		if p.NER.ContextRule != nil {
			return tighten("ner.context_rule", "is reserved for the organization")
		}
		if p.NER.MinScore != nil && *p.NER.MinScore > orgEff.NER.MinScore {
			return tighten("ner.min_score", "must not be above the organization value %g", orgEff.NER.MinScore)
		}
		if p.NER.CommonWordMinScore != nil && *p.NER.CommonWordMinScore > orgEff.NER.CommonWordMinScore {
			return tighten("ner.common_word_min_score", "must not be above the organization value %g", orgEff.NER.CommonWordMinScore)
		}
	}
	return nil
}
