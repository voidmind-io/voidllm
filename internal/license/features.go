// Package license provides enterprise license verification for VoidLLM.
// The community edition always starts regardless of license state — a
// missing or invalid license downgrades to community silently.
package license

// Feature name constants used throughout VoidLLM to gate enterprise
// functionality. Each constant matches the claim stored in the JWT.
const (
	// FeatureAuditLogs enables the async audit-log subsystem and the
	// GET /api/v1/audit-logs endpoint.
	FeatureAuditLogs = "audit_logs"

	// FeatureOTelTracing enables OpenTelemetry trace export.
	FeatureOTelTracing = "otel_tracing"

	// FeatureSSOOIDC enables OIDC/SSO login flows.
	FeatureSSOOIDC = "sso_oidc"

	// FeatureCustomRoles enables custom RBAC role definitions beyond the
	// built-in system_admin / org_admin / team_admin / member set.
	FeatureCustomRoles = "custom_roles"

	// FeatureMultiOrg enables more than CommunityMaxOrgs organizations to
	// be created within a single VoidLLM instance.
	FeatureMultiOrg = "multi_org"

	// FeatureCostReports enables cost analysis, budget alerts, and usage export.
	FeatureCostReports = "cost_reports"

	// FeatureFallbackChains enables cross-model fallback. When the primary
	// model is unavailable, the proxy automatically retries on the configured
	// fallback model.
	FeatureFallbackChains = "fallback_chains"

	// FeatureMultiInstance enables running several instances against shared
	// Redis state (distributed rate limits, shared budgets, cache
	// invalidation).
	FeatureMultiInstance = "multi_instance"
)

// CommunityMaxOrgs is the maximum number of organizations permitted on the
// community (unlicensed) edition.
const CommunityMaxOrgs = 1

// CommunityMaxTeams is the maximum number of teams permitted on the community
// (unlicensed) edition.
const CommunityMaxTeams = 3

// CostBudgetsEnabled reports whether lic allows setting non-zero cost limits
// (daily and monthly cost budgets). It reuses FeatureCostReports, which every
// Pro license carries. A nil license reports false.
func CostBudgetsEnabled(lic License) bool {
	return lic != nil && lic.HasFeature(FeatureCostReports)
}

// MCPUserOAuthEnabled reports whether lic allows per-user OAuth sign-in on
// shared MCP servers (global, organization and team scope). Personal servers
// need no license. It reuses FeatureCostReports, which every Pro license
// carries, in the same way CostBudgetsEnabled does. A nil license reports
// false.
func MCPUserOAuthEnabled(lic License) bool {
	return lic != nil && lic.HasFeature(FeatureCostReports)
}

// MultiInstanceEnabled reports whether lic allows connecting to Redis for
// multi-instance operation. It is true when the license carries
// FeatureMultiInstance. Licenses issued before that feature existed do not
// carry it, so a license with FeatureSSOOIDC or FeatureAuditLogs also
// qualifies: both are Enterprise-only (Pro has neither), so existing
// Enterprise and trial licenses keep Redis without being reissued. The
// edition is not used because Pro shares EditionEnterprise. A nil license
// reports false.
func MultiInstanceEnabled(lic License) bool {
	if lic == nil {
		return false
	}
	return lic.HasFeature(FeatureMultiInstance) ||
		lic.HasFeature(FeatureSSOOIDC) ||
		lic.HasFeature(FeatureAuditLogs)
}

// AllFeatures returns every feature name defined in this package.
func AllFeatures() []string {
	return []string{
		FeatureAuditLogs,
		FeatureOTelTracing,
		FeatureSSOOIDC,
		FeatureCustomRoles,
		FeatureMultiOrg,
		FeatureCostReports,
		FeatureFallbackChains,
		FeatureMultiInstance,
	}
}
