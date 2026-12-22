package admin

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
)

// dashboardStatsResponse is the JSON envelope returned by DashboardStats.
// Fields tagged with omitempty are only included when relevant to the caller's scope.
type dashboardStatsResponse struct {
	// Scope indicates the data boundary: "org", "team", or "user".
	Scope           string  `json:"scope"`
	ActiveKeys      int     `json:"active_keys"`
	TotalTeams      int     `json:"total_teams,omitempty"`
	TotalMembers    int     `json:"total_members,omitempty"`
	Requests24h     int64   `json:"requests_24h"`
	Tokens24h       int64   `json:"tokens_24h"`
	CostEstimate24h float64 `json:"cost_estimate_24h"`
	// ModelsHealthy is the count of registered models whose current health
	// status is "healthy". Zero when health monitoring is not enabled.
	ModelsHealthy int `json:"models_healthy"`
	// ModelsUnhealthy is the count of registered models whose current health
	// status is "unhealthy". Zero when health monitoring is not enabled.
	ModelsUnhealthy int `json:"models_unhealthy"`
	// ModelsDegraded is the count of registered models whose current health
	// status is "degraded". Zero when health monitoring is not enabled.
	ModelsDegraded int `json:"models_degraded"`
	// ModelsUnknown is the count of registered models whose current health
	// status is "unknown" (e.g. no applicable probe ran yet for that
	// provider/model type). Zero when health monitoring is not enabled.
	ModelsUnknown int `json:"models_unknown"`
}

// DashboardStats handles GET /api/v1/dashboard/stats.
// Returns aggregate counts and 24-hour usage metrics scoped to the caller's role:
//
// @Summary      Get dashboard statistics
// @Description  Returns aggregate key counts and 24-hour usage metrics. Scope is determined by the caller's role: org (admin), team (team_admin), or user (member).
// @Tags         dashboard
// @Produce      json
// @Success      200  {object}  dashboardStatsResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      500  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /dashboard/stats [get]
//   - system_admin / org_admin: org-wide counts and usage.
//   - team admin (of one or more teams): counts and usage over the teams the
//     caller administers; a team-scoped machine key sees its own team, and one
//     without a team gets empty team stats.
//   - member: per-user key count and usage.
func (h *Handler) DashboardStats(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.InternalError(c, "failed to load dashboard stats")
	}

	ctx := c.Context()
	orgID := keyInfo.OrgID
	from := time.Now().UTC().Add(-24 * time.Hour)
	filter := db.UsageFilter{OrgID: orgID}

	var resp dashboardStatsResponse

	teamIDs, err := h.dashboardTeamIDs(ctx, keyInfo)
	if err != nil {
		h.Log.LogAttrs(ctx, slog.LevelError, "dashboard: list admin teams",
			slog.String("org_id", orgID),
			slog.String("error", err.Error()),
		)
		return apierror.InternalError(c, "failed to load dashboard stats")
	}

	switch {
	case keyInfo.Role == auth.RoleSystemAdmin || keyInfo.Role == auth.RoleOrgAdmin:
		resp.Scope = "org"

		keys, err := h.DB.CountActiveKeys(ctx, orgID)
		if err != nil {
			h.Log.LogAttrs(ctx, slog.LevelError, "dashboard: count keys",
				slog.String("org_id", orgID),
				slog.String("error", err.Error()),
			)
			return apierror.InternalError(c, "failed to load dashboard stats")
		}

		teams, err := h.DB.CountTeams(ctx, orgID)
		if err != nil {
			h.Log.LogAttrs(ctx, slog.LevelError, "dashboard: count teams",
				slog.String("org_id", orgID),
				slog.String("error", err.Error()),
			)
			return apierror.InternalError(c, "failed to load dashboard stats")
		}

		members, err := h.DB.CountOrgMembers(ctx, orgID)
		if err != nil {
			h.Log.LogAttrs(ctx, slog.LevelError, "dashboard: count org members",
				slog.String("org_id", orgID),
				slog.String("error", err.Error()),
			)
			return apierror.InternalError(c, "failed to load dashboard stats")
		}

		resp.ActiveKeys = keys
		resp.TotalTeams = teams
		resp.TotalMembers = members

	case len(teamIDs) > 0:
		resp.Scope = "team"
		filter.TeamIDs = teamIDs

		for _, teamID := range teamIDs {
			keys, err := h.DB.CountTeamKeys(ctx, teamID)
			if err != nil {
				h.Log.LogAttrs(ctx, slog.LevelError, "dashboard: count team keys",
					slog.String("team_id", teamID),
					slog.String("error", err.Error()),
				)
				return apierror.InternalError(c, "failed to load dashboard stats")
			}

			members, err := h.DB.CountTeamMembers(ctx, teamID)
			if err != nil {
				h.Log.LogAttrs(ctx, slog.LevelError, "dashboard: count team members",
					slog.String("team_id", teamID),
					slog.String("error", err.Error()),
				)
				return apierror.InternalError(c, "failed to load dashboard stats")
			}

			resp.ActiveKeys += keys
			resp.TotalMembers += members
		}

	case keyInfo.UserID == "" && keyInfo.Role == auth.RoleTeamAdmin:
		// Team-scoped machine key without a team association: return an empty
		// scoped response.
		resp.Scope = "team"
		return c.JSON(resp)

	default: // RoleMember
		resp.Scope = "user"
		filter.UserID = keyInfo.UserID

		keys, err := h.DB.CountUserKeys(ctx, orgID, keyInfo.UserID)
		if err != nil {
			h.Log.LogAttrs(ctx, slog.LevelError, "dashboard: count user keys",
				slog.String("org_id", orgID),
				slog.String("user_id", keyInfo.UserID),
				slog.String("error", err.Error()),
			)
			return apierror.InternalError(c, "failed to load dashboard stats")
		}

		resp.ActiveKeys = keys
	}

	agg, err := h.DB.GetHourlyUsageTotals(ctx, filter, from)
	if err != nil {
		h.Log.LogAttrs(ctx, slog.LevelError, "dashboard: get scoped usage",
			slog.String("org_id", orgID),
			slog.String("scope", resp.Scope),
			slog.String("error", err.Error()),
		)
		return apierror.InternalError(c, "failed to load dashboard stats")
	}

	resp.Requests24h = agg.TotalRequests
	resp.Tokens24h = agg.TotalTokens
	resp.CostEstimate24h = agg.CostEstimate

	if h.HealthChecker != nil {
		for _, mh := range h.HealthChecker.GetAllHealth() {
			switch mh.Status {
			case "healthy":
				resp.ModelsHealthy++
			case "unhealthy":
				resp.ModelsUnhealthy++
			case "degraded":
				resp.ModelsDegraded++
			case "unknown":
				resp.ModelsUnknown++
			}
		}
	}

	return c.JSON(resp)
}

// dashboardTeamIDs returns the teams the dashboard of a caller below org_admin
// is scoped to: the teams a person administers by their team_memberships role,
// or the own team of a team-scoped machine key. It returns nil for org admins
// and above and for callers who administer no team.
func (h *Handler) dashboardTeamIDs(ctx context.Context, keyInfo *auth.KeyInfo) ([]string, error) {
	if auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		return nil, nil
	}
	if keyInfo.UserID != "" {
		ids, err := h.DB.ListAdminTeamIDs(ctx, keyInfo.UserID, keyInfo.OrgID)
		if err != nil {
			return nil, fmt.Errorf("list admin teams: %w", err)
		}
		return ids, nil
	}
	if auth.HasRole(keyInfo.Role, auth.RoleTeamAdmin) && keyInfo.TeamID != "" {
		return []string{keyInfo.TeamID}, nil
	}
	return nil, nil
}
