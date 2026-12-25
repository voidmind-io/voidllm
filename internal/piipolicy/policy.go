// Package piipolicy defines the PII policy document that organizations and
// teams can set at runtime, the rules that merge it with the global
// configuration, and the validation that keeps those rules intact.
//
// The merge is monotonic: the global configuration is a floor that no
// organization can lower, and a team policy can only add protection on top of
// the organization it belongs to. Because the effective policy is always
// recomputed from the three layers, a team policy can never become looser than
// its organization, even when the organization changes later. That holds for
// what is masked too, not only for the switches: a level that turns a family on
// keeps what the levels above already matched.
//
// Policies may contain customer names (the term lists). Nothing in this
// package logs a term.
package piipolicy

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Limits of a policy document.
const (
	// MaxTerms is the largest number of entries in one term list.
	MaxTerms = 500
	// MaxTermRunes is the longest term in characters. It matches the bound of
	// the global never_mask list.
	MaxTermRunes = 100
)

// Types of an always_mask term.
const (
	// TypeName marks a person name.
	TypeName = "NAME"
	// TypeOrg marks an organization.
	TypeOrg = "ORG"
	// TypeLocation marks a place.
	TypeLocation = "LOCATION"
	// TypeCustom marks any other sensitive term.
	TypeCustom = "CUSTOM"
)

// Scope names of an effective policy: the most specific layer that applies.
const (
	// ScopeGlobal means only the global configuration applies.
	ScopeGlobal = "global"
	// ScopeOrg means an organization policy applies.
	ScopeOrg = "org"
	// ScopeTeam means a team policy applies on top of the organization.
	ScopeTeam = "team"
)

// Term is one always_mask entry: a word or phrase that is always masked, with
// the type its replacement carries.
type Term struct {
	// Term is the word or phrase, matched case-insensitively as a whole word.
	Term string `json:"term"`
	// Type is NAME, ORG, LOCATION or CUSTOM.
	Type string `json:"type"`
}

// RulesPolicy switches the rule families. A nil field leaves the inherited
// value unchanged.
type RulesPolicy struct {
	// Checksums switches the validated identifiers (IBAN, card numbers).
	Checksums *bool `json:"checksums,omitempty"`
	// GermanIDs switches the German, Swiss and Austrian identifiers.
	GermanIDs *bool `json:"german_ids,omitempty"`
	// Names switches the name rules.
	Names *bool `json:"names,omitempty"`
	// IPAddresses switches IP address detection.
	IPAddresses *bool `json:"ip_addresses,omitempty"`
}

// NERPolicy tunes the model based detection. A nil field leaves the inherited
// value unchanged.
type NERPolicy struct {
	// MinScore is the minimum model score of a span, in (0, 1]. A lower value
	// means higher sensitivity.
	MinScore *float64 `json:"min_score,omitempty"`
	// CommonWordMinScore is the score from which a name made of everyday words
	// is kept, in (0, 1].
	CommonWordMinScore *float64 `json:"common_word_min_score,omitempty"`
	// ContextRule switches the determiner context rule. Organization only.
	ContextRule *bool `json:"context_rule,omitempty"`
}

// Policy is the PII policy document of one organization or team. Every field
// is optional, so an unset field differs from an explicit false.
type Policy struct {
	// Enabled switches the PII filter on. It can only turn it on.
	Enabled *bool `json:"enabled,omitempty"`
	// Rules switches the rule families.
	Rules *RulesPolicy `json:"rules,omitempty"`
	// AlwaysMask lists terms that are always masked. Additive across levels.
	AlwaysMask []Term `json:"always_mask,omitempty"`
	// NeverMask lists words that model and name hits never cover. Organization
	// only.
	NeverMask []string `json:"never_mask,omitempty"`
	// NER tunes the model based detection.
	NER *NERPolicy `json:"ner,omitempty"`
}

// Settings returns a copy of p without the term lists. It is the part of the
// policy that is stored as plain JSON.
func (p Policy) Settings() Policy {
	out := Policy{Enabled: p.Enabled}
	if p.Rules != nil {
		r := *p.Rules
		out.Rules = &r
	}
	if p.NER != nil {
		n := *p.NER
		out.NER = &n
	}
	return out
}

// TermLists holds the term lists of a policy. They are stored encrypted,
// separate from the plain settings.
type TermLists struct {
	// AlwaysMask is the always_mask list.
	AlwaysMask []Term `json:"always_mask,omitempty"`
	// NeverMask is the never_mask list.
	NeverMask []string `json:"never_mask,omitempty"`
}

// Terms returns the term lists of p.
func (p Policy) Terms() TermLists {
	return TermLists{AlwaysMask: p.AlwaysMask, NeverMask: p.NeverMask}
}

// WithTerms returns p with its term lists replaced by t.
func (p Policy) WithTerms(t TermLists) Policy {
	p.AlwaysMask = t.AlwaysMask
	p.NeverMask = t.NeverMask
	return p
}

// Rules is the set of rule families in force.
type Rules struct {
	// Checksums is the validated identifier family.
	Checksums bool `json:"checksums"`
	// GermanIDs is the German, Swiss and Austrian identifier family.
	GermanIDs bool `json:"german_ids"`
	// Names is the name rule family.
	Names bool `json:"names"`
	// IPAddresses is the IP address family.
	IPAddresses bool `json:"ip_addresses"`
}

// RuleSets is a set of the rule family selections that decide which numbers
// and addresses are matched: checksums, german_ids and ip_addresses. Names do
// not take part, because turning them on only adds matches.
type RuleSets uint8

// ruleSetBit returns the bit of the selection of r.
func ruleSetBit(r Rules) RuleSets {
	n := 0
	if r.Checksums {
		n |= 1
	}
	if r.GermanIDs {
		n |= 2
	}
	if r.IPAddresses {
		n |= 4
	}
	return 1 << n
}

// With returns s with the selection of r added.
func (s RuleSets) With(r Rules) RuleSets { return s | ruleSetBit(r) }

// Without returns s without the selection of r.
func (s RuleSets) Without(r Rules) RuleSets { return s &^ ruleSetBit(r) }

// List returns the selections of s in a fixed order, with Names unset.
func (s RuleSets) List() []Rules {
	var out []Rules
	for n := range 8 {
		if s&(1<<n) != 0 {
			out = append(out, Rules{Checksums: n&1 != 0, GermanIDs: n&2 != 0, IPAddresses: n&4 != 0})
		}
	}
	return out
}

// NER holds the model detection thresholds in force.
type NER struct {
	// MinScore is the minimum model score of a span.
	MinScore float64 `json:"min_score"`
	// CommonWordMinScore is the score from which a name made of everyday
	// words is kept.
	CommonWordMinScore float64 `json:"common_word_min_score"`
	// ContextRule reports whether the determiner context rule is on.
	ContextRule bool `json:"context_rule"`
}

// Global is the PII configuration of voidllm.yaml, the floor of every
// effective policy.
type Global struct {
	// Enabled reports whether the PII filter is on globally.
	Enabled bool
	// Rules is the global rule family selection.
	Rules Rules
	// NER holds the global model thresholds.
	NER NER
	// NeverMask is the global never_mask list.
	NeverMask []string
	// ModelDetection reports whether model based name recognition is
	// configured on this instance. It is not part of any policy and does not
	// report the health of the helper.
	ModelDetection bool
}

// Layer is a stored policy together with its version.
type Layer struct {
	// Policy is the policy document, terms included.
	Policy Policy
	// Version is the policy's write counter.
	Version int
}

// Entry is a stored policy together with the scope it belongs to.
type Entry struct {
	// ID is the id of the stored row.
	ID string
	// Unreadable is set when the stored policy cannot be read. Its document is
	// empty and requests of its scope are refused.
	Unreadable bool
	// OrgID is the owning organization.
	OrgID string
	// TeamID is set for a team policy and empty for an org policy.
	TeamID string
	// Layer is the policy document and its version.
	Layer
}

// Snapshot is the set of stored policies as of one read, with the high-water
// mark of the database state it was read from.
type Snapshot struct {
	// Entries are the live policies.
	Entries []Entry
	// Version is the sum of the versions of every policy row ever written,
	// soft-deleted ones included. Each write raises it.
	Version int64
}

// NotOlderThan reports whether s was read at or after the state of o. A higher
// Version is newer. With equal Versions only a deleted organization or team can
// differ, and that removes entries, so the snapshot with fewer entries is the
// newer one; equal snapshots are interchangeable.
func (s Snapshot) NotOlderThan(o Snapshot) bool {
	if s.Version != o.Version {
		return s.Version > o.Version
	}
	return len(s.Entries) <= len(o.Entries)
}

// Effective is the policy that applies to a request: global, then org, then
// team merged. It is immutable once built.
type Effective struct {
	// Enabled reports whether the PII filter applies.
	Enabled bool
	// Rules is the set of rule families in force.
	Rules Rules
	// Inherited holds the selections of the levels above that differ from
	// Rules. What any of them matches stays masked: a level that turns a
	// family on only ever adds to what was masked before, although a validated
	// recognizer alone would accept fewer values than the format-only one it
	// stands in for.
	Inherited RuleSets
	// AlwaysMask is the union of the org and team always_mask terms.
	AlwaysMask []Term
	// NeverMask is the union of the global and org never_mask terms.
	NeverMask []string
	// NER holds the model thresholds in force.
	NER NER
	// Scope is the most specific layer that applies: global, org or team.
	Scope string
	// OrgVersion is the version of the org policy, 0 when there is none.
	OrgVersion int
	// TeamVersion is the version of the team policy, 0 when there is none.
	TeamVersion int
	// Unreadable is set when a stored policy that applies cannot be read. What
	// it requires is unknown, so no filter can be built from the policy.
	Unreadable bool

	fingerprint string
}

// Fingerprint identifies the content of the policy: two effective policies
// with the same fingerprint behave identically. Engine caches key on it so
// that cached work never crosses policies. It is not a secret and not safe to
// log, because it is derived from the term lists.
func (e *Effective) Fingerprint() string { return e.fingerprint }

// Refused returns the effective policy of a scope whose stored policy cannot be
// read. It is enabled, so that the request reaches the filter, which refuses
// it. scope is ScopeOrg or ScopeTeam.
func Refused(scope string) *Effective {
	return &Effective{Enabled: true, Unreadable: true, Scope: scope}
}

// GlobalEffective returns the effective policy of a request that no stored
// policy touches.
func GlobalEffective(g Global) *Effective {
	return Merge(g, nil, nil)
}

// Merge computes the effective policy: g, then org, then team. A nil layer is
// skipped. The result is monotonic: nothing a layer sets can lower what a
// layer above it requires, and no family a layer turns on stops a match of the
// levels above (see Effective.Inherited). While PII is off globally the global
// selection is only a default an organization policy replaces, not a floor.
func Merge(g Global, org, team *Layer) *Effective {
	e := &Effective{
		Enabled:   g.Enabled,
		Rules:     g.Rules,
		NeverMask: append([]string(nil), g.NeverMask...),
		NER:       g.NER,
		Scope:     ScopeGlobal,
	}
	seen := make(map[string]struct{})
	if org != nil {
		if g.Enabled {
			e.Inherited = e.Inherited.With(g.Rules)
		}
		applyOrg(e, g.Enabled, g.Rules, org.Policy, seen)
		e.Scope = ScopeOrg
		e.OrgVersion = org.Version
	}
	if team != nil {
		e.Inherited = e.Inherited.With(e.Rules)
		applyTeam(e, team.Policy, seen)
		e.Scope = ScopeTeam
		e.TeamVersion = team.Version
	}
	e.Inherited = e.Inherited.Without(e.Rules)
	if e.NER.CommonWordMinScore < e.NER.MinScore {
		e.NER.CommonWordMinScore = e.NER.MinScore
	}
	e.fingerprint = fingerprintOf(e)
	return e
}

// applyOrg applies an org policy on top of the global values in e.
func applyOrg(e *Effective, globalEnabled bool, globalRules Rules, p Policy, seen map[string]struct{}) {
	if p.Enabled != nil && *p.Enabled {
		e.Enabled = true
	}
	if p.Rules != nil {
		e.Rules.Checksums = orRule(globalEnabled, globalRules.Checksums, p.Rules.Checksums)
		e.Rules.GermanIDs = orRule(globalEnabled, globalRules.GermanIDs, p.Rules.GermanIDs)
		e.Rules.Names = orRule(globalEnabled, globalRules.Names, p.Rules.Names)
		e.Rules.IPAddresses = orRule(globalEnabled, globalRules.IPAddresses, p.Rules.IPAddresses)
	}
	e.AlwaysMask = appendTerms(e.AlwaysMask, p.AlwaysMask, seen)
	e.NeverMask = appendStrings(e.NeverMask, p.NeverMask)
	if p.NER != nil {
		if p.NER.MinScore != nil {
			e.NER.MinScore = *p.NER.MinScore
		}
		if p.NER.CommonWordMinScore != nil {
			e.NER.CommonWordMinScore = *p.NER.CommonWordMinScore
		}
		if p.NER.ContextRule != nil {
			e.NER.ContextRule = *p.NER.ContextRule
		}
	}
}

// orRule resolves one rule family for an org. While PII is on globally the
// global value is a floor, so the org can only add. While it is off globally
// there is no floor, and the org value (when set) replaces the global default.
func orRule(globalEnabled, global bool, org *bool) bool {
	if org == nil {
		return global
	}
	if globalEnabled {
		return global || *org
	}
	return *org
}

// applyTeam applies a team policy on top of the org-effective values in e. It
// only ever adds protection.
func applyTeam(e *Effective, p Policy, seen map[string]struct{}) {
	if p.Enabled != nil && *p.Enabled {
		e.Enabled = true
	}
	if p.Rules != nil {
		e.Rules.Checksums = e.Rules.Checksums || isTrue(p.Rules.Checksums)
		e.Rules.GermanIDs = e.Rules.GermanIDs || isTrue(p.Rules.GermanIDs)
		e.Rules.Names = e.Rules.Names || isTrue(p.Rules.Names)
		e.Rules.IPAddresses = e.Rules.IPAddresses || isTrue(p.Rules.IPAddresses)
	}
	e.AlwaysMask = appendTerms(e.AlwaysMask, p.AlwaysMask, seen)
	if p.NER != nil {
		if p.NER.MinScore != nil && *p.NER.MinScore < e.NER.MinScore {
			e.NER.MinScore = *p.NER.MinScore
		}
		if p.NER.CommonWordMinScore != nil && *p.NER.CommonWordMinScore < e.NER.CommonWordMinScore {
			e.NER.CommonWordMinScore = *p.NER.CommonWordMinScore
		}
	}
}

// isTrue reports whether p is set and true.
func isTrue(p *bool) bool { return p != nil && *p }

// appendTerms appends the terms of add whose identity seen does not hold yet,
// and records them there. seen holds the identities of the terms of dst.
func appendTerms(dst, add []Term, seen map[string]struct{}) []Term {
	for _, t := range add {
		k := termKey(t)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		dst = append(dst, t)
	}
	return dst
}

// appendStrings appends the entries of add that dst does not hold yet,
// comparing case-insensitively.
func appendStrings(dst, add []string) []string {
	if len(add) == 0 {
		return dst
	}
	seen := make(map[string]struct{}, len(dst)+len(add))
	for _, s := range dst {
		seen[strings.ToLower(s)] = struct{}{}
	}
	for _, s := range add {
		k := strings.ToLower(s)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		dst = append(dst, s)
	}
	return dst
}

// termKey is the identity of an always_mask term: its type and the form the
// policy matcher compares, so that two terms are the same exactly when they
// match the same text.
func termKey(t Term) string { return t.Type + "\x00" + Fold(CanonicalTerm(t.Term)) }

// InKeyOrder returns a copy of terms in the order of their identities, the
// order the fingerprint hashes them in. The filter compiles them like this, so
// that policies with one fingerprint behave alike.
func InKeyOrder(terms []Term) []Term {
	type keyed struct {
		key  string
		term Term
	}
	sorted := make([]keyed, len(terms))
	for i, t := range terms {
		sorted[i] = keyed{termKey(t), t}
	}
	slices.SortStableFunc(sorted, func(a, b keyed) int { return strings.Compare(a.key, b.key) })
	out := make([]Term, len(terms))
	for i, k := range sorted {
		out[i] = k.term
	}
	return out
}

// Fold maps every rune of s to the smallest member of its simple case folding
// orbit, so that all case variants of a letter, including final sigma and the
// long s, fold to the same rune. It keeps one output rune per input rune. The
// policy matcher and term identity (merging, de-duplication, the tighten-only
// check, the audit comparison and the policy fingerprint) both apply it to the
// canonical form (CanonicalRunes).
func Fold(s string) string {
	runes := []rune(s)
	for i, r := range runes {
		low := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < low {
				low = f
			}
		}
		runes[i] = low
	}
	return string(runes)
}

// fingerprintOf hashes the behavior-relevant content of e. Terms are sorted so
// their order does not matter.
func fingerprintOf(e *Effective) string {
	h := sha256.New()
	field := func(s string) {
		h.Write([]byte(strconv.Itoa(len(s))))
		h.Write([]byte{':'})
		h.Write([]byte(s))
	}
	flag := func(b bool) {
		if b {
			field("1")
			return
		}
		field("0")
	}
	flag(e.Enabled)
	flag(e.Rules.Checksums)
	flag(e.Rules.GermanIDs)
	flag(e.Rules.Names)
	flag(e.Rules.IPAddresses)
	field(strconv.Itoa(int(e.Inherited)))
	field(strconv.FormatFloat(e.NER.MinScore, 'g', -1, 64))
	field(strconv.FormatFloat(e.NER.CommonWordMinScore, 'g', -1, 64))
	flag(e.NER.ContextRule)
	always := make([]string, 0, len(e.AlwaysMask))
	for _, t := range e.AlwaysMask {
		always = append(always, termKey(t))
	}
	sort.Strings(always)
	field(strconv.Itoa(len(always)))
	for _, k := range always {
		field(k)
	}
	never := make([]string, 0, len(e.NeverMask))
	for _, s := range e.NeverMask {
		never = append(never, strings.ToLower(s))
	}
	sort.Strings(never)
	field(strconv.Itoa(len(never)))
	for _, k := range never {
		field(k)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// View is the JSON form of an effective policy. The term lists are included
// only for callers who may read them; everyone else gets the counts.
type View struct {
	// Enabled reports whether the PII filter applies.
	Enabled bool `json:"enabled"`
	// Rules is the set of rule families in force.
	Rules Rules `json:"rules"`
	// AlwaysMask lists the always_mask terms; omitted for non-admins.
	AlwaysMask []Term `json:"always_mask,omitempty"`
	// AlwaysMaskCount is the number of always_mask terms.
	AlwaysMaskCount int `json:"always_mask_count"`
	// NeverMask lists the never_mask terms; omitted for non-admins.
	NeverMask []string `json:"never_mask,omitempty"`
	// NeverMaskCount is the number of never_mask terms.
	NeverMaskCount int `json:"never_mask_count"`
	// NER holds the model thresholds in force.
	NER NER `json:"ner"`
	// Scope is the most specific layer that applies.
	Scope string `json:"scope"`
	// OrgVersion is the version of the org policy, 0 when there is none.
	OrgVersion int `json:"org_version"`
	// TeamVersion is the version of the team policy, 0 when there is none.
	TeamVersion int `json:"team_version"`
	// CardDigitRuns and TaxIDDigitRuns report whether the detectors that match
	// card and tax numbers by their shape alone run.
	CardDigitRuns  bool `json:"-"`
	TaxIDDigitRuns bool `json:"-"`
}

// View renders e. Term lists are included only when withTerms is true.
func (e *Effective) View(withTerms bool) View {
	v := View{
		Enabled:         e.Enabled,
		Rules:           e.Rules,
		AlwaysMaskCount: len(e.AlwaysMask),
		NeverMaskCount:  len(e.NeverMask),
		NER:             e.NER,
		Scope:           e.Scope,
		OrgVersion:      e.OrgVersion,
		TeamVersion:     e.TeamVersion,
	}
	for _, r := range append(e.Inherited.List(), e.Rules) {
		v.CardDigitRuns = v.CardDigitRuns || !r.Checksums
		v.TaxIDDigitRuns = v.TaxIDDigitRuns || !r.GermanIDs
	}
	if withTerms {
		v.AlwaysMask = append([]Term(nil), e.AlwaysMask...)
		v.NeverMask = append([]string(nil), e.NeverMask...)
	}
	return v
}

// Lock sources of a field.
const (
	// LockGlobal marks a field fixed by voidllm.yaml.
	LockGlobal = "global"
	// LockOrg marks a field fixed or reserved by the organization.
	LockOrg = "org"
)

// OrgLocks lists the fields an organization policy cannot lower, with the
// level that fixes them. Only global values lock an org.
func OrgLocks(g Global) map[string]string {
	locks := map[string]string{}
	if !g.Enabled {
		return locks
	}
	locks["enabled"] = LockGlobal
	lockRules(locks, g.Rules, LockGlobal)
	return locks
}

// TeamLocks lists the fields a team policy cannot loosen or set, with the
// level that fixes them. orgEff is the org-effective policy (global merged
// with the org policy).
func TeamLocks(g Global, orgEff *Effective) map[string]string {
	locks := map[string]string{
		"never_mask":       LockOrg,
		"ner.context_rule": LockOrg,
	}
	source := func(globalOn bool) string {
		if g.Enabled && globalOn {
			return LockGlobal
		}
		return LockOrg
	}
	if orgEff.Enabled {
		locks["enabled"] = source(true)
	}
	rules := map[string]struct{ eff, global bool }{
		"rules.checksums":    {orgEff.Rules.Checksums, g.Rules.Checksums},
		"rules.german_ids":   {orgEff.Rules.GermanIDs, g.Rules.GermanIDs},
		"rules.names":        {orgEff.Rules.Names, g.Rules.Names},
		"rules.ip_addresses": {orgEff.Rules.IPAddresses, g.Rules.IPAddresses},
	}
	for field, r := range rules {
		if r.eff {
			locks[field] = source(r.global)
		}
	}
	return locks
}

// lockRules marks every rule family that is on in r.
func lockRules(locks map[string]string, r Rules, source string) {
	if r.Checksums {
		locks["rules.checksums"] = source
	}
	if r.GermanIDs {
		locks["rules.german_ids"] = source
	}
	if r.Names {
		locks["rules.names"] = source
	}
	if r.IPAddresses {
		locks["rules.ip_addresses"] = source
	}
}
