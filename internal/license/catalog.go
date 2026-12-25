// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import "slices"

// CatalogEntry is one product feature as shown to users.
type CatalogEntry struct {
	// ID identifies the feature and never changes. For a feature with a
	// license claim of its own it is that Feature constant.
	ID string
	// Name is the short English name.
	Name string
	// Plan is the lowest plan that includes the feature: PlanCommunity,
	// PlanPro or PlanEnterprise.
	Plan string
	// Gate is the Feature constant that decides whether a license grants the
	// feature. It is empty for features of every installation.
	Gate string
}

// Catalog IDs of the features that have no license claim of their own.
const (
	CatalogProxy         = "llm_proxy"
	CatalogLoadBalancing = "load_balancing"
	CatalogUsageTracking = "usage_tracking"
	CatalogUsageExport   = "usage_export"
	CatalogModelAccess   = "model_access"
	CatalogRBAC          = "rbac"
	CatalogRateLimits    = "rate_limits_budgets"
	CatalogPIIMasking    = "pii_masking"
	CatalogMCPGateway    = "mcp_gateway"
	CatalogCodeMode      = "code_mode"
	CatalogPlayground    = "playground"
	CatalogMetrics       = "prometheus_metrics"
	CatalogCostBudgets   = "cost_budgets"
	CatalogBudgetAlerts  = "budget_alerts"
	CatalogMCPUserOAuth  = "mcp_user_oauth"
	CatalogUsageAllOrgs  = "usage_all_orgs"
)

// Catalog returns every product feature, grouped by plan from community to
// enterprise. It is the single list of features shown to users.
func Catalog() []CatalogEntry {
	community := func(id, name string) CatalogEntry {
		return CatalogEntry{ID: id, Name: name, Plan: PlanCommunity}
	}
	pro := func(id, name, gate string) CatalogEntry {
		return CatalogEntry{ID: id, Name: name, Plan: PlanPro, Gate: gate}
	}
	enterprise := func(id, name string) CatalogEntry {
		return CatalogEntry{ID: id, Name: name, Plan: PlanEnterprise, Gate: id}
	}
	return []CatalogEntry{
		community(CatalogProxy, "LLM proxy for all providers"),
		community(CatalogLoadBalancing, "Load balancing and failover"),
		community(CatalogUsageTracking, "Usage tracking"),
		community(CatalogUsageExport, "Usage export (CSV and JSON)"),
		community(CatalogModelAccess, "Model access control"),
		community(CatalogRBAC, "Role-based access control with four built-in roles"),
		community(CatalogRateLimits, "Rate limits and token budgets"),
		community(CatalogPIIMasking, "PII masking"),
		community(CatalogMCPGateway, "MCP gateway"),
		community(CatalogCodeMode, "Code Mode"),
		community(CatalogPlayground, "Playground"),
		community(CatalogMetrics, "Prometheus metrics"),

		pro(FeatureMultiOrg, "Additional organizations and teams", FeatureMultiOrg),
		// Usage across organizations has no license check of its own. It
		// is listed under Pro because without Pro there is one
		// organization, so it has no use.
		pro(CatalogUsageAllOrgs, "Usage across all organizations", FeatureMultiOrg),
		pro(FeatureCostReports, "Cost reports", FeatureCostReports),
		pro(CatalogCostBudgets, "Cost budgets", FeatureCostReports),
		pro(CatalogBudgetAlerts, "Budget alerts", FeatureCostReports),
		pro(CatalogMCPUserOAuth, "Per-user sign-in on shared MCP servers", FeatureCostReports),
		pro(FeaturePIIGovernance, "PII rules per organization and team", FeaturePIIGovernance),

		enterprise(FeatureSSOOIDC, "SSO / OIDC"),
		enterprise(FeatureAuditLogs, "Audit logs"),
		enterprise(FeatureOTelTracing, "OpenTelemetry tracing"),
		enterprise(FeatureFallbackChains, "Model fallback chains"),
		enterprise(FeatureMultiInstance, "Multiple instances with Redis"),
		enterprise(FeaturePIINERService, "PII detection as its own service"),
	}
}

// IncludedIn reports whether lic grants the feature. entitled is the result of
// EntitledFeatures for lic. FeatureMultiOrg is decided by the organization
// limit of lic, which is what creating an organization enforces. lic must not
// be nil.
func (e CatalogEntry) IncludedIn(lic License, entitled []string) bool {
	switch e.Gate {
	case "":
		return true
	case FeatureMultiOrg:
		limit := lic.MaxOrgs()
		return limit < 0 || limit > CommunityMaxOrgs
	default:
		return slices.Contains(entitled, e.Gate)
	}
}
