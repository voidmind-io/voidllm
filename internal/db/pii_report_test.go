// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package db

import (
	"context"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

func TestPIIUsageReportAndRows(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Acme", Slug: "acme-report"})
		live, err := d.CreateTeam(ctx, CreateTeamParams{OrgID: org.ID, Name: "Live", Slug: "live"})
		if err != nil {
			t.Fatalf("create team: %v", err)
		}
		gone, err := d.CreateTeam(ctx, CreateTeamParams{OrgID: org.ID, Name: "Gone", Slug: "gone"})
		if err != nil {
			t.Fatalf("create team: %v", err)
		}
		now := time.Now().UTC().Truncate(time.Hour)
		hour := func(back int) string { return FormatTimestamp(now.Add(-time.Duration(back) * time.Hour)) }
		for _, r := range []PIIUsageRollup{
			{OrgID: org.ID, TeamID: live.ID, ModelName: "m1", PIIType: "EMAIL", BucketHour: hour(1), DetectionCount: 2},
			{OrgID: org.ID, TeamID: live.ID, ModelName: "m1", PIIType: "EMAIL", BucketHour: hour(2), DetectionCount: 3},
			{OrgID: org.ID, TeamID: gone.ID, ModelName: "m2", PIIType: "IBAN", BucketHour: hour(50), DetectionCount: 7},
			{OrgID: org.ID, TeamID: "", ModelName: "m1", PIIType: "NAME", BucketHour: hour(1), DetectionCount: 1},
			{OrgID: "another-org", TeamID: "", ModelName: "m1", PIIType: "NAME", BucketHour: hour(1), DetectionCount: 100},
		} {
			if err := d.UpsertPIIUsageHourlyQ(ctx, d.SQL(), r); err != nil {
				t.Fatalf("seed: %v", err)
			}
		}
		if _, err := d.DeleteTeam(ctx, gone.ID); err != nil {
			t.Fatalf("delete team: %v", err)
		}
		f := PIIUsageFilter{OrgID: org.ID, From: now.AddDate(0, 0, -7), To: now}

		sum, err := d.PIIUsageReport(ctx, f, 10)
		if err != nil {
			t.Fatalf("report: %v", err)
		}
		if len(sum.Types) != 3 || sum.Types[0] != (PIIUsageTotal{Key: "IBAN", Count: 7}) {
			t.Errorf("types = %+v", sum.Types)
		}
		wantTeams := []PIIUsageTeam{
			{TeamID: gone.ID, Name: "Gone", Deleted: true, Count: 7},
			{TeamID: live.ID, Name: "Live", Count: 5},
			{Count: 1},
		}
		if len(sum.Teams) != 3 || sum.Teams[0] != wantTeams[0] || sum.Teams[1] != wantTeams[1] || sum.Teams[2] != wantTeams[2] {
			t.Errorf("teams = %+v", sum.Teams)
		}
		if len(sum.Models) != 2 || sum.Models[0].Count != 7 || sum.Models[1].Count != 6 {
			t.Errorf("models = %+v", sum.Models)
		}

		if sum.TeamsTruncated || sum.ModelsTruncated {
			t.Errorf("truncated without need: %+v", sum)
		}
		limited, err := d.PIIUsageReport(ctx, f, 1)
		if err != nil {
			t.Fatalf("limited report: %v", err)
		}
		if len(limited.Teams) != 1 || len(limited.Models) != 1 || !limited.TeamsTruncated || !limited.ModelsTruncated || len(limited.Types) != 3 {
			t.Errorf("limited = %+v", limited)
		}
		labels, err := d.TeamLabels(ctx, org.ID)
		if err != nil {
			t.Fatalf("labels: %v", err)
		}
		if labels[live.ID] != (TeamLabel{Name: "Live"}) || labels[gone.ID] != (TeamLabel{Name: "Gone", Deleted: true}) {
			t.Errorf("labels = %+v", labels)
		}

		rows, truncated, err := d.PIIUsageRows(ctx, f, 100)
		if err != nil || truncated {
			t.Fatalf("rows: %v truncated %v", err, truncated)
		}
		var total int64
		for i, r := range rows {
			total += r.Count
			if i > 0 && r.Day < rows[i-1].Day {
				t.Errorf("rows not ordered by day: %+v", rows)
			}
		}
		if total != 13 || rows[0].TeamName != "Gone" || !rows[0].TeamDeleted || rows[len(rows)-1].TeamDeleted || rows[0].Model != "m2" || rows[0].Day != now.Add(-50*time.Hour).Format(time.DateOnly) {
			t.Errorf("rows = %+v", rows)
		}
		cut, truncated, err := d.PIIUsageRows(ctx, f, 1)
		if err != nil || !truncated || len(cut) != 1 {
			t.Errorf("limit: %v truncated %v rows %d", err, truncated, len(cut))
		}
	})
}

func TestListOrgPIIPolicies(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := make([]byte, 32)
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Acme", Slug: "acme-list"})
		on := true
		put := func(scope, teamID string, p piipolicy.Policy) {
			t.Helper()
			if _, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: scope, OrgID: org.ID, TeamID: teamID, Policy: p}); err != nil {
				t.Fatalf("put: %v", err)
			}
		}
		empty, err := d.ListOrgPIIPolicies(ctx, key, org.ID)
		if err != nil || empty.Org != nil || len(empty.Teams) != 0 {
			t.Fatalf("empty = %+v, %v", empty, err)
		}
		put(PIIScopeOrg, "", piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: "Secret", Type: piipolicy.TypeCustom}}})
		var deletedID string
		var kept []string
		for _, name := range []string{"Beta", "Alpha", "Deleted"} {
			team, err := d.CreateTeam(ctx, CreateTeamParams{OrgID: org.ID, Name: name, Slug: "list-" + name})
			if err != nil {
				t.Fatalf("create team: %v", err)
			}
			put(PIIScopeTeam, team.ID, piipolicy.Policy{Enabled: &on})
			deletedID = team.ID
			if name != "Deleted" {
				kept = append(kept, team.ID)
			}
		}
		if _, err := d.DeleteTeam(ctx, deletedID); err != nil {
			t.Fatalf("delete team: %v", err)
		}
		got, err := d.ListOrgPIIPolicies(ctx, key, org.ID)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if got.Org == nil || len(got.Org.Policy.AlwaysMask) != 1 {
			t.Errorf("org = %+v", got.Org)
		}
		if len(got.Teams) != 2 || got.Teams[kept[0]] == nil || got.Teams[kept[1]] == nil {
			t.Errorf("teams = %+v", got.Teams)
		}
		wrong, err := d.ListOrgPIIPolicies(ctx, []byte("wrong-key-wrong-key-wrong-key-32"), org.ID)
		if err != nil || wrong.Org == nil || !wrong.Org.Unreadable || len(wrong.Org.Policy.AlwaysMask) != 0 {
			t.Errorf("wrong key: org = %+v, err = %v, want an unreadable row", wrong.Org, err)
		}
	})
}
