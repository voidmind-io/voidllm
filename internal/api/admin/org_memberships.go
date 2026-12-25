package admin

import (
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/money"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
)

// validOrgMembershipRoles is the set of roles that may be assigned to an org membership.
var validOrgMembershipRoles = map[string]bool{
	auth.RoleOrgAdmin: true,
	auth.RoleMember:   true,
}

// createOrgMembershipRequest is the JSON body accepted by CreateOrgMembership.
type createOrgMembershipRequest struct {
	UserID string `json:"user_id"`
	Role   string `json:"role"`
}

// updateOrgMembershipRequest is the JSON body accepted by UpdateOrgMembership.
// All fields are optional; a nil pointer means the field is left unchanged.
// The limit fields cap the user's aggregate usage across every API key they
// own in this org and may only be set by org admins and system admins.
type updateOrgMembershipRequest struct {
	Role              *string `json:"role"`
	DailyTokenLimit   *int64  `json:"daily_token_limit"`
	MonthlyTokenLimit *int64  `json:"monthly_token_limit"`
	RequestsPerMinute *int    `json:"requests_per_minute"`
	RequestsPerDay    *int    `json:"requests_per_day"`
	// TokensPerMinute is the maximum tokens (cached prompt-cache reads excluded) per minute. 0 means unlimited.
	TokensPerMinute *int64 `json:"tokens_per_minute"`
	// DailyCostLimit is the user's daily cost budget in this org in major
	// currency units as a decimal string, for example "25.00". Omitted or null
	// leaves it unchanged, "0" means unlimited. Requires a license with cost budgets.
	DailyCostLimit json.RawMessage `json:"daily_cost_limit" swaggertype:"string" example:"25.00"`
	// MonthlyCostLimit is the user's monthly cost budget in this org in major
	// currency units as a decimal string, for example "500.00". Omitted or null
	// leaves it unchanged, "0" means unlimited. Requires a license with cost budgets.
	MonthlyCostLimit json.RawMessage `json:"monthly_cost_limit" swaggertype:"string" example:"500.00"`
}

// orgMembershipResponse is the JSON representation of an org membership returned by the API.
type orgMembershipResponse struct {
	ID                string `json:"id"`
	OrgID             string `json:"org_id"`
	UserID            string `json:"user_id"`
	Role              string `json:"role"`
	CreatedAt         string `json:"created_at"`
	DailyTokenLimit   int64  `json:"daily_token_limit"`
	MonthlyTokenLimit int64  `json:"monthly_token_limit"`
	RequestsPerMinute int    `json:"requests_per_minute"`
	RequestsPerDay    int    `json:"requests_per_day"`
	// TokensPerMinute is the maximum tokens (cached prompt-cache reads excluded) per minute. 0 means unlimited.
	TokensPerMinute int64 `json:"tokens_per_minute"`
	// DailyCostLimit is the daily cost budget as a decimal string in major
	// currency units. "0.00" means unlimited.
	DailyCostLimit money.Micros `json:"daily_cost_limit" swaggertype:"string" example:"25.00"`
	// MonthlyCostLimit is the monthly cost budget as a decimal string in major
	// currency units. "0.00" means unlimited.
	MonthlyCostLimit money.Micros `json:"monthly_cost_limit" swaggertype:"string" example:"500.00"`
}

// paginatedOrgMembershipsResponse wraps a page of org memberships with pagination metadata.
type paginatedOrgMembershipsResponse struct {
	Data    []orgMembershipResponse `json:"data"`
	HasMore bool                    `json:"has_more"`
	Cursor  string                  `json:"next_cursor,omitempty"`
	// Summary is present only when the request has summary=true.
	Summary *orgMembershipsSummaryResponse `json:"summary,omitempty"`
}

// orgMembershipsSummaryResponse holds aggregate figures over every membership
// of the org, independent of pagination.
type orgMembershipsSummaryResponse struct {
	// Total is the number of memberships in the org.
	Total int `json:"total"`
	// Admins is the number of memberships with an admin role (org_admin or system_admin).
	Admins int `json:"admins"`
}

// orgMembershipToResponse converts a db.OrgMembership to its API wire representation.
func orgMembershipToResponse(m *db.OrgMembership) orgMembershipResponse {
	return orgMembershipResponse{
		ID:                m.ID,
		OrgID:             m.OrgID,
		UserID:            m.UserID,
		Role:              m.Role,
		CreatedAt:         db.CanonicalTimestamp(m.CreatedAt),
		DailyTokenLimit:   m.DailyTokenLimit,
		MonthlyTokenLimit: m.MonthlyTokenLimit,
		RequestsPerMinute: m.RequestsPerMinute,
		RequestsPerDay:    m.RequestsPerDay,
		TokensPerMinute:   m.TokensPerMinute,
		DailyCostLimit:    m.DailyCostLimit,
		MonthlyCostLimit:  m.MonthlyCostLimit,
	}
}

// CreateOrgMembership handles POST /api/v1/orgs/:org_id/members.
// System admins may assign any role. Org admins may only assign the "member" role
// and may not add a user who is a system admin.
// On success the key cache is fully reloaded from the DB, mirroring
// UpdateOrgMembership, so that a user_key or session_key belonging to this
// user that was previously uncacheable for lack of a membership row (see
// auth.Cacheable) becomes usable on this instance immediately instead of
// waiting for the next periodic reload.
//
// @Summary      Add an org member
// @Description  Adds a user to the organization with the specified role. Only system admins may assign the org_admin role.
// @Tags         org-members
// @Accept       json
// @Produce      json
// @Param        org_id  path      string                       true  "Organization ID"
// @Param        body    body      createOrgMembershipRequest   true  "Membership parameters"
// @Success      201     {object}  orgMembershipResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      409     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/members [post]
func (h *Handler) CreateOrgMembership(c fiber.Ctx) error {
	orgID := c.Params("org_id")

	keyInfo, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}
	isSystemAdmin := auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin)

	var req createOrgMembershipRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	if req.UserID == "" {
		return apierror.BadRequest(c, "user_id is required")
	}
	if req.Role == "" {
		return apierror.BadRequest(c, "role is required")
	}
	if !validOrgMembershipRoles[req.Role] {
		return apierror.BadRequest(c, "role must be \"org_admin\" or \"member\"")
	}
	if !isSystemAdmin && req.Role == auth.RoleOrgAdmin {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "only system admins may assign the org_admin role")
	}

	if !isSystemAdmin {
		target, err := h.DB.GetUser(c.Context(), req.UserID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return apierror.BadRequest(c, "user not found")
			}
			h.Log.ErrorContext(c.Context(), "create org membership: get user", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to create org membership")
		}
		if target.IsSystemAdmin {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions")
		}
	}

	m, err := h.DB.CreateOrgMembership(c.Context(), db.CreateOrgMembershipParams{
		OrgID:  orgID,
		UserID: req.UserID,
		Role:   req.Role,
	})
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "user is already a member of this organization")
		}
		h.Log.ErrorContext(c.Context(), "create org membership", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to create org membership")
	}

	// Reload the key cache so a user_key or session_key belonging to req.UserID
	// that could not previously be cached for lack of a membership row (see
	// auth.Cacheable) becomes usable right away, here and on other instances.
	h.refreshKeyCaches(c.Context(), "create org membership", auth.KeyInvalidationReload)

	return c.Status(fiber.StatusCreated).JSON(orgMembershipToResponse(m))
}

// ListOrgMemberships handles GET /api/v1/orgs/:org_id/members.
// System admins may list memberships for any organization; org admins may only list
// memberships for their own organization.
//
// @Summary      List org members
// @Description  Returns a cursor-paginated list of organization memberships.
// @Tags         org-members
// @Produce      json
// @Param        org_id  path      string  true   "Organization ID"
// @Param        limit   query     int     false  "Page size (default 20, max 100)"
// @Param        cursor  query     string  false  "Pagination cursor (UUIDv7 of the last seen membership)"
// @Param        summary query     bool    false  "Include aggregate counts over all memberships"
// @Success      200     {object}  paginatedOrgMembershipsResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/members [get]
func (h *Handler) ListOrgMemberships(c fiber.Ctx) error {
	orgID := c.Params("org_id")

	if _, ok := requireOrgAccess(c, orgID); !ok {
		return nil
	}

	p, err := parsePagination(c)
	if err != nil {
		return apierror.BadRequest(c, err.Error())
	}

	memberships, err := h.DB.ListOrgMemberships(c.Context(), orgID, p.Cursor, p.Limit+1)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "list org memberships", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list org memberships")
	}

	hasMore := len(memberships) > p.Limit
	if hasMore {
		memberships = memberships[:p.Limit]
	}

	resp := paginatedOrgMembershipsResponse{
		Data:    make([]orgMembershipResponse, len(memberships)),
		HasMore: hasMore,
	}
	for i := range memberships {
		resp.Data[i] = orgMembershipToResponse(&memberships[i])
	}
	if hasMore && len(memberships) > 0 {
		resp.Cursor = memberships[len(memberships)-1].ID
	}
	if wantsSummary(c) {
		summary, err := h.DB.SummarizeOrgMemberships(c.Context(), orgID)
		if err != nil {
			h.Log.ErrorContext(c.Context(), "summarize org memberships", slog.String("error", err.Error()))
		} else {
			resp.Summary = &orgMembershipsSummaryResponse{Total: summary.Total, Admins: summary.Admins}
		}
	}
	return c.JSON(resp)
}

// UpdateOrgMembership handles PATCH /api/v1/orgs/:org_id/members/:membership_id.
// System admins may change a membership role to any valid value. Org admins may
// only change a role to "member". Both may also set the per-user token and rate
// limits, which apply across every API key the user owns in this org. A caller
// that is not a system admin may change its own membership as before, but may
// change another user's membership (role or limits) only when that user is not
// a system admin and holds a strictly lower org role than the caller. On
// success the key cache is fully reloaded from the DB so the new role and
// limits take effect immediately instead of waiting for the next periodic
// key cache reload.
//
// @Summary      Update an org membership
// @Description  Changes the role and/or per-user limits of an org membership. Only system admins may assign org_admin. Limits apply across all of the user's keys in this org and are enforced immediately.
// @Tags         org-members
// @Accept       json
// @Produce      json
// @Param        org_id         path      string                        true  "Organization ID"
// @Param        membership_id  path      string                        true  "Membership ID"
// @Param        body           body      updateOrgMembershipRequest    true  "Fields to update"
// @Success      200            {object}  orgMembershipResponse
// @Failure      400            {object}  swaggerErrorResponse
// @Failure      401            {object}  swaggerErrorResponse
// @Failure      403            {object}  swaggerErrorResponse
// @Failure      404            {object}  swaggerErrorResponse
// @Failure      500            {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/members/{membership_id} [patch]
func (h *Handler) UpdateOrgMembership(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	membershipID := c.Params("membership_id")

	keyInfo, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}
	isSystemAdmin := auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin)

	existing, err := h.DB.GetOrgMembership(c.Context(), membershipID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "org membership not found")
		}
		h.Log.ErrorContext(c.Context(), "update org membership: get", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get org membership")
	}
	if existing.OrgID != orgID {
		return apierror.NotFound(c, "org membership not found")
	}

	if status, msg, err := h.canActOnUser(c.Context(), keyInfo, orgID, existing.UserID, false); err != nil {
		h.Log.ErrorContext(c.Context(), "update org membership: authorize target", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to verify user access")
	} else if status != 0 {
		return apierror.Send(c, status, "forbidden", msg)
	}

	var req updateOrgMembershipRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	if req.Role != nil {
		if !validOrgMembershipRoles[*req.Role] {
			return apierror.BadRequest(c, "role must be \"org_admin\" or \"member\"")
		}
		if !isSystemAdmin && *req.Role == auth.RoleOrgAdmin {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "only system admins may assign the org_admin role")
		}
	}
	if req.DailyTokenLimit != nil && *req.DailyTokenLimit < 0 {
		return apierror.BadRequest(c, "daily_token_limit must be >= 0")
	}
	if req.MonthlyTokenLimit != nil && *req.MonthlyTokenLimit < 0 {
		return apierror.BadRequest(c, "monthly_token_limit must be >= 0")
	}
	if req.RequestsPerMinute != nil && *req.RequestsPerMinute < 0 {
		return apierror.BadRequest(c, "requests_per_minute must be >= 0")
	}
	if req.RequestsPerDay != nil && *req.RequestsPerDay < 0 {
		return apierror.BadRequest(c, "requests_per_day must be >= 0")
	}
	if req.TokensPerMinute != nil && *req.TokensPerMinute < 0 {
		return apierror.BadRequest(c, "tokens_per_minute must be >= 0")
	}
	if tokensPerMinuteTooLarge(req.TokensPerMinute) {
		return apierror.BadRequest(c, errTokensPerMinuteTooLarge)
	}
	costLimits, sent, err := parseCostLimits(c, req.DailyCostLimit, req.MonthlyCostLimit)
	if sent {
		return err
	}
	storedCost := func() (money.Micros, money.Micros, error) {
		return existing.DailyCostLimit, existing.MonthlyCostLimit, nil
	}
	costLimits, sent, err = h.rejectUnlicensedCostLimits(c, costLimits, storedCost, "org membership not found")
	if sent {
		return err
	}

	m, roleChanged, err := h.DB.ChangeOrgMembership(c.Context(), membershipID, db.UpdateOrgMembershipParams{
		Role:              req.Role,
		DailyTokenLimit:   req.DailyTokenLimit,
		MonthlyTokenLimit: req.MonthlyTokenLimit,
		RequestsPerMinute: req.RequestsPerMinute,
		RequestsPerDay:    req.RequestsPerDay,
		TokensPerMinute:   req.TokensPerMinute,
		DailyCostLimit:    costLimits.Daily,
		MonthlyCostLimit:  costLimits.Monthly,
	})
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "org membership not found")
		}
		h.Log.ErrorContext(c.Context(), "update org membership", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update org membership")
	}

	// Refresh the key cache from the DB so the new role and limits are
	// enforced immediately, here and on other instances. A full reload (rather
	// than patching entries in place) cannot lose a race with the periodic
	// reload: it always reflects the DB state as of when it ran.
	if roleChanged {
		h.refreshKeyCachesForRole(c.Context(), "update org membership", existing.UserID, existing.OrgID)
	} else {
		h.refreshKeyCaches(c.Context(), "update org membership", auth.KeyInvalidationReload)
	}

	return c.JSON(orgMembershipToResponse(m))
}

// DeleteOrgMembership handles DELETE /api/v1/orgs/:org_id/members/:membership_id.
// System admins may delete any membership. Other callers may delete their own
// membership, and the membership of another user in their own organization only
// when that user is not a system admin and holds a strictly lower org role.
// Every API key the removed user owns in this org is immediately evicted from the in-memory key cache (and, when Redis is
// configured, invalidated on other instances) so those keys stop
// authenticating without waiting for the next periodic cache reload. Keys the
// user owns in other organizations are unaffected.
//
// @Summary      Remove an org member
// @Description  Removes a user from the organization by deleting their membership record. Answers 409, removing nothing, when it is the only organization of a system admin, or when concurrent changes of system admins keep interfering with the removal (send it again). Answers 409 membership_changed, removing nothing, when the user keeps joining teams while the removal runs.
// @Tags         org-members
// @Produce      json
// @Param        org_id         path  string  true  "Organization ID"
// @Param        membership_id  path  string  true  "Membership ID"
// @Success      204            "No Content"
// @Failure      401            {object}  swaggerErrorResponse
// @Failure      403            {object}  swaggerErrorResponse
// @Failure      404            {object}  swaggerErrorResponse
// @Failure      409            {object}  swaggerErrorResponse
// @Failure      500            {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/members/{membership_id} [delete]
func (h *Handler) DeleteOrgMembership(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	membershipID := c.Params("membership_id")

	keyInfo, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}

	existing, err := h.DB.GetOrgMembership(c.Context(), membershipID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "org membership not found")
		}
		h.Log.ErrorContext(c.Context(), "delete org membership: get", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get org membership")
	}
	if existing.OrgID != orgID {
		return apierror.NotFound(c, "org membership not found")
	}

	if status, msg, err := h.canActOnUser(c.Context(), keyInfo, orgID, existing.UserID, false); err != nil {
		h.Log.ErrorContext(c.Context(), "delete org membership: authorize target", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to verify user access")
	} else if status != 0 {
		return apierror.Send(c, status, "forbidden", msg)
	}

	revoked, servers, err := h.DB.DeleteOrgMembership(c.Context(), membershipID)
	if err != nil {
		if errors.Is(err, db.ErrMembershipChanged) {
			return apierror.Send(c, fiber.StatusConflict, "membership_changed",
				"the user's team memberships changed while the removal ran; nothing was removed, try again")
		}
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "org membership not found")
		}
		if errors.Is(err, db.ErrSystemAdminsChanged) {
			return apierror.Conflict(c, adminsChangedMsg)
		}
		if errors.Is(err, db.ErrSoleOrgOfSystemAdmin) {
			return apierror.Conflict(c, "a system admin belongs only to this organization; add them to another organization first")
		}
		h.Log.ErrorContext(c.Context(), "delete org membership", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to delete org membership")
	}

	h.auditServersDeleted(c, "removed_with_membership", membershipID, servers)

	// Evict every cached key the removed user owns in this org so they stop
	// authenticating immediately instead of waiting for the next periodic
	// cache reload. Removing the membership row breaks the invariant
	// auth.Cacheable relies on (every user_key/session_key requires a
	// surviving membership in the key's own org), so leaving a stale cache
	// entry in place would let this user keep making requests under their old
	// role and limits until the next reload. The membership was already
	// deleted above; a failure here is logged only and never fails the
	// request.
	// The team-bound keys revoked with the membership are soft-deleted already
	// and no longer listed below. Evict exactly those hashes first, locally and
	// on peers, so a failed reload cannot leave them usable from a stale cache.
	for _, keyHash := range revoked {
		h.KeyCache.Delete(keyHash)
	}
	if h.Redis != nil && len(revoked) > 0 {
		go h.publishKeyInvalidations("delete org membership", revoked)
	}

	hashes, err := h.DB.ListActiveKeyHashesByUserInOrg(c.Context(), existing.UserID, orgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "delete org membership: list key hashes for cache eviction", slog.String("error", err.Error()))
	}
	for _, keyHash := range hashes {
		h.KeyCache.Delete(keyHash)

		if h.Redis != nil {
			if err := h.Redis.PublishInvalidation(c.Context(), voidredis.ChannelKeys, keyHash); err != nil {
				h.Log.LogAttrs(c.Context(), slog.LevelWarn, "redis: publish key invalidation failed",
					slog.String("error", err.Error()),
				)
			}
		}
	}

	h.refreshKeyCaches(c.Context(), "delete org membership", auth.KeyInvalidationReload)
	// The member's personal MCP servers were removed with the membership.
	h.afterMCPServersDeleted(c.Context(), servers...)

	return c.SendStatus(fiber.StatusNoContent)
}
