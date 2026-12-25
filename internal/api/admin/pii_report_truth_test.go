// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// fakeReportSource returns canned enforcement and coverage.
type fakeReportSource struct {
	enforced proxy.PIIEnforcement
	coverage []proxy.PIIModelCoverage
}

func (s fakeReportSource) PIIEnforcement(string) (proxy.PIIEnforcement, bool) {
	return s.enforced, true
}

func (s fakeReportSource) PIIModelCoverage(string) []proxy.PIIModelCoverage { return s.coverage }

func reportSection(t *testing.T, f *piiFixture, key string) map[string]any {
	t.Helper()
	status, body, raw := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
	if status != 200 {
		t.Fatalf("status = %d: %s", status, raw)
	}
	section, ok := body[key].(map[string]any)
	if !ok {
		t.Fatalf("no section %q: %s", key, raw)
	}
	return section
}

// A wildcard entry that routing does not serve reaches nothing. It must not be
// shown as protected, whether anonymization is on or off.
func TestPIIReport_NotReachableModel(t *testing.T) {
	t.Parallel()
	for name, on := range map[string]bool{"pii-report-unreachable-on": true, "pii-report-unreachable-off": false} {
		f, p := newReportFixture(t, name, piiGlobalConfig(on))
		reg, err := proxy.NewRegistry([]config.ModelConfig{
			{Name: "broken-*", Provider: "azure", BaseURL: "https://x.example.com", Match: config.MatchPrefix},
		})
		if err != nil {
			t.Fatalf("registry: %v", err)
		}
		p.Registry = reg
		models := reportSection(t, f, "models")
		m := models["items"].([]any)[0].(map[string]any)
		if m["coverage"] != "not_reachable" || m["reason"] != "no_target" || m["unprotected"] != false ||
			m["coverage_if_enabled"] != "not_reachable" || m["targets"].(float64) != 0 {
			t.Errorf("%s: %v", name, m)
		}
		if models["unprotected"].(float64) != 0 || models["not_reachable"].(float64) != 1 {
			t.Errorf("%s: summary %v", name, models)
		}
	}
}

// The most exposed models and the teams that turn PII on survive the cut.
func TestPIIReport_CutKeepsTheExposed(t *testing.T) {
	t.Parallel()
	const listCap, entries = 4, 6
	f := newPIIFixture(t, "pii-report-cut", true, false)
	f.handler.SetPIIReportCaps(listCap, 0)
	coverage := make([]proxy.PIIModelCoverage, 0, entries)
	for i := range entries - 3 {
		coverage = append(coverage, proxy.PIIModelCoverage{
			Name: fmt.Sprintf("a%04d", i), Coverage: "all", Reason: "ok", Targets: 1,
		})
	}
	coverage = append(coverage,
		proxy.PIIModelCoverage{Name: "z-unreachable", Coverage: "not_reachable", Reason: "no_target"},
		proxy.PIIModelCoverage{Name: "z-private", Coverage: "none", Reason: "model_private", Targets: 1, PrivateTargets: 1, UnfilteredTargets: 1, UnfilteredPrivate: 1},
		proxy.PIIModelCoverage{Name: "z-external", Coverage: "none", Reason: "pii_filter_off", Targets: 1, UnfilteredTargets: 1},
	)
	on := true
	global := piiGlobalConfig(false)
	enabled := piipolicy.GlobalEffective(piiGlobalConfig(true)).View(false)
	disabled := piipolicy.GlobalEffective(global).View(false)
	teams := map[string]proxy.PIIAppliedPolicy{}
	for i := range entries {
		teams[fmt.Sprintf("team-%04d", i)] = proxy.PIIAppliedPolicy{Version: 1, Effective: disabled}
	}
	f.handler.PIIReportSource = fakeReportSource{
		enforced: proxy.PIIEnforcement{
			Global: global, OrgEffective: enabled, Teams: teams,
			Org: &proxy.PIIAppliedPolicy{Settings: piipolicy.Policy{Enabled: &on}, Version: 1, Effective: enabled},
		},
		coverage: coverage,
	}
	// With the organization on, the on/off state applies to the coverage as is.
	models := reportSection(t, f, "models")
	items := models["items"].([]any)
	var head []string
	for _, e := range items[:3] {
		head = append(head, e.(map[string]any)["name"].(string))
	}
	if !slices.Equal(head, []string{"z-external", "z-private", "z-unreachable"}) || len(items) != listCap || models["truncated"] != true {
		t.Errorf("models head = %v, %d items", head, len(items))
	}
	if models["total"].(float64) != entries || models["unprotected_external"].(float64) != 1 ||
		models["unprotected_private_only"].(float64) != 1 || models["not_reachable"].(float64) != 1 {
		t.Errorf("models summary = %v %v %v %v", models["total"], models["unprotected_external"], models["unprotected_private_only"], models["not_reachable"])
	}

	// The organization off: only the last team, by id, turns PII on.
	teams["team-9999"] = proxy.PIIAppliedPolicy{Version: 1, Effective: enabled}
	f.handler.PIIReportSource = fakeReportSource{
		enforced: proxy.PIIEnforcement{Global: global, OrgEffective: disabled, Teams: teams},
	}
	section := reportSection(t, f, "teams")
	list := section["items"].([]any)
	if list[0].(map[string]any)["team_id"] != "team-9999" || len(list) != listCap || section["truncated"] != true ||
		section["total"].(float64) != entries+1 || section["enabling_pii"].(float64) != 1 {
		t.Errorf("teams = first %v total %v enabling %v", list[0], section["total"], section["enabling_pii"])
	}
}

// After a write the proxy has not picked up, the report describes what is
// enforced and says that the stored policies differ.
func TestPIIReport_ReportsEnforcedPolicies(t *testing.T) {
	t.Parallel()
	f, _ := newReportFixture(t, "pii-report-enforced", piiGlobalConfig(false))
	on := true
	policy := piipolicy.Policy{Enabled: &on}
	for _, scope := range []struct{ scope, team string }{{db.PIIScopeOrg, ""}, {db.PIIScopeTeam, f.team.ID}} {
		if _, err := f.database.PutPIIPolicy(context.Background(), piiTestKey, db.PutPIIPolicyParams{
			Scope: scope.scope, OrgID: f.org.ID, TeamID: scope.team, Policy: policy,
		}); err != nil {
			t.Fatalf("put: %v", err)
		}
	}
	check := func(wantEnforced bool) {
		t.Helper()
		_, body, raw := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
		got := body["policy"].(map[string]any)
		enabled := got["enabled"].(map[string]any)["value"]
		model := reportItems(t, body, "models", "name")["public"]
		if body["stored_policies_match"] != wantEnforced || got["configured"] != wantEnforced || enabled != wantEnforced {
			t.Errorf("match %v configured %v enabled %v, want %v: %s", body["stored_policies_match"], got["configured"], enabled, wantEnforced, raw)
		}
		if want := map[bool]string{true: "all", false: "none"}[wantEnforced]; model["coverage"] != want {
			t.Errorf("coverage = %v, want %s", model["coverage"], want)
		}
		if teams := len(reportItems(t, body, "teams", "team_id")); (teams == 1) != wantEnforced {
			t.Errorf("teams = %d", teams)
		}
		if _, has := got["updated_at"]; has != wantEnforced {
			t.Errorf("updated_at present = %v", has)
		}
	}
	check(false)
	reloadReportPolicies(t, f)
	check(true)

	// A deletion that has not reached the cache: the policy is still enforced.
	if err := f.database.DeleteTeamPIIPolicy(context.Background(), f.team.ID, nil); err != nil {
		t.Fatalf("delete: %v", err)
	}
	_, body, _ := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
	if body["stored_policies_match"] != false || len(reportItems(t, body, "teams", "team_id")) != 1 {
		t.Errorf("after delete: match %v", body["stored_policies_match"])
	}
}

func TestPIIReport_Range(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 14, 25, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return time.Date(2026, 5, 10, h, m, 0, 0, time.UTC) }
	for _, tt := range []struct {
		name                   string
		from, to, start, until time.Time
	}{
		{"open end is the current hour", at(1, 30), now, at(1, 0), at(14, 0)},
		{"future end", at(1, 0), at(23, 0), at(1, 0), at(14, 0)},
		{"past end rounds up", at(1, 0), at(9, 15), at(1, 0), at(10, 0)},
		{"past end on the hour", at(1, 0), at(9, 0), at(1, 0), at(9, 0)},
		{"inside the current hour", at(14, 5), at(14, 20), at(14, 0), at(14, 0)},
		{"all in the future", at(20, 0), at(21, 0), at(14, 0), at(14, 0)},
	} {
		start, until := admin.PIIReportRange(tt.from, tt.to, now)
		if !start.Equal(tt.start) || !until.Equal(tt.until) {
			t.Errorf("%s: %v - %v", tt.name, start, until)
		}
	}
}

// Counts of the running hour are left out of the report and the export, so a
// later export equals the printed page. The statistics keep showing them.
func TestPIIReport_ClosedPeriod(t *testing.T) {
	t.Parallel()
	f, _ := newReportFixture(t, "pii-report-closed", piiGlobalConfig(true))
	// The report clock stands in a past hour, so the running hour cannot
	// change under the test.
	current := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	f.handler.SetPIIReportClock(func() time.Time { return current.Add(25 * time.Minute) })
	for bucket, count := range map[time.Time]int{current: 100, current.Add(-time.Hour): 1} {
		if err := f.database.UpsertPIIUsageHourlyQ(context.Background(), f.database.SQL(), db.PIIUsageRollup{
			OrgID: f.org.ID, ModelName: "public", PIIType: "EMAIL",
			BucketHour: db.FormatTimestamp(bucket), DetectionCount: count,
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	_, body, _ := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
	period := body["period"].(map[string]any)
	if period["to"] != current.Format(time.RFC3339) || body["detections"].(map[string]any)["total"].(float64) != 1 {
		t.Errorf("period %v detections %v", period, body["detections"])
	}
	status, header, raw := f.rawGet(t, f.csvPath(""), f.orgAdmin)
	if status != 200 || strings.Contains(raw, ",100\n") {
		t.Errorf("csv status %d: %s", status, raw)
	}
	wantEnd := "_" + current.Add(-time.Nanosecond).Format(time.DateOnly) + ".csv\""
	if got := header["Content-Disposition"]; len(got) != 1 || !strings.HasSuffix(got[0], wantEnd) {
		t.Errorf("disposition = %v, want end %s", got, wantEnd)
	}
	// An end on midnight is exclusive: the last day in the file is the day
	// before.
	q := "?from=" + url.QueryEscape("2026-03-01T00:00:00Z") + "&to=" + url.QueryEscape("2026-04-01T00:00:00Z")
	_, header, _ = f.rawGet(t, f.csvPath(q), f.orgAdmin)
	if got := header["Content-Disposition"]; !slices.Equal(got, []string{`attachment; filename="pii-detections_2026-03-01_2026-03-31.csv"`}) {
		t.Errorf("disposition = %v", got)
	}
	_, stats, _ := f.call(t, "GET", f.statsPath(""), f.orgAdmin, nil)
	if stats["total"].(float64) != 101 {
		t.Errorf("stats total = %v, the endpoint is unchanged", stats["total"])
	}
}

func TestPIIReport_CSVTeamColumns(t *testing.T) {
	t.Parallel()
	f, _ := newReportFixture(t, "pii-report-csv-team", piiGlobalConfig(true))
	seedPIIStats(t, f)
	if _, err := f.database.DeleteTeam(context.Background(), f.team2.ID); err != nil {
		t.Fatalf("delete team: %v", err)
	}
	_, _, raw := f.rawGet(t, f.csvPath(""), f.orgAdmin)
	records, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(raw, "\uFEFF"))).ReadAll()
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	seen := map[string]string{}
	for _, r := range records[1:] {
		seen[r[1]] = r[2] + "|" + r[3]
	}
	for id, want := range map[string]string{f.team.ID: "Team|false", f.team2.ID: "Team Two|true", "": "|false"} {
		if seen[id] != want {
			t.Errorf("team %q = %q, want %q", id, seen[id], want)
		}
	}
}

func TestPIIReport_ThresholdSourceAndNeverMask(t *testing.T) {
	t.Parallel()
	global := piiGlobalConfig(true)
	global.NER = piipolicy.NER{MinScore: 0.5, CommonWordMinScore: 0.6, ContextRule: true}
	f, _ := newReportFixture(t, "pii-report-setby", global)
	// Raising min_score lifts the common word score with it; the organization
	// set only the former.
	minScore := 0.8
	storeReportPolicy(t, f, db.PIIScopeOrg, "", piipolicy.Policy{
		NeverMask: []string{"Berlin"}, NER: &piipolicy.NERPolicy{MinScore: &minScore},
	})
	policy := reportSection(t, f, "policy")
	ner := policy["ner"].(map[string]any)
	common := ner["common_word_min_score"].(map[string]any)
	if ner["min_score"].(map[string]any)["set_by"] != "org" || common["set_by"] != "global" || common["value"].(float64) != 0.8 {
		t.Errorf("ner = %v", ner)
	}
	if policy["never_mask_active"] != false {
		t.Errorf("never_mask_active without model detection")
	}

	global.ModelDetection = true
	withModel, _ := newReportFixture(t, "pii-report-nevermask", global)
	storeReportPolicy(t, withModel, db.PIIScopeOrg, "", piipolicy.Policy{NeverMask: []string{"Berlin"}})
	if reportSection(t, withModel, "policy")["never_mask_active"] != true {
		t.Errorf("never_mask_active with model detection")
	}

	off := piiGlobalConfig(false)
	off.ModelDetection = true
	disabled, _ := newReportFixture(t, "pii-report-nevermask-off", off)
	storeReportPolicy(t, disabled, db.PIIScopeOrg, "", piipolicy.Policy{NeverMask: []string{"Berlin"}})
	if reportSection(t, disabled, "policy")["never_mask_active"] != false {
		t.Errorf("never_mask_active with anonymization off")
	}
}

func TestPIIReport_DetectorsAndLimits(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name                 string
		checksums, germanIDs bool
		active               []string
	}{
		{"both on", true, true, []string{}},
		{"checksums off", false, true, []string{"card_digit_run"}},
		{"german off", true, false, []string{"tax_id_digit_run"}},
		{"both off", false, false, []string{"card_digit_run", "tax_id_digit_run"}},
	} {
		global := piiGlobalConfig(true)
		global.Rules = piipolicy.Rules{Checksums: tt.checksums, GermanIDs: tt.germanIDs}
		f, p := newReportFixture(t, "pii-report-detectors-"+strings.ReplaceAll(tt.name, " ", "-"), global)
		p.PIIEngine.WithInventory(pii.Inventory{CustomPatterns: 2, WordListPacks: []string{"de-cities"}, CustomWordLists: 3})
		d := reportSection(t, f, "detectors")
		got := []string{}
		for _, v := range d["active_format_only"].([]any) {
			got = append(got, v.(string))
		}
		if !slices.Equal(got, tt.active) {
			t.Errorf("%s: active = %v, want %v", tt.name, got, tt.active)
		}
		if d["custom_patterns_count"].(float64) != 2 || d["custom_word_lists_count"].(float64) != 3 ||
			d["word_list_packs"].([]any)[0] != "de-cities" || len(d["always_on"].([]any)) != 3 {
			t.Errorf("%s: detectors = %v", tt.name, d)
		}

		// The stated format-only detectors are what the rules detector does.
		rules, err := pii.NewRulesDetector(pii.RulesOptions{Checksums: tt.checksums, GermanIDs: tt.germanIDs})
		if err != nil {
			t.Fatalf("rules: %v", err)
		}
		found := func(text, typ string) bool {
			spans, err := rules.Find(text)
			if err != nil {
				t.Fatalf("find: %v", err)
			}
			return slices.ContainsFunc(spans, func(s pii.Span) bool { return s.Type == typ })
		}
		if !found("mail a@example.com", "EMAIL") || !found("call +49 170 1234567", "PHONE") || !found("x DE00000000000000000000 y", "IBAN") {
			t.Errorf("%s: an always on detector is missing", tt.name)
		}
		if got := found("ref 4111111111111112 y", "CREDIT_CARD"); got != slices.Contains(tt.active, "card_digit_run") {
			t.Errorf("%s: card digit run detected = %v", tt.name, got)
		}
		if got := found("ref 12345678901 y", "TAX_ID"); got != slices.Contains(tt.active, "tax_id_digit_run") {
			t.Errorf("%s: tax digit run detected = %v", tt.name, got)
		}

		limits := reportSection(t, f, "limits")
		if limits["counts"] != "best_effort" || limits["targets_basis"] != "configured_targets" ||
			limits["wildcard_names_reroutable"] != true || limits["file_uploads_covered"] != false ||
			limits["mcp_covered"] != false ||
			!slices.Equal(stringsOf(limits["coverage_endpoints"]), proxy.PIICoverageEndpoints()) ||
			!slices.Contains(proxy.PIICoverageEndpoints(), "messages/count_tokens") ||
			limits["private_target_basis"] != "literal_base_url_address" {
			t.Errorf("limits = %v", limits)
		}
	}
}

// An organization that turns a family on keeps the format-only detectors the
// global level has active.
func TestPIIReport_FormatOnlyStaysActiveBelowALevelWithoutTheFamily(t *testing.T) {
	t.Parallel()
	global := piiGlobalConfig(true)
	global.Rules = piipolicy.Rules{}
	f, _ := newReportFixture(t, "pii-report-detectors-inherited", global)
	yes := true
	storeReportPolicy(t, f, db.PIIScopeOrg, "", piipolicy.Policy{
		Rules: &piipolicy.RulesPolicy{Checksums: &yes, GermanIDs: &yes},
	})

	got := stringsOf(reportSection(t, f, "detectors")["active_format_only"])
	if want := []string{"card_digit_run", "tax_id_digit_run"}; !slices.Equal(got, want) {
		t.Errorf("active = %v, want %v", got, want)
	}
}

// While anonymization is off for the organization no detector is active.
func TestPIIReport_NoActiveDetectorWhileOff(t *testing.T) {
	t.Parallel()
	global := piiGlobalConfig(false)
	global.Rules = piipolicy.Rules{}
	f, _ := newReportFixture(t, "pii-report-detectors-off", global)
	d := reportSection(t, f, "detectors")
	if got := d["active_format_only"].([]any); len(got) != 0 {
		t.Errorf("active = %v", got)
	}
}

// capture is an HTTP transport that records the body sent to each host and
// answers for it. Hosts in failing answer 500.
type capture struct {
	mu      sync.Mutex
	bodies  map[string][]string
	failing map[string]bool
}

func (c *capture) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bodies[req.URL.Host] = append(c.bodies[req.URL.Host], string(body))
	status, answer := http.StatusOK, `{"id":"c","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"ok"}}]}`
	if req.URL.Host == "claude.example.com" {
		answer = `{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"model":"c","stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	}
	if c.failing[req.URL.Host] {
		status, answer = http.StatusInternalServerError, `{"error":{"message":"down"}}`
	}
	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(answer)), Request: req,
	}, nil
}

// What the upstream receives for a real request matches what the report says
// about the model.
func TestPIIReport_MatchesWhatTheUpstreamReceives(t *testing.T) {
	t.Parallel()
	f, p := newReportFixture(t, "pii-report-e2e", piiGlobalConfig(true))
	off := false
	public := func(name, host, fallback string) config.ModelConfig {
		return config.ModelConfig{Name: name, Provider: "openai", BaseURL: "https://" + host + "/v1", APIKey: "k", Fallback: fallback}
	}
	filterOff := public("filter-off", "off.example.com", "")
	filterOff.PIIFilter = &off
	reg, err := proxy.NewRegistry([]config.ModelConfig{
		public("protected", "a.example.com", ""),
		{Name: "private", Provider: "vllm", BaseURL: "http://10.0.0.7:8000/v1"},
		filterOff,
		public("partial", "flaky.example.com", "private"),
		public("claude-path", "b.example.com", "claude-second"),
		public("claude-second", "c.example.com", "claude-native"),
		{Name: "claude-native", Provider: "anthropic", BaseURL: "https://claude.example.com", APIKey: "k", PIIFilter: &off},
		{Name: "embed", Provider: "openai", Type: "embedding", BaseURL: "https://embed.example.com/v1", APIKey: "k"},
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	rules, err := pii.NewRulesDetector(pii.RulesOptions{Checksums: true})
	if err != nil {
		t.Fatalf("rules: %v", err)
	}
	p.PIIEngine = pii.NewEngine([]byte("report-e2e-secret-32-bytes-00000"), []pii.Detector{rules})
	upstream := &capture{bodies: map[string][]string{}, failing: map[string]bool{"flaky.example.com": true}}
	p.Registry = reg
	p.HTTPClient = &http.Client{Transport: upstream}
	app := fiber.New()
	app.All("/v1/*", auth.Middleware(f.keyCache, testHMACSecret), p.Handle)

	const email = "jane.doe@example.com"
	send := func(path, body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+f.orgAdmin)
		resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		defer func() {
			if err := resp.Body.Close(); err != nil {
				t.Errorf("close: %v", err)
			}
		}()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: status %d: %s", path, body, resp.StatusCode, raw)
		}
	}
	chat := func(model string) string {
		return `{"model":"` + model + `","messages":[{"role":"user","content":"mail ` + email + `"}]}`
	}
	send("/v1/chat/completions", chat("protected"))
	send("/v1/chat/completions", chat("private"))
	send("/v1/chat/completions", chat("filter-off"))
	send("/v1/embeddings", `{"model":"embed","input":["mail `+email+`"]}`)
	send("/v1/messages", `{"model":"claude-path","max_tokens":5,"messages":[{"role":"user","content":"mail `+email+`"}]}`)

	_, body, _ := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
	models := reportItems(t, body, "models", "name")

	// sawOriginal reports whether the host received the address in clear text.
	sawOriginal := func(host string) bool {
		t.Helper()
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		sent := upstream.bodies[host]
		if len(sent) == 0 {
			t.Fatalf("nothing sent to %s", host)
		}
		return strings.Contains(sent[len(sent)-1], email)
	}
	for _, tt := range []struct {
		model, host, coverage string
		original              bool
	}{
		{"protected", "a.example.com", "all", false},
		{"private", "10.0.0.7:8000", "none", true},
		{"filter-off", "off.example.com", "none", true},
		{"embed", "embed.example.com", "all", false},
		// The native endpoint skips both OpenAI models and reaches the
		// unfiltered Anthropic one, which the chat route alone would not show.
		{"claude-path", "claude.example.com", "partial", true},
	} {
		if got := sawOriginal(tt.host); got != tt.original {
			t.Errorf("%s: upstream saw original = %v, want %v", tt.model, got, tt.original)
		}
		if models[tt.model]["coverage"] != tt.coverage {
			t.Errorf("%s: coverage = %v, want %s", tt.model, models[tt.model]["coverage"], tt.coverage)
		}
		if models[tt.model]["unprotected"] != tt.original {
			t.Errorf("%s: unprotected = %v, upstream saw original = %v", tt.model, models[tt.model]["unprotected"], tt.original)
		}
	}

	// Partial through fallback: the failing public primary receives a
	// pseudonym, the private fallback the original.
	send("/v1/chat/completions", chat("partial"))
	if sawOriginal("flaky.example.com") || !sawOriginal("10.0.0.7:8000") || models["partial"]["coverage"] != "partial" {
		t.Errorf("partial: coverage %v", models["partial"]["coverage"])
	}
}

// e2eSetup is a report fixture whose proxy sends every upstream request to a
// capture and masks with real detectors.
func e2eSetup(t *testing.T, name string, global piipolicy.Global, models []config.ModelConfig) (*piiFixture, *capture, func(token, model string) string) {
	t.Helper()
	f, p := newReportFixture(t, name, global)
	reg, err := proxy.NewRegistry(models)
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	rules, err := pii.NewRulesDetector(pii.RulesOptions{Checksums: true})
	if err != nil {
		t.Fatalf("rules: %v", err)
	}
	upstream := &capture{bodies: map[string][]string{}}
	p.Registry = reg
	p.HTTPClient = &http.Client{Transport: upstream}
	p.PIIEngine = pii.NewEngine([]byte("report-e2e-secret-32-bytes-00000"), []pii.Detector{rules})
	app := fiber.New()
	app.All("/v1/*", auth.Middleware(f.keyCache, testHMACSecret), p.Handle)

	// send posts a chat request and returns the host that received it.
	send := func(token, model string) string {
		t.Helper()
		before := upstream.counts()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
			`{"model":"`+model+`","messages":[{"role":"user","content":"mail `+e2eEmail+`"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		defer func() {
			if err := resp.Body.Close(); err != nil {
				t.Errorf("close: %v", err)
			}
		}()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", model, resp.StatusCode)
		}
		for host, n := range upstream.counts() {
			if n > before[host] {
				return host
			}
		}
		t.Fatalf("%s: nothing sent upstream", model)
		return ""
	}
	return f, upstream, send
}

const e2eEmail = "jane.doe@example.com"

// counts returns the number of bodies received per host.
func (c *capture) counts() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int, len(c.bodies))
	for host, bodies := range c.bodies {
		out[host] = len(bodies)
	}
	return out
}

// original reports whether the last body sent to host held the address in
// clear text.
func (c *capture) original(host string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	sent := c.bodies[host]
	return len(sent) > 0 && strings.Contains(sent[len(sent)-1], e2eEmail)
}

// A pii_filter set on a deployment splits the targets of one model.
func TestPIIReport_DeploymentOverrideMatchesUpstream(t *testing.T) {
	t.Parallel()
	on, off := true, false
	f, upstream, send := e2eSetup(t, "pii-report-e2e-split", piiGlobalConfig(true), []config.ModelConfig{{
		Name: "split", Provider: "openai", Strategy: "round-robin", Deployments: []config.DeploymentConfig{
			{Name: "masked", Provider: "openai", BaseURL: "https://masked.example.com/v1", APIKey: "k"},
			{Name: "open", Provider: "openai", BaseURL: "https://open.example.com/v1", APIKey: "k", PIIFilter: &off},
			{Name: "local", Provider: "vllm", BaseURL: "http://10.0.0.9:8000/v1", PIIFilter: &on},
		},
	}})
	want := map[string]bool{"masked.example.com": false, "open.example.com": true, "10.0.0.9:8000": false}
	seen := map[string]bool{}
	for range 6 {
		host := send(f.orgAdmin, "split")
		seen[host] = true
		if got := upstream.original(host); got != want[host] {
			t.Errorf("%s received original = %v, want %v", host, got, want[host])
		}
	}
	if len(seen) != 3 {
		t.Fatalf("hosts reached = %v", seen)
	}
	m := reportSection(t, f, "models")["items"].([]any)[0].(map[string]any)
	if m["coverage"] != "partial" || m["targets"].(float64) != 3 || m["unprotected_targets"].(float64) != 1 ||
		m["unprotected_external_targets"].(float64) != 1 || m["unprotected_private_targets"].(float64) != 0 {
		t.Errorf("split = %v", m)
	}
}

// A team policy shows in the report and in the upstream body once the proxy
// has reloaded it, and neither changes while the reload fails.
func TestPIIReport_TeamPolicyFollowsReload(t *testing.T) {
	t.Parallel()
	f, upstream, send := e2eSetup(t, "pii-report-e2e-team", piiGlobalConfig(false), []config.ModelConfig{
		{Name: "public", Provider: "openai", BaseURL: "https://a.example.com/v1", APIKey: "k"},
	})
	teamKey := addTestKeyInfo(t, f.keyCache, auth.KeyInfo{
		ID: "team-key", KeyType: keygen.KeyTypeTeam, Role: auth.RoleMember, OrgID: f.org.ID, TeamID: f.team.ID,
	})
	check := func(step string, masked, match bool) {
		t.Helper()
		host := send(teamKey, "public")
		if got := !upstream.original(host); got != masked {
			t.Errorf("%s: upstream masked = %v, want %v", step, got, masked)
		}
		_, body, _ := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
		team := reportItems(t, body, "teams", "team_id")[f.team.ID]
		if (team != nil && team["enables_pii"] == true) != masked || body["stored_policies_match"] != match {
			t.Errorf("%s: team = %v match = %v", step, team, body["stored_policies_match"])
		}
	}
	failReload := func() {
		t.Helper()
		err := f.cache.Reload(context.Background(), func(context.Context) (piipolicy.Snapshot, error) {
			return piipolicy.Snapshot{}, errors.New("database away")
		})
		if err == nil {
			t.Fatal("reload did not fail")
		}
	}

	on := true
	if _, err := f.database.PutPIIPolicy(context.Background(), piiTestKey, db.PutPIIPolicyParams{
		Scope: db.PIIScopeTeam, OrgID: f.org.ID, TeamID: f.team.ID, Policy: piipolicy.Policy{Enabled: &on},
	}); err != nil {
		t.Fatalf("put: %v", err)
	}
	failReload()
	check("enabled, not reloaded", false, false)
	reloadReportPolicies(t, f)
	check("enabled", true, true)

	if err := f.database.DeleteTeamPIIPolicy(context.Background(), f.team.ID, nil); err != nil {
		t.Fatalf("delete: %v", err)
	}
	failReload()
	check("removed, not reloaded", true, false)
	reloadReportPolicies(t, f)
	check("removed", false, true)
}

// An organization allowlist with only a broad wildcard grants the ids of a
// narrower entry, so the report must list that entry.
func TestPIIReport_NarrowerWildcardIsListed(t *testing.T) {
	t.Parallel()
	off := false
	f, upstream, send := e2eSetup(t, "pii-report-narrow-e2e", piiGlobalConfig(true), []config.ModelConfig{
		{Name: "vendor-*", Provider: "openai", BaseURL: "https://broad.example.com/v1", APIKey: "k", Match: config.MatchPrefix},
		{Name: "vendor-raw-*", Provider: "openai", BaseURL: "https://raw.example.com/v1", APIKey: "k", Match: config.MatchPrefix, PIIFilter: &off},
		{Name: "other-*", Provider: "openai", BaseURL: "https://other.example.com/v1", APIKey: "k", Match: config.MatchPrefix},
	})
	proxyHandler, ok := f.handler.PIIReportSource.(*proxy.ProxyHandler)
	if !ok {
		t.Fatalf("report source is %T", f.handler.PIIReportSource)
	}
	proxyHandler.AccessCache.SetPatternResolver(proxyHandler.Registry.IsPatternEntry)
	proxyHandler.AccessCache.Load(map[string][]string{f.org.ID: {"vendor-*"}}, nil, nil)

	host := send(f.orgAdmin, "vendor-raw-1")
	if host != "raw.example.com" || !upstream.original(host) {
		t.Fatalf("request reached %s", host)
	}
	models := reportSection(t, f, "models")
	byName := map[string]map[string]any{}
	for _, e := range models["items"].([]any) {
		m := e.(map[string]any)
		byName[m["name"].(string)] = m
	}
	raw := byName["vendor-raw-*"]
	if raw == nil || raw["coverage"] != "none" || raw["unprotected"] != true {
		t.Errorf("narrower entry = %v", raw)
	}
	if byName["vendor-*"] == nil || byName["other-*"] != nil || models["unprotected_external"].(float64) != 1 {
		t.Errorf("models = %v", byName)
	}
}

// A stored policy that cannot be read does not take the report away; other
// database errors do.
func TestPIIReport_UnreadableStoredPolicy(t *testing.T) {
	t.Parallel()
	f, _ := newReportFixture(t, "pii-report-unreadable", piiGlobalConfig(false))
	on := true
	storeReportPolicy(t, f, db.PIIScopeOrg, "", piipolicy.Policy{
		Enabled: &on, AlwaysMask: []piipolicy.Term{{Term: reportOrgTerm, Type: piipolicy.TypeOrg}},
	})
	if _, err := f.database.SQL().ExecContext(context.Background(), "UPDATE pii_policies SET terms_encrypted = 'garbage'"); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	status, body, raw := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil)
	if status != 200 {
		t.Fatalf("status = %d: %s", status, raw)
	}
	policy := body["policy"].(map[string]any)
	if body["stored_policies_match"] != false || policy["enabled"].(map[string]any)["value"] != true ||
		policy["always_mask_count"].(float64) != 1 {
		t.Errorf("report = %s", raw)
	}

	if _, err := f.database.SQL().ExecContext(context.Background(), "DROP TABLE pii_policies"); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if status, _, raw := f.call(t, "GET", f.reportPath(""), f.orgAdmin, nil); status != 500 {
		t.Errorf("status = %d, want 500: %s", status, raw)
	}
}

// Whatever period a report returns is accepted again by both formats.
func TestPIIReport_PeriodRoundTrips(t *testing.T) {
	t.Parallel()
	f, _ := newReportFixture(t, "pii-report-roundtrip", piiGlobalConfig(true))
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -500).Truncate(time.Hour).Add(30 * time.Minute)
	query := func(from, to time.Time) string {
		return "?from=" + url.QueryEscape(from.Format(time.RFC3339)) + "&to=" + url.QueryEscape(to.Format(time.RFC3339))
	}
	for name, tt := range map[string]struct {
		from, to time.Time
		want     int
	}{
		// Exactly 400 days as requested, an hour more once rounded.
		"400 days inside hours": {old, old.AddDate(0, 0, 400), 400},
		"400 whole days":        {old.Truncate(time.Hour), old.Truncate(time.Hour).AddDate(0, 0, 400), 200},
		"the current hour":      {now, now, 200},
		"a future end":          {now.AddDate(0, 0, -399), now.AddDate(0, 0, 30), 200},
	} {
		status, body, raw := f.call(t, "GET", f.reportPath(query(tt.from, tt.to)), f.orgAdmin, nil)
		if status != tt.want {
			t.Errorf("%s: status = %d, want %d: %s", name, status, tt.want, raw)
			continue
		}
		if status != 200 {
			continue
		}
		period := body["period"].(map[string]any)
		again := "?from=" + url.QueryEscape(period["from"].(string)) + "&to=" + url.QueryEscape(period["to"].(string))
		for _, path := range []string{f.reportPath(again), f.csvPath(again)} {
			if status, _, raw := f.rawGet(t, path, f.orgAdmin); status != 200 {
				t.Errorf("%s again: status = %d: %s", name, status, raw)
			}
		}
	}
}

// What the report source hands out cannot carry a term.
func TestPIIReport_EnforcementHoldsNoTerms(t *testing.T) {
	t.Parallel()
	global := piiGlobalConfig(true)
	global.NeverMask = []string{"Globalterm"}
	f, p := newReportFixture(t, "pii-report-noterms", global)
	storeReportPolicy(t, f, db.PIIScopeOrg, "", piipolicy.Policy{
		AlwaysMask: []piipolicy.Term{{Term: reportOrgTerm, Type: piipolicy.TypeOrg}},
		NeverMask:  []string{reportNeverTerm},
	})
	storeReportPolicy(t, f, db.PIIScopeTeam, f.team.ID, piipolicy.Policy{
		AlwaysMask: []piipolicy.Term{{Term: reportTeamTerm, Type: piipolicy.TypeCustom}},
	})
	enforced, ok := p.PIIEnforcement(f.org.ID)
	if !ok || enforced.Org == nil || len(enforced.Teams) != 1 || enforced.OrgEffective.AlwaysMaskCount != 1 {
		t.Fatalf("enforcement = %+v", enforced)
	}
	raw, err := json.Marshal(enforced)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	printed := fmt.Sprintf("%+v", enforced)
	for _, term := range []string{reportOrgTerm, reportTeamTerm, reportNeverTerm, "Globalterm"} {
		if strings.Contains(string(raw), term) || strings.Contains(printed, term) {
			t.Errorf("enforcement carries %q", term)
		}
	}
}

// stringsOf turns a decoded JSON array into strings.
func stringsOf(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, e := range list {
		s, _ := e.(string)
		out = append(out, s)
	}
	return out
}

// An organization alias redirects a granted name, but a team alias still leads
// to it. The entry serving it must not disappear from the report.
func TestPIIReport_AliasNeverHidesAnEntry(t *testing.T) {
	t.Parallel()
	off := false
	f, upstream, send := e2eSetup(t, "pii-report-alias", piiGlobalConfig(true), []config.ModelConfig{
		{Name: "safe", Provider: "openai", BaseURL: "https://safe.example.com/v1", APIKey: "k"},
		{Name: "vendor-raw-*", Provider: "openai", BaseURL: "https://raw.example.com/v1", APIKey: "k", Match: config.MatchPrefix, PIIFilter: &off},
	})
	p, ok := f.handler.PIIReportSource.(*proxy.ProxyHandler)
	if !ok {
		t.Fatalf("report source is %T", f.handler.PIIReportSource)
	}
	p.AccessCache.SetPatternResolver(p.Registry.IsPatternEntry)
	p.AccessCache.Load(map[string][]string{f.org.ID: {"vendor-raw-1", "safe"}}, nil, nil)
	p.AliasCache = proxy.NewAliasCache()
	p.AliasCache.Load(
		map[string]map[string]string{f.org.ID: {"vendor-raw-1": "safe"}},
		map[string]map[string]string{f.team.ID: {"raw": "vendor-raw-1"}},
	)
	teamKey := addTestKeyInfo(t, f.keyCache, auth.KeyInfo{
		ID: "alias-team-key", KeyType: keygen.KeyTypeTeam, Role: auth.RoleMember, OrgID: f.org.ID, TeamID: f.team.ID,
	})

	if host := send(teamKey, "raw"); host != "raw.example.com" || !upstream.original(host) {
		t.Fatalf("request reached %s", host)
	}
	m := reportItems(t, map[string]any{"models": reportSection(t, f, "models")}, "models", "name")["vendor-raw-1"]
	if m == nil || m["coverage"] != "none" || m["unprotected"] != true || m["unprotected_external_targets"].(float64) != 1 {
		t.Errorf("entry = %v", m)
	}
}
