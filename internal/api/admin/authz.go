// Package admin provides HTTP handlers for the VoidLLM admin API.
// This file contains shared authorization helpers used across admin handlers.
package admin

import (
	"context"
	"errors"
	"log/slog"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// errResponseWritten is returned by helpers that have already written a
// complete error response to the Fiber context. A helper that is checked by its
// caller must never return the result of an apierror function directly, because
// those return nil when the response was written successfully and the caller
// would continue as if the check had passed. Callers pass the helper's error
// through handled.
var errResponseWritten = errors.New("response already written")

// responseWritten turns the result of an apierror call made by a validation
// helper into the helper's return value: a failed write is surfaced as is,
// otherwise the helper reports errResponseWritten so its caller stops.
func responseWritten(writeErr error) error {
	if writeErr != nil {
		return writeErr
	}
	return errResponseWritten
}

// handled converts the error returned by a response-writing helper into the
// value a handler should return. The errResponseWritten sentinel maps to nil
// because the response is already complete; any other error is returned as is.
func handled(err error) error {
	if errors.Is(err, errResponseWritten) {
		return nil
	}
	return err
}

// requireOrgAccess checks that the caller belongs to the target org with at least
// the member role. System admins pass regardless of OrgID.
// On success it returns the caller's KeyInfo and true.
// On failure it writes the HTTP error response to c and returns nil, false.
// Callers must check the boolean and return nil from the handler when it is false,
// since the response has already been written.
func requireOrgAccess(c fiber.Ctx, orgID string) (*auth.KeyInfo, bool) {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		_ = apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
		return nil, false
	}
	isSystemAdmin := auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin)
	belongsToOrg := keyInfo.OrgID == orgID
	if !isSystemAdmin && !belongsToOrg {
		_ = apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions")
		return nil, false
	}
	return keyInfo, true
}

// requireOrgAdmin checks that the caller is either a system admin or an org admin
// of the target org. On success it returns the caller's KeyInfo and true.
// On failure it writes the HTTP error response to c and returns nil, false.
func requireOrgAdmin(c fiber.Ctx, orgID string) (*auth.KeyInfo, bool) {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		_ = apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
		return nil, false
	}
	isSystemAdmin := auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin)
	isOrgAdminOfTarget := auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) && keyInfo.OrgID == orgID
	if !isSystemAdmin && !isOrgAdminOfTarget {
		_ = apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions")
		return nil, false
	}
	return keyInfo, true
}

// teamRoleFor resolves the team teamID and the standing of the caller in it.
// The returned role is auth.RoleTeamAdmin for a caller who administers the
// team and auth.RoleMember for a plain team member. Administering means a
// system admin, an org admin of the team's org (including an org-level service
// account), or a user whose team_memberships role in that team is team_admin.
// Only the per-team role counts: the role of the key itself never makes a user
// a team admin.
//
// Everything else is a 404 so the existence of a team is not revealed: an
// unknown team, a team of another org, a user without a membership in the team
// and any key without a user (a team key or a team-bound service account).
// When the route carries an org_id parameter the team must belong to that org.
// On failure the response has been written and ok is false.
func (h *Handler) teamRoleFor(c fiber.Ctx, keyInfo *auth.KeyInfo, teamID string) (role string, team *db.Team, ok bool) {
	team, err := h.DB.GetTeam(c.Context(), teamID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			_ = apierror.NotFound(c, "team not found")
			return "", nil, false
		}
		h.Log.ErrorContext(c.Context(), "team role: get team", slog.String("team_id", teamID), slog.String("error", err.Error()))
		_ = apierror.InternalError(c, "failed to load team")
		return "", nil, false
	}
	if orgID := c.Params("org_id"); orgID != "" && team.OrgID != orgID {
		_ = apierror.NotFound(c, "team not found")
		return "", nil, false
	}
	if !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) && keyInfo.OrgID != team.OrgID {
		_ = apierror.NotFound(c, "team not found")
		return "", nil, false
	}
	if auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		return auth.RoleTeamAdmin, team, true
	}
	if keyInfo.UserID == "" {
		_ = apierror.NotFound(c, "team not found")
		return "", nil, false
	}
	memberRole, err := h.DB.GetTeamMemberRole(c.Context(), keyInfo.UserID, team.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			_ = apierror.NotFound(c, "team not found")
			return "", nil, false
		}
		h.Log.ErrorContext(c.Context(), "team role: get membership role", slog.String("team_id", team.ID), slog.String("error", err.Error()))
		_ = apierror.InternalError(c, "failed to verify team membership")
		return "", nil, false
	}
	if memberRole == auth.RoleTeamAdmin && keyBoundTo(keyInfo, team.ID) {
		return auth.RoleTeamAdmin, team, true
	}
	return auth.RoleMember, team, true
}

// requireTeamMember checks that the caller may reach the team teamID at all:
// as an administrator of it (see teamRoleFor) or as a plain member. When the
// route carries an org_id parameter the caller must also belong to that org.
// It returns the caller's KeyInfo, the team and the caller's role in it
// (auth.RoleTeamAdmin or auth.RoleMember). On failure the response has been
// written and ok is false.
func (h *Handler) requireTeamMember(c fiber.Ctx, teamID string) (*auth.KeyInfo, *db.Team, string, bool) {
	keyInfo, ok := h.teamCaller(c)
	if !ok {
		return nil, nil, "", false
	}
	role, team, ok := h.teamRoleFor(c, keyInfo, teamID)
	if !ok {
		return nil, nil, "", false
	}
	return keyInfo, team, role, true
}

// requireTeamAdmin is requireTeamMember for routes that need an administrator
// of the team: a plain team member gets a 403. It returns the caller's KeyInfo
// and the team. On failure the response has been written and ok is false.
func (h *Handler) requireTeamAdmin(c fiber.Ctx, teamID string) (*auth.KeyInfo, *db.Team, bool) {
	keyInfo, team, role, ok := h.requireTeamMember(c, teamID)
	if !ok {
		return nil, nil, false
	}
	if role != auth.RoleTeamAdmin {
		_ = apierror.Forbidden(c, "insufficient permissions")
		return nil, nil, false
	}
	return keyInfo, team, true
}

// teamCaller returns the KeyInfo of the request. When the route has an org_id
// parameter it applies requireOrgAccess, otherwise it only requires an
// authenticated caller. On failure the response has been written.
func (h *Handler) teamCaller(c fiber.Ctx) (*auth.KeyInfo, bool) {
	if orgID := c.Params("org_id"); orgID != "" {
		return requireOrgAccess(c, orgID)
	}
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		_ = apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
		return nil, false
	}
	return keyInfo, true
}

// keyBoundTo reports whether a person's key administers team teamID: a key
// bound to a team administers that team only; member-level reads follow the
// owner's memberships. A session key (no team) administers every team its user
// does.
func keyBoundTo(keyInfo *auth.KeyInfo, teamID string) bool {
	return keyInfo.TeamID == "" || keyInfo.TeamID == teamID
}

// adminTeamIDs returns the IDs of the teams of orgID the key's user
// administers by team membership, narrowed to the key's own team when the key
// is bound to one. It returns nil for keys without a user.
func (h *Handler) adminTeamIDs(ctx context.Context, keyInfo *auth.KeyInfo, orgID string) ([]string, error) {
	if keyInfo.UserID == "" {
		return nil, nil
	}
	ids, err := h.DB.ListAdminTeamIDs(ctx, keyInfo.UserID, orgID)
	if err != nil {
		return nil, err
	}
	if keyInfo.TeamID == "" {
		return ids, nil
	}
	var bound []string
	for _, id := range ids {
		if id == keyInfo.TeamID {
			bound = append(bound, id)
		}
	}
	return bound, nil
}

// administersTeam reports whether a user, session or user-bound key holds the
// team_admin role in team teamID by team membership and is allowed to act on
// that team (see keyBoundTo). It is false for keys without a user. It does not
// consider org-level roles.
func (h *Handler) administersTeam(ctx context.Context, keyInfo *auth.KeyInfo, teamID string) (bool, error) {
	if keyInfo.UserID == "" || teamID == "" || !keyBoundTo(keyInfo, teamID) {
		return false, nil
	}
	role, err := h.DB.GetTeamMemberRole(ctx, keyInfo.UserID, teamID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return role == auth.RoleTeamAdmin, nil
}

// reachesTeam reports whether a person's key has member access to team teamID:
// a key bound to a team reaches that team only, a session or unbound user key
// every team its user is currently a member of. It does not consider org-level
// roles, and it is false for an unbound key without a user.
func (h *Handler) reachesTeam(ctx context.Context, keyInfo *auth.KeyInfo, teamID string) (bool, error) {
	if keyInfo.TeamID != "" {
		return keyInfo.TeamID == teamID, nil
	}
	if keyInfo.UserID == "" || teamID == "" {
		return false, nil
	}
	if _, err := h.DB.GetTeamMemberRole(ctx, keyInfo.UserID, teamID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// canActOnUser decides whether caller may act on another user's credentials in
// orgID. A system admin caller, or a caller acting on itself, is always
// allowed. Otherwise the target must:
//  1. hold a membership in orgID (failing this yields 404 "user not found" so
//     existence is not revealed),
//  2. not be a system admin,
//  3. hold a strictly lower org role than the caller, and
//  4. when crossOrgSensitive is true (password or email changes, and issuing
//     or rotating a key for the user), hold no membership in any other
//     non-deleted organization.
//
// Rules 2-4 yield 403 "insufficient permissions". It returns status 0 when the
// action is allowed. A non-nil err reports a storage failure.
func (h *Handler) canActOnUser(ctx context.Context, caller *auth.KeyInfo, orgID, targetUserID string, crossOrgSensitive bool) (int, string, error) {
	if auth.HasRole(caller.Role, auth.RoleSystemAdmin) {
		return 0, "", nil
	}
	if caller.UserID != "" && caller.UserID == targetUserID {
		return 0, "", nil
	}

	targetRole, err := h.DB.GetOrgMembershipRole(ctx, targetUserID, orgID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return fiber.StatusNotFound, "user not found", nil
		}
		return 0, "", err
	}

	target, err := h.DB.GetUser(ctx, targetUserID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return fiber.StatusNotFound, "user not found", nil
		}
		return 0, "", err
	}
	if target.IsSystemAdmin {
		return fiber.StatusForbidden, "insufficient permissions", nil
	}

	// Strictly lower: the caller outranks the target and the target does not
	// reach the caller's rank. Unknown roles never satisfy HasRole.
	if !auth.HasRole(caller.Role, targetRole) || auth.HasRole(targetRole, caller.Role) {
		return fiber.StatusForbidden, "insufficient permissions", nil
	}

	// Machine callers (service-account and team keys) never act on a person's
	// credentials: a password, an email or a key of a person is handled by that
	// person or by a human admin.
	if crossOrgSensitive && isMachineKey(caller) {
		return fiber.StatusForbidden, "insufficient permissions", nil
	}

	if crossOrgSensitive {
		n, err := h.DB.CountOtherOrgMemberships(ctx, targetUserID, orgID)
		if err != nil {
			return 0, "", err
		}
		if n > 0 {
			return fiber.StatusForbidden, "insufficient permissions", nil
		}
	}
	return 0, "", nil
}

// isMachineKey reports whether ki is a service-account or team key, i.e. a
// credential that belongs to no person.
func isMachineKey(ki *auth.KeyInfo) bool {
	return ki.KeyType == keygen.KeyTypeSA || ki.KeyType == keygen.KeyTypeTeam
}

// teamMachineKey reports whether ki is a team key or a service account of a
// team.
func teamMachineKey(ki *auth.KeyInfo) bool {
	return ki != nil && ki.UserID == "" && ki.Role == auth.RoleTeamAdmin
}
