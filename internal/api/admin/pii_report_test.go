// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin_test

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/internal/router"
)

const (
	reportUpstreamKey = "sk-upstream-secret-value"
	reportHost        = "upstream-host.example.com"
	reportTeamTerm    = "Zanzibar Holdings"
	reportOrgTerm     = "Quillfeather"
	reportNeverTerm   = "Brombeerweg"
)

// reportModels is a registry with a public model, a private one, a fallback
// chain from a public to a private model and the reverse, a mixed multi
// deployment model, a model with the filter off and a wildcard entry.
func reportModels() []config.ModelConfig {
	off := false
	public := "https://" + reportHost + "/v1"
	private := "http://10.1.2.3:8000/v1"
	m := func(name, base, fallback string) config.ModelConfig {
		return config.ModelConfig{Name: name, Provider: "openai", BaseURL: base, APIKey: reportUpstreamKey, Fallback: fallback}
	}
	mixed := config.ModelConfig{Name: "mixed", Provider: "openai", Strategy: "round-robin", Deployments: []config.DeploymentConfig{
		{Name: "a", Provider: "openai", BaseURL: public, APIKey: reportUpstreamKey},
		{Name: "b", Provider: "vllm", BaseURL: private},
	}}
	filterOff := m("filter-off", public, "")
	filterOff.PIIFilter = &off
	wildcard := config.ModelConfig{Name: "claude-*", Provider: "anthropic", APIKey: reportUpstreamKey, Match: config.MatchPrefix}
	return []config.ModelConfig{
		m("public", public, ""),
		m("private", private, ""),
		m("public-to-private", public, "private"),
		m("private-to-public", private, "public"),
		mixed, filterOff, wildcard,
	}
}

// newReportFixture is a PII fixture whose handler has a proxy to judge the
// coverage with.
func newReportFixture(t *testing.T, name string, global piipolicy.Global) (*piiFixture, *proxy.ProxyHandler) {
	t.Helper()
	f := newPIIFixtureWith(t, name, true, global, nil)
	reg, err := proxy.NewRegistry(reportModels())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	p := proxy.NewProxyHandler(reg, slog.New(slog.DiscardHandler))
	p.AccessCache = proxy.NewModelAccessCache()
	p.Router = router.NewRouter(nil, nil, nil)
	p.FallbackMaxDepth = 3
	p.PIIEngine = pii.NewEngine([]byte("report-test-secret-32-bytes-0000"), nil)
	p.PIIPolicies = f.cache
	p.License = f.handler.License
	f.handler.PIIReportSource = p
	return f, p
}

func (f *piiFixture) reportPath(query string) string {
	return "/api/v1/orgs/" + f.org.ID + "/pii/report" + query
}

func (f *piiFixture) csvPath(query string) string {
	return "/api/v1/orgs/" + f.org.ID + "/pii/report.csv" + query
}

// raw performs a GET and returns status, headers and body.
func (f *piiFixture) rawGet(t *testing.T, path, token string) (int, map[string][]string, string) {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := f.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, resp.Header, string(body)
}

func reportItems(t *testing.T, body map[string]any, section, key string) map[string]map[string]any {
	t.Helper()
	sec, ok := body[section].(map[string]any)
	if !ok {
		t.Fatalf("no section %q", section)
	}
	list, ok := sec["items"].([]any)
	if !ok {
		t.Fatalf("section %q has no items", section)
	}
	out := map[string]map[string]any{}
	for _, e := range list {
		m, _ := e.(map[string]any)
		name, _ := m[key].(string)
		out[name] = m
	}
	return out
}

func storeReportPolicy(t *testing.T, f *piiFixture, scope, teamID string, p piipolicy.Policy) {
	t.Helper()
	if _, err := f.database.PutPIIPolicy(context.Background(), piiTestKey, db.PutPIIPolicyParams{
		Scope: scope, OrgID: f.org.ID, TeamID: teamID, Policy: p,
	}); err != nil {
		t.Fatalf("put policy: %v", err)
	}
	reloadReportPolicies(t, f)
}

// reloadReportPolicies brings the proxy's policy cache up to the database, as
// the policy handlers do after a write.
func reloadReportPolicies(t *testing.T, f *piiFixture) {
	t.Helper()
	if err := f.cache.Reload(context.Background(), func(ctx context.Context) (piipolicy.Snapshot, error) {
		return f.database.LoadPIIPolicySnapshot(ctx, piiTestKey)
	}); err != nil {
		t.Fatalf("reload policies: %v", err)
	}
}

func TestPIIReport_AccessAndValidation(t *testing.T) {
	t.Parallel()
	f, _ := newReportFixture(t, "pii-report-rbac", piiGlobalConfig(true))
	for _, path := range []string{f.reportPath(""), f.csvPath("")} {
		for _, tt := range []struct {
			name, token string
			want        int
		}{
			{"org admin", f.orgAdmin, 200},
			{"system admin", f.sysAdmin, 200},
			{"team admin", f.teamAdmin, 403},
			{"member", f.member, 403},
			{"other org admin", f.foreignAdmin, 403},
			{"anonymous", "", 401},
		} {
			status, header, body := f.rawGet(t, path, tt.token)
			if status != tt.want {
				t.Errorf("%s %s: status = %d, want %d: %s", path, tt.name, status, tt.want, body)
			}
			if status == 200 && !slices.Equal(header["Cache-Control"], []string{"no-store"}) {
				t.Errorf("%s: Cache-Control = %v", path, header["Cache-Control"])
			}
		}
	}

	now := time.Now().UTC()
	for _, q := range []string{
		"?from=yesterday",
		"?to=2026-01-01",
		"?from=" + url.QueryEscape(now.Format(time.RFC3339)) + "&to=" + url.QueryEscape(now.Add(-time.Hour).Format(time.RFC3339)),
		"?from=" + url.QueryEscape(now.AddDate(0, 0, -401).Format(time.RFC3339)),
	} {
		for _, path := range []string{f.reportPath(q), f.csvPath(q)} {
			if status, _, body := f.rawGet(t, path, f.orgAdmin); status != 400 {
				t.Errorf("%s: status = %d, want 400: %s", path, status, body)
			}
		}
	}
	missing := "/api/v1/orgs/does-not-exist/pii/report"
	if status, _, _ := f.rawGet(t, missing, f.sysAdmin); status != 404 {
		t.Errorf("unknown org: status = %d, want 404", status)
	}

	free := newPIIFixture(t, "pii-report-free", false, true)
	for _, path := range []string{free.reportPath(""), free.csvPath("")} {
		status, body, raw := free.call(t, "GET", path, free.orgAdmin, nil)
		if status != 403 || piiErrorCode(body) != "feature_unavailable" {
			t.Errorf("unlicensed %s: status = %d: %s", path, status, raw)
		}
	}
}

func TestPIIReport_PolicyTeamsAndSecrets(t *testing.T) {
	t.Parallel()
	global := piiGlobalConfig(true)
	global.ModelDetection = true
	global.NER = piipolicy.NER{MinScore: 0.5, CommonWordMinScore: 0.9, ContextRule: true}
	f, _ := newReportFixture(t, "pii-report-policy", global)
	f.handler.PIINameModel = admin.PIINameModel{Source: admin.PIINameModelCatalog, ID: "model-x", Digest: "sha256:abc"}
	minScore, teamScore, on := 0.8, 0.4, true
	storeReportPolicy(t, f, db.PIIScopeOrg, "", piipolicy.Policy{
		AlwaysMask: []piipolicy.Term{{Term: reportOrgTerm, Type: piipolicy.TypeOrg}},
		NeverMask:  []string{reportNeverTerm},
		NER:        &piipolicy.NERPolicy{MinScore: &minScore},
	})
	storeReportPolicy(t, f, db.PIIScopeTeam, f.team.ID, piipolicy.Policy{
		Rules:      &piipolicy.RulesPolicy{IPAddresses: &on},
		AlwaysMask: []piipolicy.Term{{Term: reportTeamTerm, Type: piipolicy.TypeCustom}},
		NER:        &piipolicy.NERPolicy{MinScore: &teamScore},
	})

	for _, token := range []string{f.orgAdmin, f.sysAdmin} {
		status, body, raw := f.call(t, "GET", f.reportPath(""), token, nil)
		if status != 200 {
			t.Fatalf("status = %d: %s", status, raw)
		}
		_, _, csvRaw := f.rawGet(t, f.csvPath(""), token)
		for _, secret := range []string{reportTeamTerm, reportOrgTerm, reportNeverTerm, reportUpstreamKey, reportHost, "10.1.2.3", "http://", "https://"} {
			if strings.Contains(raw, secret) || strings.Contains(csvRaw, secret) {
				t.Errorf("response contains %q", secret)
			}
			if strings.Contains(f.logs.String(), reportTeamTerm) || strings.Contains(f.logs.String(), reportOrgTerm) {
				t.Errorf("logs contain a term")
			}
		}
		policy := body["policy"].(map[string]any)
		if policy["always_mask_count"].(float64) != 1 || policy["never_mask_count"].(float64) != 1 {
			t.Errorf("term counts = %v / %v", policy["always_mask_count"], policy["never_mask_count"])
		}
		enabled := policy["enabled"].(map[string]any)
		if enabled["value"] != true || enabled["set_by"] != "global" || enabled["locked_by"] != "global" {
			t.Errorf("enabled = %v", enabled)
		}
		score := policy["ner"].(map[string]any)["min_score"].(map[string]any)
		if score["value"].(float64) != 0.8 || score["set_by"] != "org" {
			t.Errorf("min_score = %v", score)
		}
		team := reportItems(t, body, "teams", "team_id")[f.team.ID]
		if team["name"] != "Team" || team["always_mask_added"].(float64) != 1 || team["min_score"].(float64) != 0.4 || team["enables_pii"] != false {
			t.Errorf("team = %v", team)
		}
		if rules := team["enables_rules"].([]any); len(rules) != 1 || rules[0] != "ip_addresses" {
			t.Errorf("enables_rules = %v", rules)
		}
		ner := body["name_recognition"].(map[string]any)
		if ner["configured"] != true || ner["model_id"] != "model-x" || ner["digest"] != "sha256:abc" {
			t.Errorf("name_recognition = %v", ner)
		}
	}
}

func TestPIIReport_CoverageMatchesPreview(t *testing.T) {
	t.Parallel()
	f, p := newReportFixture(t, "pii-report-coverage", piiGlobalConfig(true))
	status, body, raw := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
	if status != 200 {
		t.Fatalf("status = %d: %s", status, raw)
	}
	models := reportItems(t, body, "models", "name")
	preview := previewApp(f, p)
	for name, want := range map[string]struct {
		coverage, reason string
		unprotected      bool
	}{
		"public":            {"all", "ok", false},
		"private":           {"none", "model_private", true},
		"public-to-private": {"partial", "partial", true},
		"private-to-public": {"partial", "partial", true},
		"mixed":             {"partial", "partial", true},
		"filter-off":        {"none", "pii_filter_off", true},
		"claude-*":          {"all", "ok", false},
	} {
		m, ok := models[name]
		if !ok {
			t.Errorf("model %q missing", name)
			continue
		}
		if m["coverage"] != want.coverage || m["reason"] != want.reason || m["unprotected"] != want.unprotected {
			t.Errorf("%s = %v/%v unprotected %v, want %v", name, m["coverage"], m["reason"], m["unprotected"], want)
		}
		requested := strings.Replace(name, "*", "test", 1)
		got := runPreview(t, preview, f.orgAdmin, requested)
		if got["coverage"] != m["coverage"] || got["reason"] != m["reason"] {
			t.Errorf("%s: preview %v/%v, report %v/%v", name, got["coverage"], got["reason"], m["coverage"], m["reason"])
		}
	}
	for name, split := range map[string][2]float64{
		"public": {0, 0}, "private": {1, 0}, "public-to-private": {1, 0},
		"private-to-public": {1, 0}, "mixed": {1, 0}, "filter-off": {0, 1},
	} {
		m := models[name]
		if m["unprotected_private_targets"] != split[0] || m["unprotected_external_targets"] != split[1] {
			t.Errorf("%s split = %v/%v, want %v", name, m["unprotected_private_targets"], m["unprotected_external_targets"], split)
		}
	}
	if fb := models["public-to-private"]["fallback_models"].([]any); len(fb) != 1 || fb[0] != "private" {
		t.Errorf("fallback_models = %v", fb)
	}
	summary := body["models"].(map[string]any)
	if summary["total"].(float64) != 7 || summary["unprotected"].(float64) != 5 || summary["truncated"] != false {
		t.Errorf("summary = total %v unprotected %v truncated %v", summary["total"], summary["unprotected"], summary["truncated"])
	}
	if summary["unprotected_external"].(float64) != 1 || summary["unprotected_private_only"].(float64) != 4 || summary["not_reachable"].(float64) != 0 {
		t.Errorf("summary split = %v", summary)
	}
	var order []string
	for _, e := range summary["items"].([]any) {
		order = append(order, e.(map[string]any)["name"].(string))
	}
	want := []string{"filter-off", "mixed", "private", "private-to-public", "public-to-private", "claude-*", "public"}
	if !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
}

// The organization allowlist limits the listed models and ends fallback
// chains.
func TestPIIReport_AllowlistLimitsModels(t *testing.T) {
	t.Parallel()
	f, p := newReportFixture(t, "pii-report-allow", piiGlobalConfig(true))
	p.AccessCache.Load(map[string][]string{f.org.ID: {"public-to-private", "claude-opus-9"}}, nil, nil)
	_, body, _ := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
	models := reportItems(t, body, "models", "name")
	if len(models) != 2 || models["public-to-private"] == nil || models["claude-opus-9"] == nil {
		t.Fatalf("models = %v", models)
	}
	if models["public-to-private"]["coverage"] != "all" {
		t.Errorf("denied fallback must end the chain: %v", models["public-to-private"])
	}
}

func TestPIIReport_PIIOffAndEmpty(t *testing.T) {
	t.Parallel()
	f, _ := newReportFixture(t, "pii-report-off", piiGlobalConfig(false))
	status, body, raw := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
	if status != 200 {
		t.Fatalf("status = %d: %s", status, raw)
	}
	m := reportItems(t, body, "models", "name")["public"]
	if m["coverage"] != "none" || m["reason"] != "pii_disabled" || m["unprotected"] != true || m["coverage_if_enabled"] != "all" {
		t.Errorf("public = %v", m)
	}
	if body["policy"].(map[string]any)["configured"] != false {
		t.Errorf("policy configured")
	}
	if len(reportItems(t, body, "teams", "team_id")) != 0 {
		t.Errorf("teams not empty")
	}
	det := body["detections"].(map[string]any)
	if det["total"].(float64) != 0 || len(det["by_type"].([]any)) != 0 || len(det["by_team"].([]any)) != 0 {
		t.Errorf("detections = %v", det)
	}
	if body["name_recognition"].(map[string]any)["configured"] != false {
		t.Errorf("name recognition configured")
	}
	_, _, csvRaw := f.rawGet(t, f.csvPath(""), f.orgAdmin)
	if strings.TrimPrefix(csvRaw, "\uFEFF") != "day,team_id,team,team_deleted,model,type,count\n" {
		t.Errorf("empty csv = %q", csvRaw)
	}
}

func TestPIIReport_CountsMatchStatsAndDeletedTeam(t *testing.T) {
	t.Parallel()
	f, _ := newReportFixture(t, "pii-report-counts", piiGlobalConfig(true))
	seedPIIStats(t, f)
	on := true
	storeReportPolicy(t, f, db.PIIScopeTeam, f.team2.ID, piipolicy.Policy{Enabled: &on})
	if _, err := f.database.DeleteTeam(context.Background(), f.team2.ID); err != nil {
		t.Fatalf("delete team: %v", err)
	}
	reloadReportPolicies(t, f)

	_, body, raw := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
	det := body["detections"].(map[string]any)
	if det["total"].(float64) != 15 {
		t.Fatalf("total = %v: %s", det["total"], raw)
	}
	for group, spec := range map[string]struct{ list, key string }{
		"type": {"by_type", "type"}, "team": {"by_team", "team_id"}, "model": {"by_model", "model"},
	} {
		_, stats, _ := f.call(t, "GET", f.statsPath("?group_by="+group), f.orgAdmin, nil)
		want := statsTotals(t, stats)
		got := map[string]float64{}
		for _, e := range det[spec.list].([]any) {
			m := e.(map[string]any)
			got[m[spec.key].(string)] = m["count"].(float64)
		}
		if len(got) != len(want) {
			t.Errorf("%s: %v, stats %v", group, got, want)
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s %q = %v, stats %v", group, k, got[k], v)
			}
		}
	}
	for _, e := range det["by_team"].([]any) {
		m := e.(map[string]any)
		switch m["team_id"] {
		case f.team2.ID:
			if m["name"] != "Team Two" || m["deleted"] != true {
				t.Errorf("deleted team = %v", m)
			}
		case f.team.ID:
			if m["name"] != "Team" || m["deleted"] != false {
				t.Errorf("team = %v", m)
			}
		}
	}
	if len(reportItems(t, body, "teams", "team_id")) != 0 {
		t.Errorf("the policy of a deleted team is listed")
	}
}

func TestPIIReport_CSVContentAndInjection(t *testing.T) {
	t.Parallel()
	f, _ := newReportFixture(t, "pii-report-csv", piiGlobalConfig(true))
	now := time.Now().UTC().Truncate(time.Hour)
	bucket := db.FormatTimestamp(now.Add(-time.Hour))
	names := []string{"=HYPERLINK(\"x\")", "+1", "-1", "@cmd", "\tx", "\rx", "Müller, \"Team\""}
	for i, name := range names {
		team := mustCreateTeam(t, f.database, f.org.ID, name, "inj-"+strings.Repeat("x", i+1))
		if err := f.database.UpsertPIIUsageHourlyQ(context.Background(), f.database.SQL(), db.PIIUsageRollup{
			OrgID: f.org.ID, TeamID: team.ID, ModelName: "=model", PIIType: "EMAIL", BucketHour: bucket, DetectionCount: 2,
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	status, header, raw := f.rawGet(t, f.csvPath(""), f.orgAdmin)
	if status != 200 {
		t.Fatalf("status = %d: %s", status, raw)
	}
	if got := header["Content-Type"]; !slices.Equal(got, []string{"text/csv; charset=utf-8"}) {
		t.Errorf("content type = %v", got)
	}
	if got := header["Content-Disposition"]; len(got) != 1 || !strings.HasPrefix(got[0], "attachment; filename=\"pii-detections_") || !strings.HasSuffix(got[0], ".csv\"") {
		t.Errorf("disposition = %v", got)
	}
	records, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(raw, "\uFEFF"))).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if !slices.Equal(records[0], []string{"day", "team_id", "team", "team_deleted", "model", "type", "count"}) || len(records) != len(names)+1 {
		t.Fatalf("records = %q", records)
	}
	teams := map[string]bool{}
	for _, r := range records[1:] {
		teams[r[2]] = true
		if r[0] != now.Add(-time.Hour).Format(time.DateOnly) || r[1] == "" || r[3] != "false" || r[4] != "'=model" || r[5] != "EMAIL" || r[6] != "2" {
			t.Errorf("record = %q", r)
		}
	}
	for _, name := range names {
		want := name
		if !strings.HasPrefix(name, "M") {
			want = "'" + name
		}
		if !teams[want] {
			t.Errorf("team cell %q missing in %v", want, teams)
		}
	}
}

// The CSV is refused, not cut, one row above the bound, and the lists of the
// report are cut one entry above theirs.
func TestPIIReport_Bounds(t *testing.T) {
	t.Parallel()
	const rowCap, listCap = 3, 2
	f, _ := newReportFixture(t, "pii-report-bounds", piiGlobalConfig(true))
	f.handler.SetPIIReportCaps(listCap, rowCap)
	bucket := db.FormatTimestamp(time.Now().UTC().Truncate(time.Hour).Add(-time.Hour))
	added := 0
	// addUpTo adds rows, each of its own model and team, until n exist.
	addUpTo := func(n int) {
		t.Helper()
		for ; added < n; added++ {
			if err := f.database.UpsertPIIUsageHourlyQ(context.Background(), f.database.SQL(), db.PIIUsageRollup{
				OrgID: f.org.ID, TeamID: fmt.Sprintf("team-%d", added), ModelName: fmt.Sprintf("m%d", added),
				PIIType: "EMAIL", BucketHour: bucket, DetectionCount: 1,
			}); err != nil {
				t.Fatalf("seed: %v", err)
			}
		}
	}

	for _, rows := range []int{listCap, listCap + 1, rowCap, rowCap + 1} {
		addUpTo(rows)
		det := reportSection(t, f, "detections")
		cut := rows > listCap
		if det["models_truncated"] != cut || det["teams_truncated"] != cut || det["total"].(float64) != float64(rows) ||
			len(det["by_model"].([]any)) != min(rows, listCap) || len(det["by_team"].([]any)) != min(rows, listCap) {
			t.Errorf("%d rows: detections = %v", rows, det)
		}
		status, _, raw := f.rawGet(t, f.csvPath(""), f.orgAdmin)
		if rows > rowCap {
			if status != 400 || !strings.Contains(raw, `"report_too_large"`) {
				t.Errorf("%d rows: status = %d: %s", rows, status, raw)
			}
		} else if status != 200 || strings.Count(raw, "\n") != rows+1 {
			t.Errorf("%d rows: status = %d: %s", rows, status, raw)
		}
	}
}
