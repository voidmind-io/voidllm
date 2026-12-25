// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package audit

import (
	"errors"
	"fmt"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// ResourcePIIPolicy is the resource type of a PII policy audit event.
const ResourcePIIPolicy = "pii_policy"

// piiPolicyLocalsKey is the fiber Locals key under which a handler records the
// change it made to a PII policy (see RecordPIIPolicyChange).
const piiPolicyLocalsKey = "audit_pii_policy_change"

// ValueChange is the stored value of one setting before and after a write. A
// nil value means the policy did not set it, so it was inherited.
type ValueChange[T bool | float64] struct {
	// Old is the value before the write.
	Old *T `json:"old"`
	// New is the value after the write.
	New *T `json:"new"`
}

// PIIRulesChange lists the rule family switches a write changed.
type PIIRulesChange struct {
	// Checksums is the validated identifier family.
	Checksums *ValueChange[bool] `json:"checksums,omitempty"`
	// GermanIDs is the German, Swiss and Austrian identifier family.
	GermanIDs *ValueChange[bool] `json:"german_ids,omitempty"`
	// Names is the name rule family.
	Names *ValueChange[bool] `json:"names,omitempty"`
	// IPAddresses is the IP address family.
	IPAddresses *ValueChange[bool] `json:"ip_addresses,omitempty"`
}

// TermDelta says how many entries a write added to and removed from a term
// list. It never carries the entries.
type TermDelta struct {
	// Added is the number of new entries.
	Added int `json:"added"`
	// Removed is the number of entries that are gone.
	Removed int `json:"removed"`
}

// PIIPolicyChange is the description of a PII policy audit event. It holds
// identifiers, switches, thresholds and counts only: never a term, not even a
// hash of one.
type PIIPolicyChange struct {
	// Scope is "org" or "team".
	Scope string `json:"scope"`
	// OrgID is the organization the policy belongs to.
	OrgID string `json:"org_id"`
	// TeamID is set for a team policy.
	TeamID string `json:"team_id,omitempty"`
	// RevisionBefore is the revision the write replaced, "none" when no policy
	// was stored and "unreadable" when the stored policy could not be read.
	RevisionBefore string `json:"revision_before"`
	// RevisionAfter is the revision after the write, "none" after a delete.
	RevisionAfter string `json:"revision_after"`
	// Direction says whether the effective policy was loosened, tightened or
	// both.
	Direction piipolicy.Direction `json:"direction"`
	// Enabled is set when the enabled switch changed.
	Enabled *ValueChange[bool] `json:"enabled,omitempty"`
	// Rules is set when a rule family switch changed.
	Rules *PIIRulesChange `json:"rules,omitempty"`
	// MinScore is set when the model score threshold changed.
	MinScore *ValueChange[float64] `json:"min_score,omitempty"`
	// CommonWordMinScore is set when the common word threshold changed.
	CommonWordMinScore *ValueChange[float64] `json:"common_word_min_score,omitempty"`
	// ContextRule is set when the context rule switch changed.
	ContextRule *ValueChange[bool] `json:"context_rule,omitempty"`
	// AlwaysMask counts the changes of the always_mask list.
	AlwaysMask TermDelta `json:"always_mask"`
	// NeverMask counts the changes of the never_mask list.
	NeverMask TermDelta `json:"never_mask"`
}

// SetDocuments records what differs between the stored policy document before
// and after the write. An absent policy is the zero Policy.
func (c *PIIPolicyChange) SetDocuments(before, after piipolicy.Policy) {
	c.Enabled = changed(before.Enabled, after.Enabled)

	var oldRules, newRules piipolicy.RulesPolicy
	if before.Rules != nil {
		oldRules = *before.Rules
	}
	if after.Rules != nil {
		newRules = *after.Rules
	}
	rules := PIIRulesChange{
		Checksums:   changed(oldRules.Checksums, newRules.Checksums),
		GermanIDs:   changed(oldRules.GermanIDs, newRules.GermanIDs),
		Names:       changed(oldRules.Names, newRules.Names),
		IPAddresses: changed(oldRules.IPAddresses, newRules.IPAddresses),
	}
	c.Rules = nil
	if rules != (PIIRulesChange{}) {
		c.Rules = &rules
	}

	var oldNER, newNER piipolicy.NERPolicy
	if before.NER != nil {
		oldNER = *before.NER
	}
	if after.NER != nil {
		newNER = *after.NER
	}
	c.MinScore = changed(oldNER.MinScore, newNER.MinScore)
	c.CommonWordMinScore = changed(oldNER.CommonWordMinScore, newNER.CommonWordMinScore)
	c.ContextRule = changed(oldNER.ContextRule, newNER.ContextRule)

	c.AlwaysMask.Added, c.AlwaysMask.Removed = piipolicy.DiffTerms(before.AlwaysMask, after.AlwaysMask)
	c.NeverMask.Added, c.NeverMask.Removed = piipolicy.DiffWords(before.NeverMask, after.NeverMask)
}

// changed returns the change from before to after, or nil when both are unset
// or set to the same value.
func changed[T bool | float64](before, after *T) *ValueChange[T] {
	if before == nil && after == nil {
		return nil
	}
	if before != nil && after != nil && *before == *after {
		return nil
	}
	return &ValueChange[T]{Old: before, New: after}
}

// RecordPIIPolicyChange hands the change of a PII policy write to the audit
// middleware. The middleware describes the event with it and never reads the
// request body of this resource.
func RecordPIIPolicyChange(c fiber.Ctx, change PIIPolicyChange) {
	c.Locals(piiPolicyLocalsKey, change)
}

// errPIIChangeNotRecorded reports a PII policy write whose handler did not
// record what it changed.
var errPIIChangeNotRecorded = errors.New("no change recorded for a pii policy write")

// piiPolicyEvent sets the organization, resource id and description of a PII
// policy event from the change the handler recorded. Without one there is no
// event to write: the caller's organization need not be the one of the policy.
func piiPolicyEvent(c fiber.Ctx, ev *Event) error {
	change, ok := c.Locals(piiPolicyLocalsKey).(PIIPolicyChange)
	if !ok {
		return errPIIChangeNotRecorded
	}
	ev.OrgID = change.OrgID
	ev.ResourceID = change.OrgID
	if change.TeamID != "" {
		ev.ResourceID = change.TeamID
	}
	out, err := jsonx.Marshal(change)
	if err != nil {
		return fmt.Errorf("encode pii policy change: %w", err)
	}
	ev.Description = string(out)
	return nil
}
