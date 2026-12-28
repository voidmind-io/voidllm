// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/db"
)

// seedPIIStats writes detection counts for the fixture: two teams of the org,
// two models, two days, plus a row of another org that must never show up.
func seedPIIStats(t *testing.T, f *piiFixture) (now time.Time) {
	t.Helper()
	now = time.Now().UTC().Truncate(time.Hour)
	day1 := db.FormatTimestamp(now.Add(-48 * time.Hour))
	day2 := db.FormatTimestamp(now.Add(-time.Hour))
	rows := []db.PIIUsageRollup{
		{OrgID: f.org.ID, TeamID: f.team.ID, ModelName: "m1", PIIType: "EMAIL", BucketHour: day1, DetectionCount: 5},
		{OrgID: f.org.ID, TeamID: f.team.ID, ModelName: "m1", PIIType: "EMAIL", BucketHour: day2, DetectionCount: 2},
		{OrgID: f.org.ID, TeamID: f.team.ID, ModelName: "m2", PIIType: "IBAN", BucketHour: day2, DetectionCount: 1},
		{OrgID: f.org.ID, TeamID: f.team2.ID, ModelName: "m1", PIIType: "NAME", BucketHour: day2, DetectionCount: 4},
		{OrgID: f.org.ID, TeamID: "", ModelName: "m1", PIIType: "EMAIL", BucketHour: day2, DetectionCount: 3},
		{OrgID: f.other.ID, TeamID: "", ModelName: "m1", PIIType: "EMAIL", BucketHour: day2, DetectionCount: 100},
	}
	for _, r := range rows {
		if err := f.database.UpsertPIIUsageHourlyQ(context.Background(), f.database.SQL(), r); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	return now
}

func (f *piiFixture) statsPath(query string) string {
	return "/api/v1/orgs/" + f.org.ID + "/pii/stats" + query
}

func (f *piiFixture) teamStatsPath(team *db.Team, query string) string {
	return "/api/v1/teams/" + team.ID + "/pii/stats" + query
}

func statsTotals(t *testing.T, body map[string]any) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	list, _ := body["totals"].([]any)
	for _, e := range list {
		m, _ := e.(map[string]any)
		key, _ := m["key"].(string)
		n, _ := m["count"].(float64)
		out[key] = n
	}
	return out
}

func TestPIIStats_OrgTotalsAndSeries(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-stats-org", true, false)
	seedPIIStats(t, f)

	status, body, raw := f.call(t, "GET", f.statsPath(""), f.orgAdmin, nil)
	if status != 200 {
		t.Fatalf("status = %d: %s", status, raw)
	}
	got := statsTotals(t, body)
	if got["EMAIL"] != 10 || got["IBAN"] != 1 || got["NAME"] != 4 || len(got) != 3 {
		t.Errorf("totals by type = %v", got)
	}
	if body["total"].(float64) != 15 {
		t.Errorf("total = %v, want 15", body["total"])
	}
	daily, _ := body["daily"].([]any)
	if len(daily) != 4 {
		t.Errorf("daily series has %d entries, want 4: %s", len(daily), raw)
	}

	_, byTeam, _ := f.call(t, "GET", f.statsPath("?group_by=team"), f.orgAdmin, nil)
	teams := statsTotals(t, byTeam)
	if teams[f.team.ID] != 8 || teams[f.team2.ID] != 4 || teams[""] != 3 {
		t.Errorf("totals by team = %v", teams)
	}
	_, byModel, _ := f.call(t, "GET", f.statsPath("?group_by=model"), f.sysAdmin, nil)
	models := statsTotals(t, byModel)
	if models["m1"] != 14 || models["m2"] != 1 {
		t.Errorf("totals by model = %v", models)
	}
}

func TestPIIStats_Range(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-stats-range", true, false)
	now := seedPIIStats(t, f)

	q := url.Values{"from": {now.Add(-3 * time.Hour).Format(time.RFC3339)}, "to": {now.Format(time.RFC3339)}}
	_, body, _ := f.call(t, "GET", f.statsPath("?"+q.Encode()), f.orgAdmin, nil)
	if got := statsTotals(t, body); got["EMAIL"] != 5 {
		t.Errorf("range totals = %v, want EMAIL 5 (the 48h old bucket is out)", got)
	}
}

func TestPIIStats_Validation(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-stats-validation", true, false)
	now := time.Now().UTC()
	tests := []struct {
		name, query string
	}{
		{"bad from", "?from=yesterday"},
		{"date only", "?from=2026-01-01"},
		{"bad to", "?to=now"},
		{"from after to", "?from=" + url.QueryEscape(now.Format(time.RFC3339)) + "&to=" + url.QueryEscape(now.Add(-time.Hour).Format(time.RFC3339))},
		{"range over 400 days", "?from=" + url.QueryEscape(now.AddDate(0, 0, -401).Format(time.RFC3339)) + "&to=" + url.QueryEscape(now.Format(time.RFC3339))},
		{"unknown group", "?group_by=key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if status, _, raw := f.call(t, "GET", f.statsPath(tt.query), f.orgAdmin, nil); status != 400 {
				t.Errorf("status = %d, want 400: %s", status, raw)
			}
		})
	}
	okRange := "?from=" + url.QueryEscape(now.AddDate(0, 0, -400).Format(time.RFC3339)) + "&to=" + url.QueryEscape(now.Format(time.RFC3339))
	if status, _, raw := f.call(t, "GET", f.statsPath(okRange), f.orgAdmin, nil); status != 200 {
		t.Errorf("400 day range: status = %d: %s", status, raw)
	}
}

func TestPIIStats_OrgRBACAndLicense(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-stats-rbac", true, false)
	tests := []struct {
		name  string
		token string
		want  int
	}{
		{"org admin", f.orgAdmin, 200},
		{"system admin", f.sysAdmin, 200},
		{"team admin", f.teamAdmin, 403},
		{"member", f.member, 403},
		{"other org admin", f.foreignAdmin, 403},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if status, _, raw := f.call(t, "GET", f.statsPath(""), tt.token, nil); status != tt.want {
				t.Errorf("status = %d, want %d: %s", status, tt.want, raw)
			}
		})
	}

	free := newPIIFixture(t, "pii-stats-free", false, false)
	status, body, raw := free.call(t, "GET", free.statsPath(""), free.orgAdmin, nil)
	if status != 403 || piiErrorCode(body) != "feature_unavailable" {
		t.Errorf("unlicensed: status = %d code = %q: %s", status, piiErrorCode(body), raw)
	}
	status, body, _ = free.call(t, "GET", free.teamStatsPath(free.team, ""), free.teamAdmin, nil)
	if status != 403 || piiErrorCode(body) != "feature_unavailable" {
		t.Errorf("unlicensed team: status = %d code = %q", status, piiErrorCode(body))
	}
}

func TestPIIStats_Team(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-stats-team", true, false)
	seedPIIStats(t, f)

	status, body, raw := f.call(t, "GET", f.teamStatsPath(f.team, ""), f.teamAdmin, nil)
	if status != 200 {
		t.Fatalf("status = %d: %s", status, raw)
	}
	if got := statsTotals(t, body); got["EMAIL"] != 7 || got["IBAN"] != 1 || len(got) != 2 {
		t.Errorf("team totals = %v, want only this team's counts", got)
	}
	_, byModel, _ := f.call(t, "GET", f.teamStatsPath(f.team, "?group_by=model"), f.orgAdmin, nil)
	if got := statsTotals(t, byModel); got["m1"] != 7 || got["m2"] != 1 {
		t.Errorf("team totals by model = %v", got)
	}
	if status, _, raw := f.call(t, "GET", f.teamStatsPath(f.team, "?group_by=team"), f.teamAdmin, nil); status != 400 {
		t.Errorf("group_by=team: status = %d, want 400: %s", status, raw)
	}

	tests := []struct {
		name  string
		token string
		team  *db.Team
		want  int
	}{
		{"org admin", f.orgAdmin, f.team, 200},
		{"system admin", f.sysAdmin, f.team, 200},
		{"member", f.member, f.team, 403},
		{"team admin of another team", f.teamAdminElse, f.team, 404},
		{"other org admin", f.foreignAdmin, f.team, 404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if status, _, raw := f.call(t, "GET", f.teamStatsPath(tt.team, ""), tt.token, nil); status != tt.want {
				t.Errorf("status = %d, want %d: %s", status, tt.want, raw)
			}
		})
	}
	if _, _, raw := f.call(t, "GET", f.teamStatsPath(f.team, ""), f.teamAdmin, nil); strings.Contains(raw, f.other.ID) {
		t.Error("response mentions another org")
	}
}

func TestPIIStats_DeletedTeamIs404(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-stats-deleted-team", true, false)
	seedPIIStats(t, f)
	if _, err := f.database.DeleteTeam(context.Background(), f.team.ID); err != nil {
		t.Fatalf("DeleteTeam: %v", err)
	}
	for name, token := range map[string]string{"team admin": f.teamAdmin, "org admin": f.orgAdmin} {
		if status, _, raw := f.call(t, "GET", f.teamStatsPath(f.team, ""), token, nil); status != 404 {
			t.Errorf("%s: status = %d, want 404: %s", name, status, raw)
		}
	}
}

// TestPIIStats_TotalMatchesDaily checks the totals and the daily series come
// from one consistent read.
func TestPIIStats_TotalMatchesDaily(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "pii-stats-consistent", true, false)
	seedPIIStats(t, f)
	_, body, raw := f.call(t, "GET", f.statsPath("?group_by=model"), f.orgAdmin, nil)
	var sum float64
	daily, _ := body["daily"].([]any)
	for _, e := range daily {
		m, _ := e.(map[string]any)
		n, _ := m["count"].(float64)
		sum += n
	}
	if total, _ := body["total"].(float64); total != sum || total == 0 {
		t.Errorf("total = %v, daily sum = %v: %s", total, sum, raw)
	}
}
