// Package license provides enterprise license verification for VoidLLM.
// The community edition always starts regardless of license state — a
// missing or invalid license downgrades to community silently.
package license

// Feature name constants used throughout VoidLLM to gate enterprise
// functionality. Each constant matches the claim stored in the JWT.
const (
	// FeatureAuditLogs enables recording audit events. It does not gate
	// GET /api/v1/audit-logs: records written under a license stay readable
	// after it ends, so a customer keeps access to their own history.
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

	// FeaturePIIGovernance enables per-organization and per-team PII
	// policies that change at runtime. Pro and Enterprise licenses carry it.
	FeaturePIIGovernance = "pii_governance"

	// FeaturePIINERService enables running name detection as its own service,
	// as a sidecar or on another host. Enterprise licenses carry it.
	FeaturePIINERService = "pii_ner_service"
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

// MultiInstanceEnabled reports whether lic is entitled to multi-instance
// operation with Redis. Multi-instance is part of the Enterprise plan. A
// license is entitled when it carries FeatureMultiInstance or is an Enterprise
// key (see isEnterpriseKey), which includes keys issued before
// FeatureMultiInstance was added. A nil license reports false.
func MultiInstanceEnabled(lic License) bool {
	return lic != nil && (lic.HasFeature(FeatureMultiInstance) || isEnterpriseKey(lic))
}

// NERServiceEnabled reports whether lic is entitled to run name detection as
// its own service. It is part of the Enterprise plan. A license is entitled
// when it carries FeaturePIINERService or is an Enterprise key (see
// isEnterpriseKey), which includes keys issued before FeaturePIINERService was
// added. A nil license reports false.
func NERServiceEnabled(lic License) bool {
	return lic != nil && (lic.HasFeature(FeaturePIINERService) || isEnterpriseKey(lic))
}

// isEnterpriseKey reports whether lic carries FeatureSSOOIDC or
// FeatureAuditLogs. Those two exist only in Enterprise (Pro has neither), so a
// key that has either is an Enterprise key. The edition cannot be used because
// Pro shares EditionEnterprise. lic must not be nil.
func isEnterpriseKey(lic License) bool {
	return lic.HasFeature(FeatureSSOOIDC) || lic.HasFeature(FeatureAuditLogs)
}

// EntitledFeatures returns the feature names lic grants: the features in the
// license plus FeatureMultiInstance and FeaturePIINERService when
// MultiInstanceEnabled and NERServiceEnabled report true. A nil license grants
// none.
func EntitledFeatures(lic License) []string {
	if lic == nil {
		return []string{}
	}
	out := lic.Features()
	out = out[:len(out):len(out)]
	if MultiInstanceEnabled(lic) && !lic.HasFeature(FeatureMultiInstance) {
		out = append(out, FeatureMultiInstance)
	}
	if NERServiceEnabled(lic) && !lic.HasFeature(FeaturePIINERService) {
		out = append(out, FeaturePIINERService)
	}
	return out
}

// StartupConfig says which features that are only wired at startup the
// configuration asks for. Redis is not part of it: whether it was skipped for
// lack of a license is known from the connection status.
type StartupConfig struct {
	// Audit reports whether audit logging is configured.
	Audit bool
	// OTel reports whether OpenTelemetry tracing is configured.
	OTel bool
	// SSO reports whether SSO/OIDC is configured.
	SSO bool
}

// SkippedAtStartup returns the features of cfg that startup left unwired
// because lic did not include them.
func SkippedAtStartup(cfg StartupConfig, lic License) []string {
	var out []string
	for _, f := range []struct {
		configured bool
		feature    string
	}{
		{cfg.Audit, FeatureAuditLogs},
		{cfg.OTel, FeatureOTelTracing},
		{cfg.SSO, FeatureSSOOIDC},
	} {
		if f.configured && !lic.HasFeature(f.feature) {
			out = append(out, f.feature)
		}
	}
	return out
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
		FeaturePIIGovernance,
		FeaturePIINERService,
	}
}
