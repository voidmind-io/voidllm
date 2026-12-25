package admin

import (
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/money"
)

// slugRegex validates that a slug consists of lowercase alphanumeric characters
// and hyphens, starts and ends with an alphanumeric character, and is between
// 2 and 63 characters long.
var slugRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,61}[a-z0-9]$`)

// createOrgRequest is the JSON body accepted by CreateOrg.
type createOrgRequest struct {
	Name              string  `json:"name"`
	Slug              string  `json:"slug"`
	Timezone          *string `json:"timezone"`
	DailyTokenLimit   int64   `json:"daily_token_limit"`
	MonthlyTokenLimit int64   `json:"monthly_token_limit"`
	RequestsPerMinute int     `json:"requests_per_minute"`
	RequestsPerDay    int     `json:"requests_per_day"`
	// TokensPerMinute is the maximum tokens (cached prompt-cache reads excluded) per minute. 0 means unlimited.
	TokensPerMinute int64 `json:"tokens_per_minute"`
	// DailyCostLimit is the daily cost budget in major currency units as a
	// decimal string, for example "25.00". "0" or omitted means unlimited.
	// Requires a license with cost budgets.
	DailyCostLimit json.RawMessage `json:"daily_cost_limit" swaggertype:"string" example:"25.00"`
	// MonthlyCostLimit is the monthly cost budget in major currency units as a
	// decimal string, for example "500.00". "0" or omitted means unlimited.
	// Requires a license with cost budgets.
	MonthlyCostLimit json.RawMessage `json:"monthly_cost_limit" swaggertype:"string" example:"500.00"`
}

// updateOrgRequest is the JSON body accepted by UpdateOrg.
// All fields are optional; a nil pointer means the field is left unchanged.
type updateOrgRequest struct {
	Name              *string `json:"name"`
	Slug              *string `json:"slug"`
	Timezone          *string `json:"timezone"`
	DailyTokenLimit   *int64  `json:"daily_token_limit"`
	MonthlyTokenLimit *int64  `json:"monthly_token_limit"`
	RequestsPerMinute *int    `json:"requests_per_minute"`
	RequestsPerDay    *int    `json:"requests_per_day"`
	// TokensPerMinute is the maximum tokens (cached prompt-cache reads excluded) per minute. 0 means unlimited.
	TokensPerMinute *int64 `json:"tokens_per_minute"`
	// MCPPersonalServersEnabled switches whether members may create personal
	// MCP servers. Omitted or null leaves it unchanged. Switching it off does
	// not remove or disable personal servers that already exist.
	MCPPersonalServersEnabled *bool `json:"mcp_personal_servers_enabled"`
	// DailyCostLimit is the daily cost budget in major currency units as a
	// decimal string, for example "25.00". Omitted or null leaves it
	// unchanged, "0" means unlimited. Requires a license with cost budgets.
	DailyCostLimit json.RawMessage `json:"daily_cost_limit" swaggertype:"string" example:"25.00"`
	// MonthlyCostLimit is the monthly cost budget in major currency units as a
	// decimal string, for example "500.00". Omitted or null leaves it
	// unchanged, "0" means unlimited. Requires a license with cost budgets.
	MonthlyCostLimit json.RawMessage `json:"monthly_cost_limit" swaggertype:"string" example:"500.00"`
}

// orgResponse is the JSON representation of an organization returned by the API.
type orgResponse struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	Slug              string  `json:"slug"`
	Timezone          *string `json:"timezone,omitempty"`
	DailyTokenLimit   int64   `json:"daily_token_limit"`
	MonthlyTokenLimit int64   `json:"monthly_token_limit"`
	RequestsPerMinute int     `json:"requests_per_minute"`
	RequestsPerDay    int     `json:"requests_per_day"`
	// TokensPerMinute is the maximum tokens (cached prompt-cache reads excluded) per minute. 0 means unlimited.
	TokensPerMinute int64 `json:"tokens_per_minute"`
	// MCPPersonalServersEnabled reports whether members may create personal
	// MCP servers in this organization.
	MCPPersonalServersEnabled bool `json:"mcp_personal_servers_enabled"`
	// DailyCostLimit is the daily cost budget as a decimal string in major
	// currency units. "0.00" means unlimited.
	DailyCostLimit money.Micros `json:"daily_cost_limit" swaggertype:"string" example:"25.00"`
	// MonthlyCostLimit is the monthly cost budget as a decimal string in major
	// currency units. "0.00" means unlimited.
	MonthlyCostLimit money.Micros `json:"monthly_cost_limit" swaggertype:"string" example:"500.00"`
	MemberCount      int          `json:"member_count"`
	TeamCount        int          `json:"team_count"`
	CreatedAt        string       `json:"created_at"`
	UpdatedAt        string       `json:"updated_at"`
	DeletedAt        *string      `json:"deleted_at,omitempty"`
}

// paginatedOrgsResponse wraps a page of organizations with pagination metadata.
type paginatedOrgsResponse struct {
	Data    []orgResponse `json:"data"`
	HasMore bool          `json:"has_more"`
	Cursor  string        `json:"next_cursor,omitempty"`
	// Summary is present only when the request has summary=true.
	Summary *orgsSummaryResponse `json:"summary,omitempty"`
}

// orgsSummaryResponse holds aggregate figures over every organization the
// caller can list, independent of pagination.
type orgsSummaryResponse struct {
	// Total is the number of organizations in scope.
	Total int `json:"total"`
	// Members is the sum of the member counts of the organizations in scope.
	Members int `json:"members"`
	// Teams is the sum of the active team counts of the organizations in scope.
	Teams int `json:"teams"`
}

// orgToResponse converts a db.OrgWithCounts to its API wire representation,
// including the computed member_count and team_count fields. For
// soft-deleted organizations the slug is stripped of its tombstone suffix
// (see db.StripTombstone) so admins viewing include_deleted listings see the
// original slug rather than the mangled one used to free it for reuse.
func orgToResponse(o *db.OrgWithCounts) orgResponse {
	slug := o.Slug
	if o.DeletedAt != nil {
		slug = db.StripTombstone(slug, o.ID)
	}
	return orgResponse{
		ID:                        o.ID,
		Name:                      o.Name,
		Slug:                      slug,
		Timezone:                  o.Timezone,
		DailyTokenLimit:           o.DailyTokenLimit,
		MonthlyTokenLimit:         o.MonthlyTokenLimit,
		RequestsPerMinute:         o.RequestsPerMinute,
		RequestsPerDay:            o.RequestsPerDay,
		TokensPerMinute:           o.TokensPerMinute,
		DailyCostLimit:            o.DailyCostLimit,
		MCPPersonalServersEnabled: o.MCPPersonalServersEnabled,
		MonthlyCostLimit:          o.MonthlyCostLimit,
		MemberCount:               o.MemberCount,
		TeamCount:                 o.TeamCount,
		CreatedAt:                 db.CanonicalTimestamp(o.CreatedAt),
		UpdatedAt:                 db.CanonicalTimestamp(o.UpdatedAt),
		DeletedAt:                 db.CanonicalTimestampPtr(o.DeletedAt),
	}
}

// CreateOrg handles POST /api/v1/orgs.
// Only system admins may create organizations.
//
// @Summary      Create an organization
// @Description  Creates a new organization. Only system admins may call this endpoint.
// @Tags         orgs
// @Accept       json
// @Produce      json
// @Param        body  body      createOrgRequest  true  "Organization parameters"
// @Success      201   {object}  orgResponse
// @Failure      400   {object}  swaggerErrorResponse
// @Failure      401   {object}  swaggerErrorResponse
// @Failure      403   {object}  swaggerErrorResponse
// @Failure      409   {object}  swaggerErrorResponse
// @Failure      500   {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs [post]
func (h *Handler) CreateOrg(c fiber.Ctx) error {
	var req createOrgRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	if sent, err := rejectNegativeLimits(c, &req.DailyTokenLimit, &req.MonthlyTokenLimit, &req.RequestsPerMinute, &req.RequestsPerDay, &req.TokensPerMinute); sent {
		return err
	}
	costLimits, sent, err := parseCostLimits(c, req.DailyCostLimit, req.MonthlyCostLimit)
	if sent {
		return err
	}
	if req.Name == "" {
		return apierror.BadRequest(c, "name is required")
	}
	if req.Slug == "" {
		return apierror.BadRequest(c, "slug is required")
	}
	if !slugRegex.MatchString(req.Slug) {
		return apierror.BadRequest(c, "slug must be lowercase alphanumeric with hyphens, 2-63 characters")
	}
	if _, sent, err := h.rejectUnlicensedCostLimits(c, costLimits, nil, ""); sent {
		return err
	}

	lic := h.License.Load()
	if lic.MaxOrgs() > 0 {
		count, err := h.DB.CountOrgs(c.Context())
		if err != nil {
			h.Log.ErrorContext(c.Context(), "create org: count orgs", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to check organization limit")
		}
		if count >= lic.MaxOrgs() {
			return apierror.Send(c, fiber.StatusForbidden, "limit_reached",
				"organization limit reached for your plan")
		}
	}

	created, err := h.DB.CreateOrg(c.Context(), db.CreateOrgParams{
		Name:              req.Name,
		Slug:              req.Slug,
		Timezone:          req.Timezone,
		DailyTokenLimit:   req.DailyTokenLimit,
		MonthlyTokenLimit: req.MonthlyTokenLimit,
		RequestsPerMinute: req.RequestsPerMinute,
		RequestsPerDay:    req.RequestsPerDay,
		TokensPerMinute:   req.TokensPerMinute,
		DailyCostLimit:    costLimits.dailyValue(),
		MonthlyCostLimit:  costLimits.monthlyValue(),
	})
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "organization slug already exists")
		}
		if errors.Is(err, db.ErrReservedValue) {
			return apierror.BadRequest(c, `slug must not contain ":deleted:"`)
		}
		h.Log.ErrorContext(c.Context(), "create org", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to create organization")
	}

	org, err := h.DB.GetOrgWithCounts(c.Context(), created.ID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "create org: get with counts", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to retrieve organization")
	}

	audit.SetOrg(c, org.ID)
	return c.Status(fiber.StatusCreated).JSON(orgToResponse(org))
}

// GetOrg handles GET /api/v1/orgs/:org_id.
// System admins may fetch any organization; org admins and members may only fetch their own.
//
// @Summary      Get an organization
// @Description  Returns a single organization. System admins may fetch any org; other roles may only fetch their own.
// @Tags         orgs
// @Produce      json
// @Param        org_id  path      string  true  "Organization ID"
// @Success      200     {object}  orgResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id} [get]
func (h *Handler) GetOrg(c fiber.Ctx) error {
	id := c.Params("org_id")

	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	if !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) && keyInfo.OrgID != id {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions")
	}

	org, err := h.DB.GetOrgWithCounts(c.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "organization not found")
		}
		h.Log.ErrorContext(c.Context(), "get org", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get organization")
	}
	return c.JSON(orgToResponse(org))
}

// ListOrgs handles GET /api/v1/orgs.
// System admins receive a cursor-paginated list of all organizations.
// All other roles receive a single-item list containing only their own organization.
// Accepts query parameters: limit (int, default 20, max 100), cursor (UUIDv7 string),
// and include_deleted=true (system admin only).
//
// @Summary      List organizations
// @Description  System admins get a paginated list of all orgs; other roles receive only their own org.
// @Tags         orgs
// @Produce      json
// @Param        limit            query     int     false  "Page size (default 20, max 100)"
// @Param        cursor           query     string  false  "Pagination cursor (UUIDv7 of the last seen org)"
// @Param        include_deleted  query     bool    false  "Include soft-deleted orgs (system admin only)"
// @Param        summary          query     bool    false  "Include aggregate counts over the whole visible scope"
// @Success      200              {object}  paginatedOrgsResponse
// @Failure      400              {object}  swaggerErrorResponse
// @Failure      401              {object}  swaggerErrorResponse
// @Failure      403              {object}  swaggerErrorResponse
// @Failure      500              {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs [get]
func (h *Handler) ListOrgs(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}

	p, err := parsePagination(c)
	if err != nil {
		return apierror.BadRequest(c, err.Error())
	}
	includeDeleted := c.Query("include_deleted") == "true" && auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin)

	if !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) {
		org, err := h.DB.GetOrgWithCounts(c.Context(), keyInfo.OrgID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				resp := paginatedOrgsResponse{Data: []orgResponse{}}
				if wantsSummary(c) {
					resp.Summary = &orgsSummaryResponse{}
				}
				return c.JSON(resp)
			}
			h.Log.ErrorContext(c.Context(), "list orgs", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to list organizations")
		}
		resp := paginatedOrgsResponse{Data: []orgResponse{orgToResponse(org)}}
		if wantsSummary(c) {
			resp.Summary = &orgsSummaryResponse{Total: 1, Members: org.MemberCount, Teams: org.TeamCount}
		}
		return c.JSON(resp)
	}

	orgs, err := h.DB.ListOrgsWithCounts(c.Context(), p.Cursor, p.Limit+1, includeDeleted)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "list orgs", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list organizations")
	}

	hasMore := len(orgs) > p.Limit
	if hasMore {
		orgs = orgs[:p.Limit]
	}

	resp := paginatedOrgsResponse{
		Data:    make([]orgResponse, len(orgs)),
		HasMore: hasMore,
	}
	for i := range orgs {
		resp.Data[i] = orgToResponse(&orgs[i])
	}
	if hasMore && len(orgs) > 0 {
		resp.Cursor = orgs[len(orgs)-1].ID
	}
	if wantsSummary(c) {
		summary, err := h.DB.SummarizeOrgs(c.Context(), includeDeleted)
		if err != nil {
			h.Log.ErrorContext(c.Context(), "summarize orgs", slog.String("error", err.Error()))
		} else {
			resp.Summary = &orgsSummaryResponse{Total: summary.Total, Members: summary.Members, Teams: summary.Teams}
		}
	}
	return c.JSON(resp)
}

// UpdateOrg handles PATCH /api/v1/orgs/:org_id.
// System admins may update any organization; org admins may update only their own.
//
// @Summary      Update an organization
// @Description  Updates the organization. System admins may update any org; org admins may only update their own.
// @Tags         orgs
// @Accept       json
// @Produce      json
// @Param        org_id  path      string            true  "Organization ID"
// @Param        body    body      updateOrgRequest  true  "Fields to update"
// @Success      200     {object}  orgResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      409     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id} [patch]
func (h *Handler) UpdateOrg(c fiber.Ctx) error {
	id := c.Params("org_id")

	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	isSystemAdmin := auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin)
	isOrgAdminOfTarget := auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) && keyInfo.OrgID == id
	if !isSystemAdmin && !isOrgAdminOfTarget {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions")
	}

	var req updateOrgRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	if sent, err := rejectNegativeLimits(c, req.DailyTokenLimit, req.MonthlyTokenLimit, req.RequestsPerMinute, req.RequestsPerDay, req.TokensPerMinute); sent {
		return err
	}
	costLimits, sent, err := parseCostLimits(c, req.DailyCostLimit, req.MonthlyCostLimit)
	if sent {
		return err
	}
	if req.Slug != nil && !slugRegex.MatchString(*req.Slug) {
		return apierror.BadRequest(c, "slug must be lowercase alphanumeric with hyphens, 2-63 characters")
	}
	loadCurrent := func() (money.Micros, money.Micros, error) {
		org, getErr := h.DB.GetOrg(c.Context(), id)
		if getErr != nil {
			return 0, 0, getErr
		}
		return org.DailyCostLimit, org.MonthlyCostLimit, nil
	}
	costLimits, sent, err = h.rejectUnlicensedCostLimits(c, costLimits, loadCurrent, "organization not found")
	if sent {
		return err
	}

	_, err = h.DB.UpdateOrg(c.Context(), id, db.UpdateOrgParams{
		Name:              req.Name,
		Slug:              req.Slug,
		Timezone:          req.Timezone,
		DailyTokenLimit:   req.DailyTokenLimit,
		MonthlyTokenLimit: req.MonthlyTokenLimit,
		RequestsPerMinute: req.RequestsPerMinute,
		RequestsPerDay:    req.RequestsPerDay,
		TokensPerMinute:   req.TokensPerMinute,
		DailyCostLimit:    costLimits.Daily,
		MonthlyCostLimit:  costLimits.Monthly,

		MCPPersonalServersEnabled: req.MCPPersonalServersEnabled,
	})
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "organization not found")
		}
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "organization slug already exists")
		}
		if errors.Is(err, db.ErrReservedValue) {
			return apierror.BadRequest(c, `slug must not contain ":deleted:"`)
		}
		h.Log.ErrorContext(c.Context(), "update org", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update organization")
	}

	// Org limits are cached inside every key's KeyInfo: reload locally and on
	// other instances so the change applies immediately.
	h.refreshKeyCaches(c.Context(), "update org", auth.KeyInvalidationOrgPrefix+id)

	org, err := h.DB.GetOrgWithCounts(c.Context(), id)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "update org: get with counts", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to retrieve organization")
	}

	return c.JSON(orgToResponse(org))
}

// DeleteOrg handles DELETE /api/v1/orgs/:org_id.
// Only system admins may delete organizations. Deletion is a soft-delete. The
// org's MCP servers, SSO configuration and alert channels are removed with it.
//
// @Summary      Delete an organization
// @Description  Soft-deletes an organization. Only system admins may call this endpoint. Refused with 409 while a system admin belongs to no other organization.
// @Tags         orgs
// @Produce      json
// @Param        org_id  path  string  true  "Organization ID"
// @Success      204     "No Content"
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      409     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id} [delete]
func (h *Handler) DeleteOrg(c fiber.Ctx) error {
	id := c.Params("org_id")

	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	if !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions")
	}

	servers, err := h.DB.DeleteOrg(c.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "organization not found")
		}
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "delete blocked: another row occupies the reserved deleted-name for this record; rename it and retry")
		}
		if errors.Is(err, db.ErrSoleOrgOfSystemAdmin) {
			return apierror.Conflict(c, "a system admin belongs only to this organization; add them to another organization first")
		}
		h.Log.ErrorContext(c.Context(), "delete org", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to delete organization")
	}

	h.auditServersDeleted(c, "removed_with_org", id, servers)

	// Evict every cached key of the organization by its hash, so the keys stop
	// authenticating also when the reload below fails. The hashes come from the
	// database so that keys created on other instances are found too. A lookup
	// failure is logged and not fatal.
	hashes, err := h.DB.ListActiveKeyHashesByOrg(c.Context(), id)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "delete org: list key hashes for cache eviction", slog.String("error", err.Error()))
	}
	for _, keyHash := range hashes {
		h.KeyCache.Delete(keyHash)
	}
	if h.Redis != nil && len(hashes) > 0 {
		go h.publishKeyInvalidations("delete org", hashes)
	}

	// A failed reload leaves whatever is cached: keys the lookup above did not
	// return, or keys that a load already running has put back. Remove them.
	if !h.refreshKeyCaches(c.Context(), "delete org", auth.KeyInvalidationOrgPrefix+id) {
		h.removeCachedKeys(func(ki auth.KeyInfo) bool { return ki.OrgID == id })
	}

	// Keys go first, see DeleteTeam for the reason.
	h.refreshPIIPolicies(c)
	// The org's MCP servers were removed with it.
	h.afterMCPServersDeleted(c.Context(), servers...)

	return c.SendStatus(fiber.StatusNoContent)
}
