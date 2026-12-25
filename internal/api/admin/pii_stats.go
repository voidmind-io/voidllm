// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin

import (
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/db"
)

const (
	// piiStatsDefaultDays is the range of a statistics query without from.
	piiStatsDefaultDays = 30
	// piiStatsMaxDays is the longest range of one statistics query.
	piiStatsMaxDays = 400
)

// piiStatsTotal is the detection count of one group.
type piiStatsTotal struct {
	// Key is the group: a PII type, a team id (empty for requests without a
	// team) or a model name, depending on group_by.
	Key string `json:"key"`
	// Count is the number of PII values replaced.
	Count int64 `json:"count"`
}

// piiStatsDay is the detection count of one type on one UTC day.
type piiStatsDay struct {
	// Day is the UTC date, YYYY-MM-DD.
	Day string `json:"day"`
	// Type is the PII type.
	Type string `json:"type"`
	// Count is the number of PII values replaced.
	Count int64 `json:"count"`
}

// piiStatsResponse is the body of the PII statistics endpoints. It holds
// counts only; the proxy never stores the detected values.
type piiStatsResponse struct {
	// From is the start of the range (RFC3339, UTC), floored to the hour.
	From string `json:"from"`
	// To is the exclusive end of the range (RFC3339, UTC).
	To string `json:"to"`
	// GroupBy is the grouping of Totals: type, team or model.
	GroupBy string `json:"group_by"`
	// Total is the sum of all counts in the range.
	Total int64 `json:"total"`
	// Totals holds the counts per group, largest first.
	Totals []piiStatsTotal `json:"totals"`
	// Daily holds the counts per UTC day and type, for charts.
	Daily []piiStatsDay `json:"daily"`
}

// parsePIIStatsRange reads from and to. They default to the last 30 days, must
// be RFC3339 timestamps, from must not be after to and the range must not
// exceed 400 days. On failure it writes the 400 and returns false.
func parsePIIStatsRange(c fiber.Ctx) (from, to time.Time, ok bool) {
	from, to, ok = readPIIRange(c)
	if !ok || !checkPIIRangeLength(c, from, to) {
		return from, to, false
	}
	return from, to, true
}

// readPIIRange reads from and to, with their defaults, and checks their format
// and order. On failure it writes the 400 and returns false.
func readPIIRange(c fiber.Ctx) (from, to time.Time, ok bool) {
	to = time.Now().UTC()
	if s := c.Query("to"); s != "" {
		parsed, err := time.Parse(time.RFC3339, s)
		if err != nil {
			_ = apierror.BadRequest(c, "to must be a valid RFC3339 timestamp")
			return
		}
		to = parsed.UTC()
	}
	from = to.AddDate(0, 0, -piiStatsDefaultDays)
	if s := c.Query("from"); s != "" {
		parsed, err := time.Parse(time.RFC3339, s)
		if err != nil {
			_ = apierror.BadRequest(c, "from must be a valid RFC3339 timestamp")
			return
		}
		from = parsed.UTC()
	}
	if from.After(to) {
		_ = apierror.BadRequest(c, "from must not be after to")
		return
	}
	return from, to, true
}

// checkPIIRangeLength writes a 400 and returns false for a range longer than
// piiStatsMaxDays.
func checkPIIRangeLength(c fiber.Ctx, from, to time.Time) bool {
	if to.Sub(from) > piiStatsMaxDays*24*time.Hour {
		_ = apierror.BadRequest(c, "time range must not exceed 400 days")
		return false
	}
	return true
}

// piiStatsGroup validates group_by. Team statistics have no team grouping.
func piiStatsGroup(c fiber.Ctx, allowTeam bool) (db.PIIUsageGroup, bool) {
	switch g := db.PIIUsageGroup(c.Query("group_by", string(db.PIIGroupType))); g {
	case db.PIIGroupType, db.PIIGroupModel:
		return g, true
	case db.PIIGroupTeam:
		if allowTeam {
			return g, true
		}
	}
	if allowTeam {
		_ = apierror.BadRequest(c, "group_by must be one of: type, team, model")
	} else {
		_ = apierror.BadRequest(c, "group_by must be one of: type, model")
	}
	return "", false
}

// loadPIIStats runs a statistics query for the filter. On a database error it
// writes the 500 and returns false.
func (h *Handler) loadPIIStats(c fiber.Ctx, f db.PIIUsageFilter, group db.PIIUsageGroup) (piiStatsResponse, bool) {
	totals, daily, err := h.DB.PIIUsageStats(c.Context(), f, group)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "pii stats", slog.String("org_id", f.OrgID), slog.String("error", err.Error()))
		_ = apierror.InternalError(c, "failed to load PII statistics")
		return piiStatsResponse{}, false
	}
	resp := piiStatsResponse{
		From:    f.From.UTC().Truncate(time.Hour).Format(time.RFC3339),
		To:      f.To.UTC().Format(time.RFC3339),
		GroupBy: string(group),
		Totals:  make([]piiStatsTotal, 0, len(totals)),
		Daily:   make([]piiStatsDay, 0, len(daily)),
	}
	for _, t := range totals {
		resp.Totals = append(resp.Totals, piiStatsTotal{Key: t.Key, Count: t.Count})
		resp.Total += t.Count
	}
	for _, d := range daily {
		resp.Daily = append(resp.Daily, piiStatsDay{Day: d.Day, Type: d.PIIType, Count: d.Count})
	}
	return resp, true
}

// GetOrgPIIStats handles GET /api/v1/orgs/:org_id/pii/stats.
//
// @Summary      Get organization PII statistics
// @Description  Returns how many PII values were replaced in the organization's requests, grouped by type, team or model, plus a per-day series per type. Counts only: the values themselves are never stored. The range defaults to the last 30 days and is limited to 400 days. Requires the pii_governance license feature.
// @Tags         pii
// @Produce      json
// @Param        org_id    path      string  true   "Organization ID"
// @Param        from      query     string  false  "Start of the range (RFC3339), default 30 days before to. Floored to the hour: the bucket containing from counts"
// @Param        to        query     string  false  "Exclusive end of the range (RFC3339), default now. The bucket containing to counts only if to is past its start"
// @Param        group_by  query     string  false  "Grouping of totals: type, team or model"  Enums(type, team, model)  default(type)
// @Success      200       {object}  piiStatsResponse
// @Failure      400       {object}  swaggerErrorResponse
// @Failure      401       {object}  swaggerErrorResponse
// @Failure      403       {object}  swaggerErrorResponse
// @Failure      404       {object}  swaggerErrorResponse
// @Failure      500       {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/pii/stats [get]
func (h *Handler) GetOrgPIIStats(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	if _, ok := requireOrgAdmin(c, orgID); !ok {
		return nil
	}
	if !h.requirePIIGovernance(c) {
		return nil
	}
	if !h.requireOrgForPII(c, orgID) {
		return nil
	}
	group, ok := piiStatsGroup(c, true)
	if !ok {
		return nil
	}
	from, to, ok := parsePIIStatsRange(c)
	if !ok {
		return nil
	}
	resp, ok := h.loadPIIStats(c, db.PIIUsageFilter{OrgID: orgID, From: from, To: to}, group)
	if !ok {
		return nil
	}
	return c.JSON(resp)
}

// GetTeamPIIStats handles GET /api/v1/teams/:team_id/pii/stats.
//
// @Summary      Get team PII statistics
// @Description  Returns how many PII values were replaced in the team's requests, grouped by type or model, plus a per-day series per type. Counts only: the values themselves are never stored. The range defaults to the last 30 days and is limited to 400 days. Requires the pii_governance license feature.
// @Tags         pii
// @Produce      json
// @Param        team_id   path      string  true   "Team ID"
// @Param        from      query     string  false  "Start of the range (RFC3339), default 30 days before to. Floored to the hour: the bucket containing from counts"
// @Param        to        query     string  false  "Exclusive end of the range (RFC3339), default now. The bucket containing to counts only if to is past its start"
// @Param        group_by  query     string  false  "Grouping of totals: type or model"  Enums(type, model)  default(type)
// @Success      200       {object}  piiStatsResponse
// @Failure      400       {object}  swaggerErrorResponse
// @Failure      401       {object}  swaggerErrorResponse
// @Failure      403       {object}  swaggerErrorResponse
// @Failure      404       {object}  swaggerErrorResponse
// @Failure      500       {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /teams/{team_id}/pii/stats [get]
func (h *Handler) GetTeamPIIStats(c fiber.Ctx) error {
	_, team, ok := h.requireTeamAdmin(c, c.Params("team_id"))
	if !ok {
		return nil
	}
	if !h.requirePIIGovernance(c) {
		return nil
	}
	group, ok := piiStatsGroup(c, false)
	if !ok {
		return nil
	}
	from, to, ok := parsePIIStatsRange(c)
	if !ok {
		return nil
	}
	resp, ok := h.loadPIIStats(c, db.PIIUsageFilter{OrgID: team.OrgID, TeamID: team.ID, From: from, To: to}, group)
	if !ok {
		return nil
	}
	return c.JSON(resp)
}
