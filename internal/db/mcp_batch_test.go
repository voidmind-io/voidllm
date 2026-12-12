package db

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// TestCheckMCPAccessBatch_MatchesPerServer proves the batched access check
// returns exactly what CheckMCPAccess returns for every server, across the
// closed org level and the open team and key levels, on every dialect.
func TestCheckMCPAccessBatch_MatchesPerServer(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Batch Org", Slug: "batch-org"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Batch Team", Slug: "batch-team"})
		user := mustCreateUser(t, d, CreateUserParams{Email: "batch@example.com", DisplayName: "Batch"})
		key := mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))

		var ids []string
		for i := range 5 {
			ids = append(ids, mustCreateMCPServer(t, d, defaultMCPParams(fmt.Sprintf("batch-%d", i))).ID)
		}
		unknown := "00000000-0000-0000-0000-000000000000"
		all := append(slices.Clone(ids), unknown)

		cases := []struct {
			name           string
			org, team, key []string
		}{
			{"org closed", nil, nil, nil},
			{"org subset, open team and key", ids[:3], nil, nil},
			{"team restricts", ids[:4], ids[1:3], nil},
			{"key restricts", ids[:4], nil, ids[2:4]},
			{"team and key restrict", ids, ids[:4], ids[2:]},
			{"team lists server outside org", ids[:2], ids[2:], nil},
		}
		for _, tc := range cases {
			mustSetOrgMCPAccess(t, d, org.ID, tc.org)
			mustSetTeamMCPAccess(t, d, team.ID, tc.team)
			mustSetKeyMCPAccess(t, d, key.ID, tc.key)

			for _, teamID := range []string{team.ID, ""} {
				got, err := d.CheckMCPAccessBatch(ctx, org.ID, teamID, key.ID, all)
				if err != nil {
					t.Fatalf("%s: CheckMCPAccessBatch() error = %v", tc.name, err)
				}
				for _, id := range all {
					want, err := d.CheckMCPAccess(ctx, org.ID, teamID, key.ID, id)
					if err != nil {
						t.Fatalf("%s: CheckMCPAccess() error = %v", tc.name, err)
					}
					if got[id] != want {
						t.Errorf("%s (team=%q) server %s: batch = %v, per-server = %v", tc.name, teamID, id, got[id], want)
					}
				}
				if len(got) != len(all) {
					t.Errorf("%s: result has %d entries, want %d", tc.name, len(got), len(all))
				}
			}
		}

		empty, err := d.CheckMCPAccessBatch(ctx, org.ID, team.ID, key.ID, nil)
		if err != nil || len(empty) != 0 {
			t.Errorf("empty input = %v, %v, want empty map and nil error", empty, err)
		}
	})
}

// TestListBlockedToolNamesBatch_MatchesPerServer proves the batched blocklist
// read equals ListBlockedToolNames per server, including servers without
// entries and an ID list larger than one IN chunk.
func TestListBlockedToolNamesBatch_MatchesPerServer(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		var ids []string
		for i := range 4 {
			sv := mustCreateMCPServer(t, d, defaultMCPParams(fmt.Sprintf("blk-%d", i)))
			ids = append(ids, sv.ID)
		}
		mustCreateBlocklistEntry(t, d, ids[0], "write_file", "", "")
		mustCreateBlocklistEntry(t, d, ids[0], "exec_shell", "", "")
		mustCreateBlocklistEntry(t, d, ids[2], "delete_record", "", "")

		// Pad past one chunk so chunking is exercised.
		query := slices.Clone(ids)
		for i := range inListChunkSize + 20 {
			query = append(query, fmt.Sprintf("padding-%d", i))
		}

		got, err := d.ListBlockedToolNamesBatch(ctx, query)
		if err != nil {
			t.Fatalf("ListBlockedToolNamesBatch() error = %v", err)
		}
		for _, id := range ids {
			want, err := d.ListBlockedToolNames(ctx, id)
			if err != nil {
				t.Fatalf("ListBlockedToolNames() error = %v", err)
			}
			if !slices.Equal(got[id], want) {
				t.Errorf("server %s: batch = %v, per-server = %v", id, got[id], want)
			}
		}
		if _, ok := got[ids[1]]; ok {
			t.Error("server without entries must be absent from the batch result")
		}

		none, err := d.ListBlockedToolNamesBatch(ctx, nil)
		if err != nil || len(none) != 0 {
			t.Errorf("nil input = %v, %v, want empty map and nil error", none, err)
		}
	})
}

// TestGetAllOutputSchemasBatch_GroupsAndFilters covers grouping by server, the
// maxAge filter and the empty-input case on every dialect.
func TestGetAllOutputSchemasBatch_GroupsAndFilters(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		a := mustCreateMCPServer(t, d, defaultMCPParams("sch-a"))
		b := mustCreateMCPServer(t, d, defaultMCPParams("sch-b"))
		c := mustCreateMCPServer(t, d, defaultMCPParams("sch-c"))

		mustSaveOutputSchema(t, d, a.ID, "t1", jsonx.RawMessage(`{"type":"object"}`))
		mustSaveOutputSchema(t, d, a.ID, "t2", jsonx.RawMessage(`{"type":"string"}`))
		mustSaveOutputSchema(t, d, b.ID, "t1", jsonx.RawMessage(`{"type":"number"}`))

		got, err := d.GetAllOutputSchemasBatch(ctx, []string{a.ID, b.ID, c.ID}, 0)
		if err != nil {
			t.Fatalf("GetAllOutputSchemasBatch() error = %v", err)
		}
		if len(got[a.ID]) != 2 || len(got[b.ID]) != 1 {
			t.Errorf("grouping wrong: a=%d b=%d, want 2 and 1", len(got[a.ID]), len(got[b.ID]))
		}
		if _, ok := got[c.ID]; ok {
			t.Error("server without schemas must be absent from the batch result")
		}

		old := time.Now().Add(-2 * time.Hour)
		if _, err := d.sql.ExecContext(ctx, "UPDATE output_schemas SET inferred_at = "+d.dialect.Placeholder(1)+
			" WHERE server_id = "+d.dialect.Placeholder(2)+" AND tool_name = "+d.dialect.Placeholder(3),
			FormatTimestamp(old), a.ID, "t1"); err != nil {
			t.Fatalf("age schema: %v", err)
		}
		fresh, err := d.GetAllOutputSchemasBatch(ctx, []string{a.ID, b.ID}, time.Hour)
		if err != nil {
			t.Fatalf("GetAllOutputSchemasBatch(maxAge) error = %v", err)
		}
		if _, ok := fresh[a.ID]["t1"]; ok {
			t.Error("stale schema must be filtered")
		}
		if _, ok := fresh[a.ID]["t2"]; !ok {
			t.Error("fresh schema of the same server must be kept")
		}
	})
}

// TestGetAllOutputSchemasBatch_UnparseableTimestampIsStale verifies one row
// with an unreadable inferred_at is skipped instead of failing the batch.
func TestGetAllOutputSchemasBatch_UnparseableTimestampIsStale(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		sv := mustCreateMCPServer(t, d, defaultMCPParams("sch-bad"))
		mustSaveOutputSchema(t, d, sv.ID, "good", jsonx.RawMessage(`{"type":"object"}`))
		mustSaveOutputSchema(t, d, sv.ID, "bad", jsonx.RawMessage(`{"type":"string"}`))
		p := d.dialect.Placeholder
		if _, err := d.sql.ExecContext(ctx, "UPDATE output_schemas SET inferred_at = 'garbage' WHERE server_id = "+
			p(1)+" AND tool_name = 'bad'", sv.ID); err != nil {
			t.Fatalf("corrupt inferred_at: %v", err)
		}

		got, err := d.GetAllOutputSchemasBatch(ctx, []string{sv.ID}, time.Hour)
		if err != nil {
			t.Fatalf("GetAllOutputSchemasBatch() error = %v, want nil", err)
		}
		if _, ok := got[sv.ID]["good"]; !ok {
			t.Error("readable schema must still be returned")
		}
		if _, ok := got[sv.ID]["bad"]; ok {
			t.Error("schema with an unparseable timestamp must be treated as stale")
		}
	})
}

// TestCheckMCPAccessBatch_ManyServers covers an ID list larger than one IN
// chunk against the per-server check.
func TestCheckMCPAccessBatch_ManyServers(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Many Org", Slug: "many-org"})
		user := mustCreateUser(t, d, CreateUserParams{Email: "many@example.com", DisplayName: "Many"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Many Team", Slug: "many-team"})
		key := mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))

		ids := make([]string, 0, inListChunkSize+80)
		for i := range inListChunkSize + 80 {
			ids = append(ids, mustCreateMCPServer(t, d, defaultMCPParams(fmt.Sprintf("many-%04d", i))).ID)
		}
		// The org grants every second server.
		var granted []string
		for i := 0; i < len(ids); i += 2 {
			granted = append(granted, ids[i])
		}
		mustSetOrgMCPAccess(t, d, org.ID, granted)

		got, err := d.CheckMCPAccessBatch(ctx, org.ID, "", key.ID, ids)
		if err != nil {
			t.Fatalf("CheckMCPAccessBatch() error = %v", err)
		}
		if len(got) != len(ids) {
			t.Fatalf("result has %d entries, want %d", len(got), len(ids))
		}
		for i, id := range ids {
			want, err := d.CheckMCPAccess(ctx, org.ID, "", key.ID, id)
			if err != nil {
				t.Fatalf("CheckMCPAccess(%s): %v", id, err)
			}
			if got[id] != want || want != (i%2 == 0) {
				t.Fatalf("server %s: batch = %v, per-server = %v, want %v", id, got[id], want, i%2 == 0)
			}
		}
	})
}

// TestIsOutputSchemaStale_UnparseableTimestampIsStale verifies an unreadable
// inferred_at yields "stale" rather than an error, so inference refreshes it.
func TestIsOutputSchemaStale_UnparseableTimestampIsStale(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		sv := mustCreateMCPServer(t, d, defaultMCPParams("stale-bad"))
		mustSaveOutputSchema(t, d, sv.ID, "tool", jsonx.RawMessage(`{"type":"object"}`))
		if _, err := d.sql.ExecContext(ctx, "UPDATE output_schemas SET inferred_at = 'garbage' WHERE server_id = "+
			d.dialect.Placeholder(1), sv.ID); err != nil {
			t.Fatalf("corrupt inferred_at: %v", err)
		}
		stale, err := d.IsOutputSchemaStale(ctx, sv.ID, "tool", time.Hour)
		if err != nil || !stale {
			t.Errorf("IsOutputSchemaStale() = %v, %v, want true, nil", stale, err)
		}
	})
}
