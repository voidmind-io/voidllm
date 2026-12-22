package admin

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/budgetstatus"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/pricing"
	"github.com/voidmind-io/voidllm/internal/proxy"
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
type budgetStatusEntry = budgetstatus.Entry

// budgetStatusResponse is the JSON envelope returned by BudgetStatus.
type budgetStatusResponse struct {
	// Currency is the ISO 4217 code that cost values are denominated in.
	Currency string `json:"currency"`
	// CostEnforced reports whether the license enforces cost budgets.
	CostEnforced bool `json:"cost_enforced"`
	// UnpricedModels lists the models without any configured price; their
	// requests count as zero cost. A pattern entry (name ending with "*")
	// without a price is listed too when the instance currency is not USD or
	// the entry's provider has no list prices (self-hosted providers).
	UnpricedModels []string `json:"unpriced_models"`
	// CatalogPricedModels lists the pattern entries without a price of their
	// own that are priced per request from the official list price catalog by
	// the concrete model id. It is always present and only filled when the
	// instance currency is USD (or unset), because list prices are USD. A
	// request for a model the catalog does not list is rejected while a cost
	// limit applies.
	CatalogPricedModels []string `json:"catalog_priced_models"`
	// Budgets lists the visible budgets, highest percent first.
	Budgets []budgetStatusEntry `json:"budgets"`
	// Warnings lists the budgets at or above 80 percent.
	Warnings []budgetStatusEntry `json:"warnings"`
}

// BudgetStatus handles GET /api/v1/budgets/status.
// It reports the usage of every token and cost budget visible to the caller,
// read from the same counters that enforce the budgets.
//
// @Summary      Get budget status
// @Description  Returns the current daily and monthly usage of the token and cost budgets visible to the caller. org_admin and above see the org, its teams, users and keys with limits; team admins see the teams they administer, their keys and their own user and keys; members see only their own. Usage windows are UTC days and months.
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

	visibility, err := h.budgetVisibility(ctx, keyInfo)
	if err != nil {
		h.Log.LogAttrs(ctx, slog.LevelError, "budget status: resolve visibility",
			slog.String("org_id", keyInfo.OrgID),
			slog.String("error", err.Error()),
		)
		return apierror.InternalError(c, "failed to load budget status")
	}
	subjects, err := budgetstatus.LoadSubjects(ctx, h.DB, keyInfo.OrgID, visibility)
	if err != nil {
		h.Log.LogAttrs(ctx, slog.LevelError, "budget status: load limits",
			slog.String("org_id", keyInfo.OrgID),
			slog.String("error", err.Error()),
		)
		return apierror.InternalError(c, "failed to load budget status")
	}

	entries, err := budgetstatus.Compute(ctx, h.BudgetCounter, subjects, h.budgetNow)
	if err != nil {
		h.Log.LogAttrs(ctx, slog.LevelError, "budget status: snapshot",
			slog.String("org_id", keyInfo.OrgID),
			slog.String("error", err.Error()),
		)
		return apierror.Send(c, fiber.StatusServiceUnavailable, "unavailable", "budget usage is temporarily unavailable")
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Percent > entries[j].Percent })
	if len(entries) > maxBudgetStatusEntries {
		entries = entries[:maxBudgetStatusEntries]
	}

	unpriced, catalogPriced := h.unpricedModels(keyInfo)
	resp := budgetStatusResponse{
		Currency:            h.Currency,
		CostEnforced:        h.License != nil && license.CostBudgetsEnabled(h.License.Load()),
		UnpricedModels:      unpriced,
		CatalogPricedModels: catalogPriced,
		Budgets:             entries,
		Warnings:            []budgetStatusEntry{},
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

// budgetVisibility maps the caller to the scopes they may see: org_admin and
// above see the whole org; a person sees the teams they administer by their
// team_memberships role, the team keys of those teams and their own user and
// keys; a team-scoped machine key sees its own team and its team keys; members
// see only their own user and keys. A storage failure is returned as an error.
func (h *Handler) budgetVisibility(ctx context.Context, caller *auth.KeyInfo) (budgetstatus.Visibility, error) {
	v := budgetstatus.Visibility{Limit: maxBudgetSubjects}
	if auth.HasRole(caller.Role, auth.RoleOrgAdmin) {
		v.All = true
		return v, nil
	}
	v.UserID = caller.UserID
	switch {
	case caller.UserID != "":
		teamIDs, err := h.DB.ListAdminTeamIDs(ctx, caller.UserID, caller.OrgID)
		if err != nil {
			return budgetstatus.Visibility{}, fmt.Errorf("list admin teams: %w", err)
		}
		v.TeamIDs = teamIDs
	case auth.HasRole(caller.Role, auth.RoleTeamAdmin) && caller.TeamID != "":
		v.TeamIDs = []string{caller.TeamID}
	}
	return v, nil
}

// budgetNow returns the current time in UTC from the configured clock.
func (h *Handler) budgetNow() time.Time {
	if h.BudgetClock != nil {
		return h.BudgetClock().UTC()
	}
	return time.Now().UTC()
}

// unpricedModels returns the sorted names of the registry models whose prices
// are all zero and that the caller may access, using the same access check as
// /me/available-models, split in two lists. The first holds the models that
// really have no price. The second holds the pattern entries that have none of
// their own but are priced per request from the list price catalog: only when
// the instance currency is USD (the currency of the catalog) and the entry's
// provider has catalog prices. Neither result is nil.
func (h *Handler) unpricedModels(caller *auth.KeyInfo) (unpriced, catalogPriced []string) {
	unpriced = []string{}
	catalogPriced = []string{}
	if h.Registry == nil {
		return unpriced, catalogPriced
	}
	listPrices := h.instanceCurrency() == currencyUSD
	for _, m := range h.Registry.AllModels() {
		if hasExplicitModelPrice(m.Pricing) {
			continue
		}
		if h.AccessCache != nil && !h.AccessCache.Check(caller.OrgID, caller.TeamID, caller.ID, m.Name, m.Name) {
			continue
		}
		if m.IsPattern() && listPrices && catalogServes(m) {
			catalogPriced = append(catalogPriced, m.Name)
			continue
		}
		unpriced = append(unpriced, m.Name)
	}
	// Concrete ids granted one by one that a pattern entry serves, and that
	// neither the entry nor the list price catalog prices.
	cat := h.catalog()
	for _, g := range proxy.ConcreteGrants(h.Registry, h.AccessCache, h.AliasCache, caller.OrgID, caller.TeamID, caller.ID) {
		if hasExplicitModelPrice(g.Pricing) {
			continue
		}
		if listPrices && cat != nil && catalogPricesAll(cat, g) {
			continue
		}
		unpriced = append(unpriced, g.ConcreteID())
	}
	sort.Strings(unpriced)
	sort.Strings(catalogPriced)
	return unpriced, catalogPriced
}

// catalogServes reports whether the list price catalog has prices for every
// provider that serves the model.
func catalogServes(m proxy.Model) bool {
	for _, provider := range proxy.ServingProviders(m) {
		if !pricing.ValidProvider(provider) {
			return false
		}
	}
	return true
}

// catalogPricesAll reports whether the catalog lists the concrete id of m for
// every provider that serves it, as the proxy requires before it prices a
// request from the catalog.
func catalogPricesAll(cat *pricing.Catalog, m proxy.Model) bool {
	for _, provider := range proxy.ServingProviders(m) {
		if _, ok := cat.Lookup(provider, m.ConcreteID(), ""); !ok {
			return false
		}
	}
	return true
}

// hasExplicitModelPrice reports whether any of the four prices is set.
func hasExplicitModelPrice(p config.PricingConfig) bool {
	return p.InputPer1M != 0 || p.OutputPer1M != 0 || p.CachedInputPer1M != 0 || p.CacheWritePer1M != 0
}
