package admin_test

import (
	"context"
	"encoding/csv"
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
	f := newPIIFixture(t, "pii-report-cut", true, false)
	coverage := make([]proxy.PIIModelCoverage, 0, 600)
	for i := range 597 {
		coverage = append(coverage, proxy.PIIModelCoverage{
			Name: fmt.Sprintf("a%04d", i), Coverage: "all", Reason: "ok", Targets: 1,
		})
	}
	coverage = append(coverage,
		proxy.PIIModelCoverage{Name: "z-unreachable", Coverage: "not_reachable", Reason: "no_target"},
		proxy.PIIModelCoverage{Name: "z-private", Coverage: "none", Reason: "model_private", Targets: 1, PrivateTargets: 1, UnfilteredTargets: 1, UnfilteredPrivate: 1},
		proxy.PIIModelCoverage{Name: "z-external", Coverage: "none", Reason: "pii_filter_off", Targets: 1, UnfilteredTargets: 1},
	)
	on, off := true, false
	org := &piipolicy.Layer{Policy: piipolicy.Policy{Enabled: &on}, Version: 1}
	global := piiGlobalConfig(false)
	teams := map[string]piipolicy.Layer{}
	for i := range 600 {
		teams[fmt.Sprintf("team-%04d", i)] = piipolicy.Layer{Policy: piipolicy.Policy{Enabled: &off}, Version: 1}
	}
	f.handler.PIIReportSource = fakeReportSource{
		enforced: proxy.PIIEnforcement{Global: global, Org: org, Teams: teams},
		coverage: coverage,
	}
	// With the organization on, the on/off state applies to the coverage as is.
	models := reportSection(t, f, "models")
	items := models["items"].([]any)
	var head []string
	for _, e := range items[:3] {
		head = append(head, e.(map[string]any)["name"].(string))
	}
	if !slices.Equal(head, []string{"z-external", "z-private", "z-unreachable"}) || len(items) != 500 || models["truncated"] != true {
		t.Errorf("models head = %v, %d items", head, len(items))
	}
	if models["total"].(float64) != 600 || models["unprotected_external"].(float64) != 1 ||
		models["unprotected_private_only"].(float64) != 1 || models["not_reachable"].(float64) != 1 {
		t.Errorf("models summary = %v %v %v %v", models["total"], models["unprotected_external"], models["unprotected_private_only"], models["not_reachable"])
	}

	// The organization off: only the last team, by id, turns PII on.
	teams["team-9999"] = piipolicy.Layer{Policy: piipolicy.Policy{Enabled: &on}, Version: 1}
	f.handler.PIIReportSource = fakeReportSource{
		enforced: proxy.PIIEnforcement{Global: global, Teams: teams},
	}
	section := reportSection(t, f, "teams")
	list := section["items"].([]any)
	if list[0].(map[string]any)["team_id"] != "team-9999" || len(list) != 500 || section["truncated"] != true ||
		section["total"].(float64) != 601 || section["enabling_pii"].(float64) != 1 {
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
	current := time.Now().UTC().Truncate(time.Hour)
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
	if err := f.database.DeleteTeam(context.Background(), f.team2.ID); err != nil {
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
		{"german off", true, false, []string{}},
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
			limits["token_id_input_filtered"] != false || limits["mcp_covered"] != false ||
			len(limits["coverage_endpoints"].([]any)) != 9 {
			t.Errorf("limits = %v", limits)
		}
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
		resp, err := app.Test(req, fiber.TestConfig{Timeout: 20 * time.Second})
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
