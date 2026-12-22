package admin

import (
	"bytes"
	"encoding/csv"
	"errors"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	apihealth "github.com/voidmind-io/voidllm/internal/api/health"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/db"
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

// PIICoverageSource reports which targets of each model anonymize requests. It
// is implemented by *proxy.ProxyHandler.
type PIICoverageSource interface {
	PIIModelCoverage(orgID string) []proxy.PIIModelCoverage
}

// PIINameModel identifies the configured name recognition model. It never
// holds a path or a host name.
type PIINameModel struct {
	// Source is PIINameModelCatalog or PIINameModelCustom.
	Source string
	// ID is the catalog id, empty for a custom model.
	ID string
	// Digest is the pinned manifest digest of a catalog model.
	Digest string
}

// piiReportResponse is the body of the data protection report. It holds
// settings, coverage and counts, never terms, values or addresses.
type piiReportResponse struct {
	Org             piiReportOrg             `json:"org"`
	Period          piiReportPeriod          `json:"period"`
	GeneratedAt     string                   `json:"generated_at"`
	Version         string                   `json:"version"`
	Policy          piiReportPolicy          `json:"policy"`
	Teams           piiReportTeams           `json:"teams"`
	Models          piiReportModels          `json:"models"`
	Detections      piiReportDetections      `json:"detections"`
	NameRecognition piiReportNameRecognition `json:"name_recognition"`
	Counting        piiReportCounting        `json:"counting"`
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
	// Configured reports whether the organization has a stored policy.
	Configured bool   `json:"configured"`
	Version    int    `json:"version"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

// piiReportTeam is what one team policy adds to the organization policy.
type piiReportTeam struct {
	TeamID string `json:"team_id"`
	Name   string `json:"name"`
	// Enabled reports whether anonymization applies to the team.
	Enabled bool `json:"enabled"`
	// EnablesPII is true when only the team policy turns anonymization on.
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
	Total     int             `json:"total"`
	Truncated bool            `json:"truncated"`
	Items     []piiReportTeam `json:"items"`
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
	Unprotected        bool     `json:"unprotected"`
	Targets            int      `json:"targets"`
	UnprotectedTargets int      `json:"unprotected_targets"`
	UnprotectedReasons []string `json:"unprotected_reasons"`
	FallbackModels     []string `json:"fallback_models"`
	// CoverageIfEnabled and ReasonIfEnabled apply where anonymization is on,
	// for example to a team that turns it on itself.
	CoverageIfEnabled string `json:"coverage_if_enabled"`
	ReasonIfEnabled   string `json:"reason_if_enabled"`
}

type piiReportModels struct {
	// Total and Unprotected count every model, also those cut from Items.
	Total       int              `json:"total"`
	Unprotected int              `json:"unprotected"`
	Truncated   bool             `json:"truncated"`
	Items       []piiReportModel `json:"items"`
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
	from, to, ok := parsePIIStatsRange(c)
	if !ok {
		return nil, f, false
	}
	return org, db.PIIUsageFilter{OrgID: orgID, From: from, To: to}, true
}

// GetOrgPIIReport handles GET /api/v1/orgs/:org_id/pii/report.
//
// @Summary      Get the data protection report
// @Description  Returns the effective PII policy of the organization, what team policies add, which targets of each model anonymize (fallbacks included), the detection counts of the period and the configured name recognition model. It holds no terms, values or addresses. The range follows the statistics endpoints. Requires the pii_governance license feature.
// @Tags         pii
// @Produce      json
// @Param        org_id  path      string  true   "Organization ID"
// @Param        from    query     string  false  "Start of the range (RFC3339), default 30 days before to, floored to the hour"
// @Param        to      query     string  false  "Exclusive end of the range (RFC3339), default now"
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
	if h.PIICoverage == nil {
		h.Log.ErrorContext(c.Context(), "pii report: no coverage source", slog.String("org_id", org.ID))
		return apierror.InternalError(c, "failed to build PII report")
	}
	policies, err := h.DB.ListOrgPIIPolicies(c.Context(), h.EncryptionKey, org.ID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "pii report: policies", slog.String("org_id", org.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	counts, err := h.DB.PIIUsageReport(c.Context(), f)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "pii report: counts", slog.String("org_id", org.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII statistics")
	}

	g := h.piiGlobal()
	orgEff := piipolicy.Merge(g, layerOf(policies.Org), nil)
	now := time.Now().UTC()
	from := f.From.UTC().Truncate(time.Hour)
	return c.JSON(piiReportResponse{
		Org:             piiReportOrg{ID: org.ID, Name: org.Name},
		Period:          piiReportPeriod{From: from.Format(time.RFC3339), To: f.To.UTC().Format(time.RFC3339)},
		GeneratedAt:     now.Format(time.RFC3339),
		Version:         apihealth.Version,
		Policy:          piiReportPolicyOf(g, orgEff, policies.Org),
		Teams:           piiReportTeamsOf(g, orgEff, policies),
		Models:          piiReportModelsOf(h.PIICoverage.PIIModelCoverage(org.ID), orgEff.Enabled),
		Detections:      piiReportDetectionsOf(counts),
		NameRecognition: h.piiReportNameRecognition(g),
		Counting:        h.piiReportCounting(from, now),
	})
}

// piiReportPolicyOf renders the effective organization policy and the level
// each value comes from. stored may be nil.
func piiReportPolicyOf(g piipolicy.Global, eff *piipolicy.Effective, stored *db.PIIPolicy) piiReportPolicy {
	p := policyOf(stored)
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
	score := func(value, global float64, own *float64) piiReportScore {
		if own != nil || value != global {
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
			MinScore:           score(eff.NER.MinScore, g.NER.MinScore, ner.MinScore),
			CommonWordMinScore: score(eff.NER.CommonWordMinScore, g.NER.CommonWordMinScore, ner.CommonWordMinScore),
			ContextRule:        sw(eff.NER.ContextRule, ner.ContextRule, "ner.context_rule"),
		},
		AlwaysMaskCount: len(eff.AlwaysMask),
		NeverMaskCount:  len(eff.NeverMask),
	}
	if stored != nil {
		out.Configured = true
		out.Version = stored.Version
		out.UpdatedAt = stored.UpdatedAt
	}
	return out
}

// piiReportTeamsOf renders what each team policy adds to the organization.
func piiReportTeamsOf(g piipolicy.Global, orgEff *piipolicy.Effective, policies db.OrgPIIPolicies) piiReportTeams {
	out := piiReportTeams{Total: len(policies.Teams), Items: []piiReportTeam{}}
	teams := policies.Teams
	if len(teams) > piiReportMaxItems {
		teams, out.Truncated = teams[:piiReportMaxItems], true
	}
	orgLayer := layerOf(policies.Org)
	for _, t := range teams {
		eff := piipolicy.Merge(g, orgLayer, layerOf(&t.PIIPolicy))
		item := piiReportTeam{
			TeamID:          t.TeamID,
			Name:            t.TeamName,
			Enabled:         eff.Enabled,
			EnablesPII:      eff.Enabled && !orgEff.Enabled,
			EnablesRules:    []string{},
			AlwaysMaskAdded: len(eff.AlwaysMask) - len(orgEff.AlwaysMask),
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
	return out
}

// piiReportModelsOf applies the organization's on/off state to the coverage of
// its models. With anonymization off every target receives the text unchanged.
func piiReportModelsOf(coverage []proxy.PIIModelCoverage, enabled bool) piiReportModels {
	out := piiReportModels{Total: len(coverage), Items: []piiReportModel{}}
	for _, m := range coverage {
		item := piiReportModel{
			Name:               m.Name,
			Type:               m.Type,
			Pattern:            m.Pattern,
			Coverage:           m.Coverage,
			Reason:             m.Reason,
			Targets:            m.Targets,
			UnprotectedTargets: m.UnfilteredTargets,
			UnprotectedReasons: m.UnfilteredReasons,
			FallbackModels:     m.FallbackModels,
			CoverageIfEnabled:  m.Coverage,
			ReasonIfEnabled:    m.Reason,
		}
		if !enabled {
			item.Coverage = proxy.PIIPreviewCoverageNone
			item.Reason = proxy.PIIPreviewReasonDisabled
			item.UnprotectedTargets = m.Targets
			item.UnprotectedReasons = []string{proxy.PIIPreviewReasonDisabled}
		}
		item.Unprotected = item.UnprotectedTargets > 0
		if item.Unprotected {
			out.Unprotected++
		}
		if len(out.Items) < piiReportMaxItems {
			out.Items = append(out.Items, item)
		}
	}
	out.Truncated = len(coverage) > len(out.Items)
	return out
}

// piiReportDetectionsOf renders the counts. The total is the sum over the
// types, whose number is fixed, so it is complete when other lists are cut.
func piiReportDetectionsOf(s db.PIIUsageSummary) piiReportDetections {
	out := piiReportDetections{
		ByType:  make([]piiReportTypeCount, 0, len(s.Types)),
		ByTeam:  []piiReportTeamCount{},
		ByModel: []piiReportModelCount{},
	}
	for _, t := range s.Types {
		out.ByType = append(out.ByType, piiReportTypeCount{Type: t.Key, Count: t.Count})
		out.Total += t.Count
	}
	teams, models := s.Teams, s.Models
	if len(teams) > piiReportMaxItems {
		teams, out.TeamsTruncated = teams[:piiReportMaxItems], true
	}
	if len(models) > piiReportMaxItems {
		models, out.ModelsTruncated = models[:piiReportMaxItems], true
	}
	for _, t := range teams {
		out.ByTeam = append(out.ByTeam, piiReportTeamCount{TeamID: t.TeamID, Name: t.Name, Deleted: t.Deleted, Count: t.Count})
	}
	for _, m := range models {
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
// @Param        to      query     string  false  "Exclusive end of the range (RFC3339), default now"
// @Success      200     {string}  string  "day,team,model,type,count"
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
	rows, truncated, err := h.DB.PIIUsageRows(c.Context(), f, piiReportCSVMaxRows)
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
	if err := w.Write([]string{"day", "team", "model", "type", "count"}); err != nil {
		h.Log.ErrorContext(c.Context(), "pii report csv: write", slog.String("org_id", org.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to write CSV")
	}
	for _, r := range rows {
		team := r.TeamName
		if team == "" {
			team = r.TeamID
		}
		record := []string{r.Day, csvCell(team), csvCell(r.Model), csvCell(r.PIIType), strconv.FormatInt(r.Count, 10)}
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

	name := "pii-detections_" + f.From.UTC().Format(time.DateOnly) + "_" + f.To.UTC().Format(time.DateOnly) + ".csv"
	c.Set(fiber.HeaderContentType, "text/csv; charset=utf-8")
	c.Set(fiber.HeaderContentDisposition, "attachment; filename=\""+name+"\"")
	return c.Send(buf.Bytes())
}
