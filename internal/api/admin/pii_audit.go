// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin

import (
	"log/slog"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// auditPIIPolicy records what a policy write changed, for the audit
// middleware. before is the policy the write replaced and after the stored
// result, nil for none. teamID is empty for an organization policy, and org is
// the organization policy a team policy adds to, as the write saw it. It does
// nothing while audit logging is off. A replaced policy that could not be read
// is recorded like the removal of one, without direction and field changes.
func (h *Handler) auditPIIPolicy(c fiber.Ctx, orgID, teamID string, org db.PIIOrgRead, before, after *db.PIIPolicy) {
	if h.AuditLogger == nil {
		return
	}
	if before != nil && before.Unreadable {
		recordUnreadablePIIPolicyChange(c, orgID, teamID, revisionOf(after))
		return
	}
	g := h.piiGlobal()
	change := audit.PIIPolicyChange{
		Scope:          db.PIIScopeOrg,
		OrgID:          orgID,
		TeamID:         teamID,
		RevisionBefore: revisionOf(before),
		RevisionAfter:  revisionOf(after),
	}
	switch {
	case teamID == "":
		change.Direction = piipolicy.Compare(
			piipolicy.Merge(g, layerOf(before), nil),
			piipolicy.Merge(g, layerOf(after), nil))
	case org.Err != nil:
		change.Scope = db.PIIScopeTeam
		change.Direction = piipolicy.DirectionUnknown
		h.Log.ErrorContext(c.Context(), "audit pii policy: organization policy",
			slog.String("team_id", teamID), slog.String("error", org.Err.Error()))
	default:
		change.Scope = db.PIIScopeTeam
		change.Direction = piipolicy.CompareTeam(
			piipolicy.Merge(g, layerOf(org.Policy), layerOf(before)),
			piipolicy.Merge(g, layerOf(org.Policy), layerOf(after)))
	}
	change.SetDocuments(policyOf(before), policyOf(after))
	audit.RecordPIIPolicyChange(c, change)
}

// auditPIIPolicyDelete is auditPIIPolicy for a delete. A nil previous means
// the removed policy could not be read: the event then says that the delete
// happened, with the revision "unreadable", an unknown direction and no field
// changes.
func (h *Handler) auditPIIPolicyDelete(c fiber.Ctx, orgID, teamID string, org db.PIIOrgRead, previous *db.PIIPolicy) {
	if h.AuditLogger == nil {
		return
	}
	if previous != nil {
		h.auditPIIPolicy(c, orgID, teamID, org, previous, nil)
		return
	}
	recordUnreadablePIIPolicyChange(c, orgID, teamID, piiRevisionNone)
}

// recordUnreadablePIIPolicyChange records a change of a policy that could not
// be read.
func recordUnreadablePIIPolicyChange(c fiber.Ctx, orgID, teamID, revisionAfter string) {
	scope := db.PIIScopeOrg
	if teamID != "" {
		scope = db.PIIScopeTeam
	}
	audit.RecordPIIPolicyChange(c, audit.PIIPolicyChange{
		Scope:          scope,
		OrgID:          orgID,
		TeamID:         teamID,
		RevisionBefore: piiRevisionUnreadable,
		RevisionAfter:  revisionAfter,
		Direction:      piipolicy.DirectionUnknown,
	})
}
