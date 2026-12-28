// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin

import (
	"bytes"
	"cmp"
	"encoding/csv"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	apihealth "github.com/voidmind-io/voidllm/internal/api/health"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

const (
	// piiReportMaxItems bounds every list of the report.
	piiReportMaxItems = 500
	// piiReportCSVMaxRows is the largest CSV export. A larger one is refused
	// rather than cut, so a saved file is always complete for its period.
	piiReportCSVMaxRows = 100_000
)

// piiReportMaxList returns the bound of every list of the report.
func (h *Handler) piiReportMaxList() int {
	return cmp.Or(h.piiReportItemCap, piiReportMaxItems)
}

// piiReportMaxRows returns the largest CSV export.
func (h *Handler) piiReportMaxRows() int {
	return cmp.Or(h.piiReportRowCap, piiReportCSVMaxRows)
}

// piiReportNow returns the time a report is made at.
func (h *Handler) piiReportNow() time.Time {
	if h.piiReportClock != nil {
		return h.piiReportClock()
	}
	return time.Now()
}

// Sources of an effective policy value in the report.
const (
	piiSetByGlobal = "global"
	piiSetByOrg    = "org"
)

// Sources of the name recognition model.
const (
	// PIINameModelCatalog is a model of the built-in catalog.
	PIINameModelCatalog = "catalog"
	// PIINameModelCustom is a model the operator provides.
	PIINameModelCustom = "custom"
)

// PIIReportSource reports what the proxy enforces and which targets of each
// model anonymize requests. It is implemented by *proxy.ProxyHandler.
type PIIReportSource interface {
	PIIEnforcement(orgID string) (proxy.PIIEnforcement, bool)
	PIIModelCoverage(orgID string) []proxy.PIIModelCoverage
}

// Where name recognition runs.
const (
	// PIINameRunsProcessGroup is a helper that VoidLLM starts itself.
	PIINameRunsProcessGroup = "process_group"
	// PIINameRunsService is a helper that runs as its own service.
	PIINameRunsService = "own_service"
)

// PIINameModel identifies the configured name recognition model. It never
// holds a path or a host name.
type PIINameModel struct {
	// Source is PIINameModelCatalog or PIINameModelCustom.
	Source string
	// ID is the catalog id, empty for a custom model.
	ID string
	// Digest is the pinned manifest digest of a catalog model.
	Digest string
	// RunsAs is PIINameRunsProcessGroup or PIINameRunsService.
	RunsAs string
}

// Values of the detectors the report names outside the rule families.
const (
	piiDetectorEmail       = "email"
	piiDetectorPhone       = "phone"
	piiDetectorIBANFormat  = "iban_de_compact"
	piiDetectorCardDigits  = "card_digit_run"
	piiDetectorTaxIDDigits = "tax_id_digit_run"
	piiFamilyChecksums     = "checksums"
	piiFamilyGermanIDs     = "german_ids"
)

// piiReportResponse is the body of the data protection report. It holds
// settings, coverage and counts, never terms, values or addresses.
type piiReportResponse struct {
	Org         piiReportOrg    `json:"org"`
	Period      piiReportPeriod `json:"period"`
	GeneratedAt string          `json:"generated_at"`
	Version     string          `json:"version"`
	// StoredPoliciesMatch is false when the stored policies differ from those
	// this instance enforces, which the report describes, or when one of them
	// cannot be read.
	StoredPoliciesMatch bool                     `json:"stored_policies_match"`
	Policy              piiReportPolicy          `json:"policy"`
	Detectors           piiReportDetectors       `json:"detectors"`
	Limits              piiReportLimits          `json:"limits"`
	Teams               piiReportTeams           `json:"teams"`
	Models              piiReportModels          `json:"models"`
	Detections          piiReportDetections      `json:"detections"`
	NameRecognition     piiReportNameRecognition `json:"name_recognition"`
	Counting            piiReportCounting        `json:"counting"`
}

type piiReportOrg struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type piiReportPeriod struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// piiReportSwitch is one effective on/off setting of the organization.
type piiReportSwitch struct {
	Value bool `json:"value"`
	// SetBy is the level the value comes from: global or org.
	SetBy string `json:"set_by"`
	// LockedBy is "global" when the organization cannot lower the value.
	LockedBy string `json:"locked_by,omitempty"`
}

// piiReportScore is one effective threshold of the organization. Thresholds
// are never locked: the global floor does not cover them.
type piiReportScore struct {
	Value float64 `json:"value"`
	SetBy string  `json:"set_by"`
}

type piiReportRules struct {
	Checksums   piiReportSwitch `json:"checksums"`
	GermanIDs   piiReportSwitch `json:"german_ids"`
	Names       piiReportSwitch `json:"names"`
	IPAddresses piiReportSwitch `json:"ip_addresses"`
}

type piiReportNER struct {
	MinScore           piiReportScore  `json:"min_score"`
	CommonWordMinScore piiReportScore  `json:"common_word_min_score"`
	ContextRule        piiReportSwitch `json:"context_rule"`
}

// piiReportPolicy is the effective organization policy.
type piiReportPolicy struct {
	Enabled         piiReportSwitch `json:"enabled"`
	Rules           piiReportRules  `json:"rules"`
	NER             piiReportNER    `json:"ner"`
	AlwaysMaskCount int             `json:"always_mask_count"`
	NeverMaskCount  int             `json:"never_mask_count"`
	// NeverMaskActive reports whether the never_mask list currently changes
	// anything: it only applies to model hits.
	NeverMaskActive bool `json:"never_mask_active"`
	// Configured reports whether an organization policy is in force.
	Configured bool   `json:"configured"`
	Version    int    `json:"version"`
	UpdatedAt  string `json:"updated_at,omitempty"`
	// Unreadable is set when this instance has loaded an organization policy
	// that cannot be read: it refuses the requests of the organization that
	// need the filter, and the other fields describe the global configuration.
	Unreadable bool `json:"unreadable,omitempty"`
}

// piiReportFormatOnly is a detector that matches a format without any check.
// It runs while the named rule families are off, and keeps running at a level
// that turns them on below a level where they are off.
type piiReportFormatOnly struct {
	ID            string   `json:"id"`
	ActiveWhenOff []string `json:"active_when_off"`
}

// piiReportDetectors are the detectors outside the four rule families.
type piiReportDetectors struct {
	// AlwaysOn run whatever the rule families are.
	AlwaysOn []string `json:"always_on"`
	// FormatOnly lists what comes on when families are off, and
	// ActiveFormatOnly the ones active under the organization policy.
	FormatOnly       []piiReportFormatOnly `json:"format_only"`
	ActiveFormatOnly []string              `json:"active_format_only"`
	CustomPatterns   int                   `json:"custom_patterns_count"`
	WordListPacks    []string              `json:"word_list_packs"`
	CustomWordLists  int                   `json:"custom_word_lists_count"`
}

// piiReportLimits states in stable values what the report does not cover.
type piiReportLimits struct {
	Counts                  string   `json:"counts"`
	TargetsBasis            string   `json:"targets_basis"`
	PrivateTargetBasis      string   `json:"private_target_basis"`
	CoverageEndpoints       []string `json:"coverage_endpoints"`
	WildcardNamesReroutable bool     `json:"wildcard_names_reroutable"`
	FileUploadsCovered      bool     `json:"file_uploads_covered"`
	MCPCovered              bool     `json:"mcp_covered"`
}

// piiReportTeam is what one team policy adds to the organization policy.
type piiReportTeam struct {
	TeamID string `json:"team_id"`
	Name   string `json:"name"`
	// Enabled reports whether the PII filter applies to the team.
	Enabled bool `json:"enabled"`
	// EnablesPII is true when only the team policy turns the PII filter on.
	EnablesPII bool `json:"enables_pii"`
	// EnablesRules are the rule families only the team turns on.
	EnablesRules []string `json:"enables_rules"`
	// MinScore and CommonWordMinScore are set when the team lowers them.
	MinScore           *float64 `json:"min_score,omitempty"`
	CommonWordMinScore *float64 `json:"common_word_min_score,omitempty"`
	// AlwaysMaskAdded is the number of terms the team adds.
	AlwaysMaskAdded int `json:"always_mask_added"`
}

type piiReportTeams struct {
	// Total counts the team policies this instance has loaded, also those cut
	// from Items and those that cannot be read. While the organization policy
	// cannot be read, no team is listed and Total counts the stored team
	// policies. EnablingPII counts the listed ones that switch PII on, also
	// those cut from Items.
	Total       int             `json:"total"`
	EnablingPII int             `json:"enabling_pii"`
	Truncated   bool            `json:"truncated"`
	Items       []piiReportTeam `json:"items"`
	// Unreadable lists the teams whose policy this instance has loaded and
	// cannot read, so that it refuses their requests that need the filter.
	Unreadable []string `json:"unreadable_team_ids,omitempty"`
}

// piiReportModel is the protection of requests to one model.
type piiReportModel struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Pattern bool   `json:"pattern"`
	// Coverage and Reason apply to requests under the organization policy.
	Coverage string `json:"coverage"`
	Reason   string `json:"reason"`
	// Unprotected is true when at least one possible target receives the text
	// unchanged.
	Unprotected        bool `json:"unprotected"`
	Targets            int  `json:"targets"`
	UnprotectedTargets int  `json:"unprotected_targets"`
	// The unprotected targets split by whether the destination is private.
	UnprotectedPrivate  int      `json:"unprotected_private_targets"`
	UnprotectedExternal int      `json:"unprotected_external_targets"`
	UnprotectedReasons  []string `json:"unprotected_reasons"`
	FallbackModels      []string `json:"fallback_models"`
	// CoverageIfEnabled and ReasonIfEnabled apply where the PII filter is on,
	// for example to a team that turns it on itself.
	CoverageIfEnabled string `json:"coverage_if_enabled"`
	ReasonIfEnabled   string `json:"reason_if_enabled"`
}

type piiReportModels struct {
	// The counts cover every model, also those cut from Items. Unprotected is
	// the sum of UnprotectedExternal and UnprotectedPrivateOnly.
	Total                  int              `json:"total"`
	Unprotected            int              `json:"unprotected"`
	UnprotectedExternal    int              `json:"unprotected_external"`
	UnprotectedPrivateOnly int              `json:"unprotected_private_only"`
	NotReachable           int              `json:"not_reachable"`
	Truncated              bool             `json:"truncated"`
	Items                  []piiReportModel `json:"items"`
}

type piiReportTypeCount struct {
	Type  string `json:"type"`
	Count int64  `json:"count"`
}

type piiReportTeamCount struct {
	TeamID  string `json:"team_id"`
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
	Count   int64  `json:"count"`
}

type piiReportModelCount struct {
	Model string `json:"model"`
	Count int64  `json:"count"`
}

type piiReportDetections struct {
	Total           int64                 `json:"total"`
	ByType          []piiReportTypeCount  `json:"by_type"`
	ByTeam          []piiReportTeamCount  `json:"by_team"`
	ByModel         []piiReportModelCount `json:"by_model"`
	TeamsTruncated  bool                  `json:"teams_truncated"`
	ModelsTruncated bool                  `json:"models_truncated"`
}

type piiReportNameRecognition struct {
	Configured bool   `json:"configured"`
	Source     string `json:"source,omitempty"`
	ModelID    string `json:"model_id,omitempty"`
	Digest     string `json:"digest,omitempty"`
	// RunsAs is process_group when VoidLLM starts the helper and own_service
	// when it runs on its own.
	RunsAs string `json:"runs_as,omitempty"`
}

// piiReportCounting states what the counts mean in stable values a client can
// explain.
type piiReportCounting struct {
	Unit            string   `json:"unit"`
	RepeatsCounted  bool     `json:"repeats_counted"`
	Requests        string   `json:"requests"`
	TimeBucket      string   `json:"time_bucket"`
	ModelBasis      string   `json:"model_basis"`
	StoredFields    []string `json:"stored_fields"`
	NeverStored     []string `json:"never_stored"`
	RetentionDays   int      `json:"retention_days"`
	BeyondRetention bool     `json:"period_exceeds_retention"`
}

// piiReportRange turns a requested range into the period a report covers:
// whole UTC hours, ending at the latest with the start of the current hour, so
// the counts of a period no longer grow. A range that lies in the current hour
// is empty.
func piiReportRange(from, to, now time.Time) (time.Time, time.Time) {
	end := to.UTC().Truncate(time.Hour)
	if end.Before(to) {
		end = end.Add(time.Hour)
	}
	if current := now.UTC().Truncate(time.Hour); end.After(current) {
		end = current
	}
	start := from.UTC().Truncate(time.Hour)
	if start.After(end) {
		start = end
	}
	return start, end
}

// piiReportRequest runs the checks both report endpoints share: organization
// admin, license, existing organization and a valid range. On failure the
// response has been written and ok is false.
func (h *Handler) piiReportRequest(c fiber.Ctx) (org *db.Org, f db.PIIUsageFilter, ok bool) {
	c.Set(fiber.HeaderCacheControl, "no-store")
	orgID := c.Params("org_id")
	if _, ok := requireOrgAdmin(c, orgID); !ok {
		return nil, f, false
	}
	if !h.requirePIIGovernance(c) {
		return nil, f, false
	}
	org, err := h.DB.GetOrg(c.Context(), orgID)
	if errors.Is(err, db.ErrNotFound) {
		_ = apierror.NotFound(c, "organization not found")
		return nil, f, false
	}
	if err != nil {
		h.Log.ErrorContext(c.Context(), "pii report: get org", slog.String("org_id", orgID), slog.String("error", err.Error()))
		_ = apierror.InternalError(c, "failed to load organization")
		return nil, f, false
	}
	from, to, ok := readPIIRange(c)
	if !ok {
		return nil, f, false
	}
	// The length is checked on the normalized period, so the bounds a report
	// returns are always accepted again.
	from, to = piiReportRange(from, to, h.piiReportNow())
	if !checkPIIRangeLength(c, from, to) {
		return nil, f, false
	}
	return org, db.PIIUsageFilter{OrgID: orgID, From: from, To: to}, true
}

// GetOrgPIIReport handles GET /api/v1/orgs/:org_id/pii/report.
//
// @Summary      Get the data protection report
// @Description  Returns the PII policy this instance enforces for the organization, what team policies add, which targets of each model the PII filter applies to (fallbacks included), the detection counts of the period and the configured name recognition model. It describes what the instance has loaded: teams.total counts the team policies it holds, or the stored ones while the organization policy cannot be read. stored_policies_match is false when that differs from what is stored or a policy cannot be read. It holds no terms, values or addresses. The range follows the statistics endpoints. Requires the pii_governance license feature.
// @Tags         pii
// @Produce      json
// @Param        org_id  path      string  true   "Organization ID"
// @Param        from    query     string  false  "Start of the range (RFC3339), default 30 days before to, floored to the hour"
// @Param        to      query     string  false  "Exclusive end of the range (RFC3339), default now. Rounded up to the hour and never later than the start of the current UTC hour"
// @Success      200     {object}  piiReportResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/pii/report [get]
func (h *Handler) GetOrgPIIReport(c fiber.Ctx) error {
	org, f, ok := h.piiReportRequest(c)
	if !ok {
		return nil
	}
	if h.PIIReportSource == nil {
		h.Log.ErrorContext(c.Context(), "pii report: no source", slog.String("org_id", org.ID))
		return apierror.InternalError(c, "failed to build PII report")
	}
	enforced, ok := h.PIIReportSource.PIIEnforcement(org.ID)
	if !ok {
		h.Log.ErrorContext(c.Context(), "pii report: proxy has no pii engine", slog.String("org_id", org.ID))
		return apierror.InternalError(c, "failed to build PII report")
	}
	// An unreadable stored copy does not hide what is enforced: the report
	// then says that the stored policies differ.
	stored, err := h.DB.ListOrgPIIPolicies(c.Context(), h.EncryptionKey, org.ID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "pii report: policies", slog.String("org_id", org.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	labels, err := h.DB.TeamLabels(c.Context(), org.ID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "pii report: teams", slog.String("org_id", org.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load teams")
	}
	counts, err := h.DB.PIIUsageReport(c.Context(), f, h.piiReportMaxList())
	if err != nil {
		h.Log.ErrorContext(c.Context(), "pii report: counts", slog.String("org_id", org.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII statistics")
	}

	g := enforced.Global
	orgEff := enforced.OrgEffective
	teams := piiReportTeamsOf(enforced, labels, h.piiReportMaxList())
	// An unreadable organization policy leaves no team policy in force; the
	// stored ones still count.
	if enforced.OrgUnreadable {
		teams.Total = len(stored.Teams)
	}
	now := h.piiReportNow().UTC()
	policy := piiReportPolicyOf(g, orgEff, enforced.Org)
	if stored.Org != nil && enforced.Org != nil && stored.Org.Version == enforced.Org.Version {
		policy.UpdatedAt = stored.Org.UpdatedAt
	}
	policy.Unreadable = enforced.OrgUnreadable
	policy.NeverMaskActive = g.ModelDetection && policy.NeverMaskCount > 0 && (orgEff.Enabled || teams.EnablingPII > 0)
	return c.JSON(piiReportResponse{
		Org:                 piiReportOrg{ID: org.ID, Name: org.Name},
		Period:              piiReportPeriod{From: f.From.Format(time.RFC3339), To: f.To.Format(time.RFC3339)},
		GeneratedAt:         now.Format(time.RFC3339),
		Version:             apihealth.Version,
		StoredPoliciesMatch: !hasUnreadablePIIPolicy(stored) && piiPoliciesMatch(enforced, stored),
		Policy:              policy,
		Detectors:           piiReportDetectorsOf(orgEff, enforced.Detectors),
		Limits:              piiReportLimitsValue(),
		Teams:               teams,
		Models:              piiReportModelsOf(h.PIIReportSource.PIIModelCoverage(org.ID), orgEff.Enabled, h.piiReportMaxList()),
		Detections:          piiReportDetectionsOf(counts),
		NameRecognition:     h.piiReportNameRecognition(g),
		Counting:            h.piiReportCounting(f.From, now),
	})
}

// hasUnreadablePIIPolicy reports whether a stored policy could not be read, so
// that it cannot be compared with what is enforced.
func hasUnreadablePIIPolicy(stored db.OrgPIIPolicies) bool {
	if stored.Org != nil && stored.Org.Unreadable {
		return true
	}
	for _, p := range stored.Teams {
		if p.Unreadable {
			return true
		}
	}
	return false
}

// piiPoliciesMatch reports whether the stored policies are the ones in force.
func piiPoliciesMatch(enforced proxy.PIIEnforcement, stored db.OrgPIIPolicies) bool {
	teams := make(map[string]piipolicy.Layer, len(stored.Teams))
	for teamID, p := range stored.Teams {
		if layer := layerOf(p); layer != nil {
			teams[teamID] = *layer
		}
	}
	return enforced.Matches(layerOf(stored.Org), teams)
}

// piiReportDetectorsOf describes the detectors outside the rule families. It
// follows the rules detector: a German IBAN without spaces is always reported,
// the digit runs of card and tax numbers only as piipolicy.View says. Nothing
// is active while anonymization is off.
func piiReportDetectorsOf(orgEff piipolicy.View, inv pii.Inventory) piiReportDetectors {
	out := piiReportDetectors{
		AlwaysOn: []string{piiDetectorEmail, piiDetectorPhone, piiDetectorIBANFormat},
		FormatOnly: []piiReportFormatOnly{
			{ID: piiDetectorCardDigits, ActiveWhenOff: []string{piiFamilyChecksums}},
			{ID: piiDetectorTaxIDDigits, ActiveWhenOff: []string{piiFamilyGermanIDs}},
		},
		ActiveFormatOnly: []string{},
		CustomPatterns:   inv.CustomPatterns,
		WordListPacks:    append([]string{}, inv.WordListPacks...),
		CustomWordLists:  inv.CustomWordLists,
	}
	if orgEff.Enabled && orgEff.CardDigitRuns {
		out.ActiveFormatOnly = append(out.ActiveFormatOnly, piiDetectorCardDigits)
	}
	if orgEff.Enabled && orgEff.TaxIDDigitRuns {
		out.ActiveFormatOnly = append(out.ActiveFormatOnly, piiDetectorTaxIDDigits)
	}
	return out
}

// piiReportLimitsValue returns the fixed limits of the report.
func piiReportLimitsValue() piiReportLimits {
	return piiReportLimits{
		// Usage events that are dropped under load take their counts with
		// them.
		Counts:       "best_effort",
		TargetsBasis: "configured_targets",
		// A destination is private by the literal address in its base URL: an
		// internal DNS name counts as external, and what a proxy behind a
		// private address does is not known.
		PrivateTargetBasis: "literal_base_url_address",
		CoverageEndpoints:  proxy.PIICoverageEndpoints(),
		// An alias or a more specific entry can answer a name a wildcard
		// entry also matches.
		WildcardNamesReroutable: true,
		FileUploadsCovered:      false,
		MCPCovered:              false,
	}
}

// piiReportPolicyOf renders the effective organization policy and the level
// each value comes from. org may be nil.
func piiReportPolicyOf(g piipolicy.Global, eff piipolicy.View, org *proxy.PIIAppliedPolicy) piiReportPolicy {
	var p piipolicy.Policy
	if org != nil {
		p = org.Settings
	}
	var rules piipolicy.RulesPolicy
	if p.Rules != nil {
		rules = *p.Rules
	}
	var ner piipolicy.NERPolicy
	if p.NER != nil {
		ner = *p.NER
	}
	locks := piipolicy.OrgLocks(g)
	sw := func(value bool, own *bool, field string) piiReportSwitch {
		s := piiReportSwitch{Value: value, SetBy: piiSetByGlobal, LockedBy: locks[field]}
		if own != nil && s.LockedBy == "" {
			s.SetBy = piiSetByOrg
		}
		return s
	}
	score := func(value float64, own *float64) piiReportScore {
		if own != nil {
			return piiReportScore{Value: value, SetBy: piiSetByOrg}
		}
		return piiReportScore{Value: value, SetBy: piiSetByGlobal}
	}
	out := piiReportPolicy{
		Enabled: sw(eff.Enabled, p.Enabled, "enabled"),
		Rules: piiReportRules{
			Checksums:   sw(eff.Rules.Checksums, rules.Checksums, "rules.checksums"),
			GermanIDs:   sw(eff.Rules.GermanIDs, rules.GermanIDs, "rules.german_ids"),
			Names:       sw(eff.Rules.Names, rules.Names, "rules.names"),
			IPAddresses: sw(eff.Rules.IPAddresses, rules.IPAddresses, "rules.ip_addresses"),
		},
		NER: piiReportNER{
			MinScore:           score(eff.NER.MinScore, ner.MinScore),
			CommonWordMinScore: score(eff.NER.CommonWordMinScore, ner.CommonWordMinScore),
			ContextRule:        sw(eff.NER.ContextRule, ner.ContextRule, "ner.context_rule"),
		},
		AlwaysMaskCount: eff.AlwaysMaskCount,
		NeverMaskCount:  eff.NeverMaskCount,
	}
	if org != nil {
		out.Configured = true
		out.Version = org.Version
	}
	return out
}

// piiReportTeamsOf renders what each team policy in force adds to the
// organization, teams that turn anonymization on first.
func piiReportTeamsOf(enforced proxy.PIIEnforcement, labels map[string]db.TeamLabel, limit int) piiReportTeams {
	out := piiReportTeams{Total: len(enforced.Teams) + len(enforced.UnreadableTeams), Items: []piiReportTeam{}}
	out.Unreadable = enforced.UnreadableTeams
	if len(out.Unreadable) > limit {
		out.Unreadable, out.Truncated = out.Unreadable[:limit], true
	}
	orgEff := enforced.OrgEffective
	for teamID, team := range enforced.Teams {
		eff := team.Effective
		item := piiReportTeam{
			TeamID:          teamID,
			Name:            labels[teamID].Name,
			Enabled:         eff.Enabled,
			EnablesPII:      eff.Enabled && !orgEff.Enabled,
			EnablesRules:    []string{},
			AlwaysMaskAdded: eff.AlwaysMaskCount - orgEff.AlwaysMaskCount,
		}
		if item.EnablesPII {
			out.EnablingPII++
		}
		for _, r := range []struct {
			name      string
			team, org bool
		}{
			{"checksums", eff.Rules.Checksums, orgEff.Rules.Checksums},
			{"german_ids", eff.Rules.GermanIDs, orgEff.Rules.GermanIDs},
			{"names", eff.Rules.Names, orgEff.Rules.Names},
			{"ip_addresses", eff.Rules.IPAddresses, orgEff.Rules.IPAddresses},
		} {
			if r.team && !r.org {
				item.EnablesRules = append(item.EnablesRules, r.name)
			}
		}
		if eff.NER.MinScore < orgEff.NER.MinScore {
			item.MinScore = &eff.NER.MinScore
		}
		if eff.NER.CommonWordMinScore < orgEff.NER.CommonWordMinScore {
			item.CommonWordMinScore = &eff.NER.CommonWordMinScore
		}
		out.Items = append(out.Items, item)
	}
	slices.SortFunc(out.Items, func(a, b piiReportTeam) int {
		if a.EnablesPII != b.EnablesPII {
			if a.EnablesPII {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.TeamID, b.TeamID))
	})
	if len(out.Items) > limit {
		out.Items, out.Truncated = out.Items[:limit], true
	}
	return out
}

// piiReportExposure ranks a model for the report: external exposure first,
// then private only, then not reachable, then protected.
func piiReportExposure(m piiReportModel) int {
	switch {
	case m.UnprotectedExternal > 0:
		return 0
	case m.UnprotectedPrivate > 0:
		return 1
	case m.Coverage == proxy.PIIPreviewCoverageNotReachable:
		return 2
	}
	return 3
}

// piiReportModelsOf applies the organization's on/off state to the coverage of
// its models and orders them by exposure. With anonymization off every target
// receives the text unchanged; a model without a target stays not reachable.
func piiReportModelsOf(coverage []proxy.PIIModelCoverage, enabled bool, limit int) piiReportModels {
	out := piiReportModels{Total: len(coverage)}
	items := make([]piiReportModel, 0, len(coverage))
	for _, m := range coverage {
		item := piiReportModel{
			Name:                m.Name,
			Type:                m.Type,
			Pattern:             m.Pattern,
			Coverage:            m.Coverage,
			Reason:              m.Reason,
			Targets:             m.Targets,
			UnprotectedTargets:  m.UnfilteredTargets,
			UnprotectedPrivate:  m.UnfilteredPrivate,
			UnprotectedExternal: m.UnfilteredTargets - m.UnfilteredPrivate,
			UnprotectedReasons:  m.UnfilteredReasons,
			FallbackModels:      m.FallbackModels,
			CoverageIfEnabled:   m.Coverage,
			ReasonIfEnabled:     m.Reason,
		}
		if !enabled && m.Targets > 0 {
			item.Coverage = proxy.PIIPreviewCoverageNone
			item.Reason = proxy.PIIPreviewReasonDisabled
			item.UnprotectedTargets = m.Targets
			item.UnprotectedPrivate = m.PrivateTargets
			item.UnprotectedExternal = m.Targets - m.PrivateTargets
			item.UnprotectedReasons = []string{proxy.PIIPreviewReasonDisabled}
		}
		item.Unprotected = item.UnprotectedTargets > 0
		switch {
		case item.UnprotectedExternal > 0:
			out.UnprotectedExternal++
		case item.Unprotected:
			out.UnprotectedPrivateOnly++
		case item.Coverage == proxy.PIIPreviewCoverageNotReachable:
			out.NotReachable++
		}
		items = append(items, item)
	}
	out.Unprotected = out.UnprotectedExternal + out.UnprotectedPrivateOnly
	slices.SortFunc(items, func(a, b piiReportModel) int {
		return cmp.Or(cmp.Compare(piiReportExposure(a), piiReportExposure(b)), cmp.Compare(a.Name, b.Name))
	})
	if len(items) > limit {
		items, out.Truncated = items[:limit], true
	}
	out.Items = items
	return out
}

// piiReportDetectionsOf renders the counts. The total is the sum over the
// types, whose number is fixed, so it is complete when other lists are cut.
func piiReportDetectionsOf(s db.PIIUsageSummary) piiReportDetections {
	out := piiReportDetections{
		ByType:          make([]piiReportTypeCount, 0, len(s.Types)),
		ByTeam:          []piiReportTeamCount{},
		ByModel:         []piiReportModelCount{},
		TeamsTruncated:  s.TeamsTruncated,
		ModelsTruncated: s.ModelsTruncated,
	}
	for _, t := range s.Types {
		out.ByType = append(out.ByType, piiReportTypeCount{Type: t.Key, Count: t.Count})
		out.Total += t.Count
	}
	for _, t := range s.Teams {
		out.ByTeam = append(out.ByTeam, piiReportTeamCount{TeamID: t.TeamID, Name: t.Name, Deleted: t.Deleted, Count: t.Count})
	}
	for _, m := range s.Models {
		out.ByModel = append(out.ByModel, piiReportModelCount{Model: m.Key, Count: m.Count})
	}
	return out
}

// piiReportNameRecognition reports the configured name recognition model, not
// whether its helper is healthy.
func (h *Handler) piiReportNameRecognition(g piipolicy.Global) piiReportNameRecognition {
	if !g.ModelDetection {
		return piiReportNameRecognition{}
	}
	return piiReportNameRecognition{
		Configured: true,
		Source:     h.PIINameModel.Source,
		ModelID:    h.PIINameModel.ID,
		Digest:     h.PIINameModel.Digest,
		RunsAs:     h.PIINameModel.RunsAs,
	}
}

// piiReportCounting describes the counts of a period starting at from.
func (h *Handler) piiReportCounting(from, now time.Time) piiReportCounting {
	out := piiReportCounting{
		Unit:           "replaced_values",
		RepeatsCounted: true,
		Requests:       "forwarded_successful",
		TimeBucket:     "utc_hour",
		ModelBasis:     "configured_model_entry",
		StoredFields:   []string{"org_id", "team_id", "model", "type", "hour", "count"},
		NeverStored:    []string{"original_values", "pseudonyms", "text", "positions", "request_ids"},
	}
	if h.UsageRetention > 0 {
		out.RetentionDays = int(math.Ceil(h.UsageRetention.Hours() / 24))
		out.BeyondRetention = from.Before(now.Add(-h.UsageRetention))
	}
	return out
}

// csvCell makes a value safe for spreadsheets, which run a cell that starts
// like a formula: such a value gets a leading apostrophe.
func csvCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r\n", rune(s[0])) {
		return "'" + s
	}
	return s
}

// GetOrgPIIReportCSV handles GET /api/v1/orgs/:org_id/pii/report.csv.
//
// @Summary      Export PII detection counts as CSV
// @Description  Returns the detection counts of the period per UTC day, team, model and type as UTF-8 CSV with a byte order mark. Values that a spreadsheet would read as a formula start with an apostrophe. A period with more than 100000 rows is refused with 400 report_too_large. Requires the pii_governance license feature.
// @Tags         pii
// @Produce      text/csv
// @Param        org_id  path      string  true   "Organization ID"
// @Param        from    query     string  false  "Start of the range (RFC3339), default 30 days before to, floored to the hour"
// @Param        to      query     string  false  "Exclusive end of the range (RFC3339), default now. Rounded up to the hour and never later than the start of the current UTC hour"
// @Success      200     {string}  string  "day,team_id,team,team_deleted,model,type,count"
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/pii/report.csv [get]
func (h *Handler) GetOrgPIIReportCSV(c fiber.Ctx) error {
	org, f, ok := h.piiReportRequest(c)
	if !ok {
		return nil
	}
	rows, truncated, err := h.DB.PIIUsageRows(c.Context(), f, h.piiReportMaxRows())
	if err != nil {
		h.Log.ErrorContext(c.Context(), "pii report csv", slog.String("org_id", org.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII statistics")
	}
	if truncated {
		return apierror.Send(c, fiber.StatusBadRequest, "report_too_large",
			"the period holds too many rows, choose a shorter one")
	}

	var buf bytes.Buffer
	// The byte order mark makes spreadsheets read the file as UTF-8.
	buf.WriteString("\uFEFF")
	w := csv.NewWriter(&buf)
	if err := w.Write([]string{"day", "team_id", "team", "team_deleted", "model", "type", "count"}); err != nil {
		h.Log.ErrorContext(c.Context(), "pii report csv: write", slog.String("org_id", org.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to write CSV")
	}
	for _, r := range rows {
		record := []string{r.Day, csvCell(r.TeamID), csvCell(r.TeamName), strconv.FormatBool(r.TeamDeleted),
			csvCell(r.Model), csvCell(r.PIIType), strconv.FormatInt(r.Count, 10)}
		if err := w.Write(record); err != nil {
			h.Log.ErrorContext(c.Context(), "pii report csv: write", slog.String("org_id", org.ID), slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to write CSV")
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		h.Log.ErrorContext(c.Context(), "pii report csv: flush", slog.String("org_id", org.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to write CSV")
	}

	// The filename names the last day that has data in it; the period end is
	// exclusive.
	last := f.From
	if f.To.After(f.From) {
		last = f.To.Add(-time.Nanosecond)
	}
	name := "pii-detections_" + f.From.Format(time.DateOnly) + "_" + last.Format(time.DateOnly) + ".csv"
	c.Set(fiber.HeaderContentType, "text/csv; charset=utf-8")
	c.Set(fiber.HeaderContentDisposition, "attachment; filename=\""+name+"\"")
	return c.Send(buf.Bytes())
}
