package admin

import (
	"errors"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
)

const (
	// budgetWarnPercent is the usage percentage from which a budget is
	// reported in budgetStatusResponse.Warnings.
	budgetWarnPercent = 80.0
	// maxBudgetStatusEntries caps the number of budgets in one response.
	maxBudgetStatusEntries = 50
	// maxBudgetSubjects caps the number of scopes whose usage is read for one
	// response. Each scope kind is loaded newest first and the total is cut
	// to this size, so an org with more limited scopes lists the top
	// maxBudgetStatusEntries budgets of the newest maxBudgetSubjects scopes.
	maxBudgetSubjects = 500
)

// budgetStatusEntry is the usage of one budget (scope, metric and window) in
// its current UTC window.
type budgetStatusEntry struct {
	// Scope is "org", "team", "user" or "key".
	Scope string `json:"scope"`
	// ScopeID is the ID of the org, team, user or key.
	ScopeID string `json:"scope_id"`
	// Name is the display name of the scope.
	Name string `json:"name"`
	// Metric is "tokens" or "cost".
	Metric string `json:"metric"`
	// Window is "daily" or "monthly".
	Window string `json:"window"`
	// Limit is the configured limit: a base-10 integer for tokens, a decimal
	// amount such as "25.00" for cost.
	Limit string `json:"limit"`
	// Used is the usage in the current window, formatted like Limit.
	Used string `json:"used"`
	// Percent is used/limit*100 and may exceed 100.
	Percent float64 `json:"percent"`
	// ResetsAt is the end of the current window (UTC, RFC3339).
	ResetsAt string `json:"resets_at"`
}

// budgetStatusResponse is the JSON envelope returned by BudgetStatus.
type budgetStatusResponse struct {
	// Currency is the ISO 4217 code that cost values are denominated in.
	Currency string `json:"currency"`
	// CostEnforced reports whether the license enforces cost budgets.
	CostEnforced bool `json:"cost_enforced"`
	// UnpricedModels lists the models without any configured price; their
	// requests count as zero cost.
	UnpricedModels []string `json:"unpriced_models"`
	// Budgets lists the visible budgets, highest percent first.
	Budgets []budgetStatusEntry `json:"budgets"`
	// Warnings lists the budgets at or above 80 percent.
	Warnings []budgetStatusEntry `json:"warnings"`
}

// budgetSubject is a scope with its configured limits, before usage is
// attached.
type budgetSubject struct {
	scope       string
	id          string
	name        string
	counterKey  string
	dailyTok    int64
	monthlyTok  int64
	dailyCost   money.Micros
	monthlyCost money.Micros
}

// BudgetStatus handles GET /api/v1/budgets/status.
// It reports the usage of every token and cost budget visible to the caller,
// read from the same counters that enforce the budgets.
//
// @Summary      Get budget status
// @Description  Returns the current daily and monthly usage of the token and cost budgets visible to the caller. org_admin and above see the org, its teams, users and keys with limits; team_admin sees their team, its keys and their own user and keys; members see only their own. Usage windows are UTC days and months.
// @Tags         budgets
// @Produce      json
// @Success      200  {object}  budgetStatusResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      500  {object}  swaggerErrorResponse
// @Failure      503  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /budgets/status [get]
func (h *Handler) BudgetStatus(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Unauthorized(c, "missing authentication")
	}
	ctx := c.Context()

	subjects, err := h.budgetSubjects(c, keyInfo)
	if err != nil {
		h.Log.LogAttrs(ctx, slog.LevelError, "budget status: load limits",
			slog.String("org_id", keyInfo.OrgID),
			slog.String("error", err.Error()),
		)
		return apierror.InternalError(c, "failed to load budget status")
	}

	// The windows and reset times derive from one instant taken before the
	// snapshot. When the UTC day rolled over while the snapshot was read, the
	// usage may belong to either day, so it is read once more under the new
	// instant.
	now := h.budgetNow()
	usage, err := h.budgetUsage(c, keyInfo.OrgID, subjects)
	if err == nil {
		if after := h.budgetNow(); !sameUTCDay(now, after) {
			now = after
			usage, err = h.budgetUsage(c, keyInfo.OrgID, subjects)
		}
	}
	if err != nil {
		return apierror.Send(c, fiber.StatusServiceUnavailable, "unavailable", "budget usage is temporarily unavailable")
	}
	dayReset := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
	monthReset := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)

	var entries []budgetStatusEntry
	for _, s := range subjects {
		u := usage[s.counterKey]
		entries = appendTokenEntry(entries, s, "daily", s.dailyTok, u.Daily.Tokens, dayReset)
		entries = appendTokenEntry(entries, s, "monthly", s.monthlyTok, u.Monthly.Tokens, monthReset)
		entries = appendCostEntry(entries, s, "daily", s.dailyCost, u.Daily.CostNanos, dayReset)
		entries = appendCostEntry(entries, s, "monthly", s.monthlyCost, u.Monthly.CostNanos, monthReset)
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Percent > entries[j].Percent })
	if len(entries) > maxBudgetStatusEntries {
		entries = entries[:maxBudgetStatusEntries]
	}

	resp := budgetStatusResponse{
		Currency:       h.Currency,
		CostEnforced:   h.License != nil && license.CostBudgetsEnabled(h.License.Load()),
		UnpricedModels: h.unpricedModels(keyInfo),
		Budgets:        entries,
		Warnings:       []budgetStatusEntry{},
	}
	if resp.Budgets == nil {
		resp.Budgets = []budgetStatusEntry{}
	}
	for _, e := range entries {
		if e.Percent >= budgetWarnPercent {
			resp.Warnings = append(resp.Warnings, e)
		}
	}
	return c.JSON(resp)
}

// budgetPercent returns used/limit*100 rounded to two decimals, so the value
// carries no floating-point artifacts. limit must be positive.
func budgetPercent(used, limit int64) float64 {
	return math.Round(float64(used)/float64(limit)*10000) / 100
}

// appendTokenEntry appends the token budget of s in one window when limit is
// set.
func appendTokenEntry(dst []budgetStatusEntry, s budgetSubject, window string, limit, used int64, resetsAt time.Time) []budgetStatusEntry {
	if limit <= 0 {
		return dst
	}
	return append(dst, budgetStatusEntry{
		Scope:    s.scope,
		ScopeID:  s.id,
		Name:     s.name,
		Metric:   "tokens",
		Window:   window,
		Limit:    strconv.FormatInt(limit, 10),
		Used:     strconv.FormatInt(used, 10),
		Percent:  budgetPercent(used, int64(limit)),
		ResetsAt: resetsAt.Format(time.RFC3339),
	})
}

// appendCostEntry appends the cost budget of s in one window when limit is
// set. used is in nano-units, the resolution of the usage counters; it is
// reported in micro-units like the limit.
func appendCostEntry(dst []budgetStatusEntry, s budgetSubject, window string, limit money.Micros, usedNanos int64, resetsAt time.Time) []budgetStatusEntry {
	if limit <= 0 {
		return dst
	}
	return append(dst, budgetStatusEntry{
		Scope:    s.scope,
		ScopeID:  s.id,
		Name:     s.name,
		Metric:   "cost",
		Window:   window,
		Limit:    limit.String(),
		Used:     money.NanosToMicros(usedNanos).String(),
		Percent:  budgetPercent(usedNanos, money.MicrosToNanos(limit)),
		ResetsAt: resetsAt.Format(time.RFC3339),
	})
}

// budgetNow returns the current time in UTC from the configured clock.
func (h *Handler) budgetNow() time.Time {
	if h.BudgetClock != nil {
		return h.BudgetClock().UTC()
	}
	return time.Now().UTC()
}

// sameUTCDay reports whether a and b fall on the same UTC calendar day.
func sameUTCDay(a, b time.Time) bool {
	ay, am, ad := a.UTC().Date()
	by, bm, bd := b.UTC().Date()
	return ay == by && am == bm && ad == bd
}

// budgetUsage reads the usage of the subjects from the budget counter. It
// returns an empty result when no counter is configured or there are no
// subjects; a snapshot failure is logged and returned.
func (h *Handler) budgetUsage(c fiber.Ctx, orgID string, subjects []budgetSubject) (map[string]ratelimit.WindowUsage, error) {
	if h.BudgetCounter == nil || len(subjects) == 0 {
		return map[string]ratelimit.WindowUsage{}, nil
	}
	scopeKeys := make([]string, len(subjects))
	for i, s := range subjects {
		scopeKeys[i] = s.counterKey
	}
	ctx := c.Context()
	usage, err := h.BudgetCounter.Snapshot(ctx, scopeKeys)
	if err != nil {
		h.Log.LogAttrs(ctx, slog.LevelError, "budget status: snapshot",
			slog.String("org_id", orgID),
			slog.String("error", err.Error()),
		)
		return nil, err
	}
	return usage, nil
}

// unpricedModels returns the sorted names of the registry models whose prices
// are all zero and that the caller may access, using the same access check as
// /me/available-models. The result is never nil.
func (h *Handler) unpricedModels(caller *auth.KeyInfo) []string {
	names := []string{}
	if h.Registry == nil {
		return names
	}
	for _, m := range h.Registry.AllModels() {
		p := m.Pricing
		if p.InputPer1M != 0 || p.OutputPer1M != 0 || p.CachedInputPer1M != 0 || p.CacheWritePer1M != 0 {
			continue
		}
		if h.AccessCache != nil && !h.AccessCache.Check(caller.OrgID, caller.TeamID, caller.ID, m.Name) {
			continue
		}
		names = append(names, m.Name)
	}
	sort.Strings(names)
	return names
}

// budgetSubjects loads the scopes with a non-zero limit that the caller may
// see, filtered in SQL and capped at maxBudgetSubjects. org_admin and above see
// the whole org, team_admin their team, its team keys and their own user and
// keys, members only their own user and keys. Team scope applies only when the
// caller's key carries a team; a caller without one gets no team scope.
func (h *Handler) budgetSubjects(c fiber.Ctx, caller *auth.KeyInfo) ([]budgetSubject, error) {
	ctx := c.Context()
	orgID := caller.OrgID
	isOrgAdmin := auth.HasRole(caller.Role, auth.RoleOrgAdmin)
	isTeamAdmin := auth.HasRole(caller.Role, auth.RoleTeamAdmin)

	teamID := ""
	if !isOrgAdmin && isTeamAdmin {
		teamID = caller.TeamID
	}

	var subjects []budgetSubject

	if isOrgAdmin {
		org, err := h.DB.GetOrg(ctx, orgID)
		if err != nil && !errors.Is(err, db.ErrNotFound) {
			return nil, err
		}
		if err == nil {
			subjects = append(subjects, budgetSubject{
				scope: "org", id: org.ID, name: org.Name, counterKey: ratelimit.OrgScope(org.ID),
				dailyTok: org.DailyTokenLimit, monthlyTok: org.MonthlyTokenLimit,
				dailyCost: org.DailyCostLimit, monthlyCost: org.MonthlyCostLimit,
			})
		}
	}

	if isOrgAdmin || teamID != "" {
		teams, err := h.DB.ListTeamsWithBudgets(ctx, orgID, teamID, maxBudgetSubjects)
		if err != nil {
			return nil, err
		}
		for _, t := range teams {
			subjects = append(subjects, budgetSubject{
				scope: "team", id: t.ID, name: t.Name, counterKey: ratelimit.TeamScope(t.ID),
				dailyTok: t.DailyTokenLimit, monthlyTok: t.MonthlyTokenLimit,
				dailyCost: t.DailyCostLimit, monthlyCost: t.MonthlyCostLimit,
			})
		}
	}

	// Below org_admin the caller is always scoped to their own user; a caller
	// without a user ID sees no user budget (an empty filter would mean all).
	userFilter := ""
	if !isOrgAdmin {
		userFilter = caller.UserID
	}
	if isOrgAdmin || userFilter != "" {
		users, err := h.DB.ListUserBudgets(ctx, orgID, userFilter, maxBudgetSubjects)
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			name := u.DisplayName
			if name == "" {
				name = u.Email
			}
			subjects = append(subjects, budgetSubject{
				scope: "user", id: u.UserID, name: name, counterKey: ratelimit.UserScope(orgID, u.UserID),
				dailyTok: u.DailyTokenLimit, monthlyTok: u.MonthlyTokenLimit,
				dailyCost: u.DailyCostLimit, monthlyCost: u.MonthlyCostLimit,
			})
		}
	}

	keys, err := h.DB.ListKeysWithBudgets(ctx, orgID, db.KeyBudgetFilter{
		All: isOrgAdmin, UserID: userFilter, TeamID: teamID, Limit: maxBudgetSubjects,
	})
	if err != nil {
		return nil, err
	}
	for i := range keys {
		k := &keys[i]
		subjects = append(subjects, budgetSubject{
			scope: "key", id: k.ID, name: k.Name, counterKey: ratelimit.KeyScope(budgetKeyID(k)),
			dailyTok: k.DailyTokenLimit, monthlyTok: k.MonthlyTokenLimit,
			dailyCost: k.DailyCostLimit, monthlyCost: k.MonthlyCostLimit,
		})
	}
	if len(subjects) > maxBudgetSubjects {
		subjects = subjects[:maxBudgetSubjects]
	}
	return subjects, nil
}

// budgetKeyID returns the ID the key's budget counters are keyed by: the root
// of its rotation lineage, or its own ID when it was never rotated from
// another key.
func budgetKeyID(k *db.APIKey) string {
	if k.BudgetKeyID != nil && *k.BudgetKeyID != "" {
		return *k.BudgetKeyID
	}
	return k.ID
}
