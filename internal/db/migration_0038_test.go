package db

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
)

// dbSnapshot holds every row of every table: table, row key, column, value.
type dbSnapshot map[string]map[string]map[string]string

// snapshotDB reads the whole database. A row is keyed by its id column, or by
// all of its values when the table has none. schema_migrations is left out.
func snapshotDB(t *testing.T, d *DB) dbSnapshot {
	t.Helper()
	ctx := context.Background()
	tableQuery := "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'"
	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		tableQuery = "SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema()"
	}
	read := func(query string) ([]string, [][]any) {
		t.Helper()
		rows, err := d.sql.QueryContext(ctx, query)
		if err != nil {
			t.Fatalf("snapshot %q: %v", query, err)
		}
		defer func() { _ = rows.Close() }()
		columns, err := rows.Columns()
		if err != nil {
			t.Fatalf("snapshot columns: %v", err)
		}
		var out [][]any
		for rows.Next() {
			values := make([]any, len(columns))
			dest := make([]any, len(columns))
			for i := range values {
				dest[i] = &values[i]
			}
			if err := rows.Scan(dest...); err != nil {
				t.Fatalf("snapshot scan: %v", err)
			}
			out = append(out, values)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("snapshot rows: %v", err)
		}
		return columns, out
	}

	snapshot := dbSnapshot{}
	_, tables := read(tableQuery)
	for _, table := range tables {
		name := fmt.Sprintf("%s", table[0])
		if name == "schema_migrations" {
			continue
		}
		columns, rows := read(`SELECT * FROM "` + name + `"`)
		snapshot[name] = map[string]map[string]string{}
		for _, values := range rows {
			row := map[string]string{}
			for i, column := range columns {
				row[column] = fmt.Sprintf("%T:%s", values[i], fmt.Sprint(values[i]))
			}
			key, ok := row["id"]
			if !ok {
				key = fmt.Sprint(row)
			}
			snapshot[name][strings.TrimPrefix(key, "string:")] = row
		}
	}
	return snapshot
}

// diffSnapshots reports every row in which got differs from want.
func diffSnapshots(t *testing.T, want, got dbSnapshot) {
	t.Helper()
	tables := map[string]bool{}
	for table := range want {
		tables[table] = true
	}
	for table := range got {
		tables[table] = true
	}
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		for key, row := range want[table] {
			other, ok := got[table][key]
			switch {
			case !ok:
				t.Errorf("%s: row %s is missing", table, key)
			case !maps.Equal(row, other):
				t.Errorf("%s: row %s\n got  %v\n want %v", table, key, other, row)
			}
		}
		for key := range got[table] {
			if _, ok := want[table][key]; !ok {
				t.Errorf("%s: row %s should have been deleted", table, key)
			}
		}
	}
}

// mustExec runs a statement with "?" placeholders on either dialect.
func mustExec(t *testing.T, d *DB, query string, args ...any) {
	t.Helper()
	parts := strings.Split(query, "?")
	query = parts[0]
	for i, part := range parts[1:] {
		query += d.dialect.Placeholder(i+1) + part
	}
	if _, err := d.sql.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

// runMigration0038 applies 0038 through the migration runner, as an upgrade of
// a database that does not have it yet.
func runMigration0038(t *testing.T, d *DB) {
	t.Helper()
	mustExec(t, d, "DELETE FROM schema_migrations WHERE filename = ?", "0038_deletion_cleanup.up.sql")
	if err := RunMigrations(context.Background(), d.SQL(), d.Dialect(), slog.Default()); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
}

// TestMigration0038_CleansUpAfterDeletions builds a database as earlier
// versions left it and checks every row of every table afterwards: the listed
// rows changed in exactly the listed way and nothing else changed at all.
func TestMigration0038_CleansUpAfterDeletions(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()

		liveOrg := mustCreateOrg(t, d, CreateOrgParams{Name: "Live", Slug: "m38-live"})
		deadOrg := mustCreateOrg(t, d, CreateOrgParams{Name: "Dead", Slug: "m38-dead"})
		liveTeam := mustCreateTeamForMCP(t, d, liveOrg.ID, "m38-live")
		deadTeam := mustCreateTeamForMCP(t, d, liveOrg.ID, "m38-dead")
		deadOrgTeam := mustCreateTeamForMCP(t, d, deadOrg.ID, "m38-dead-org")
		liveUser := mustCreateUser(t, d, CreateUserParams{Email: "m38-live@example.com", DisplayName: "Live"})
		deadUser := mustCreateUser(t, d, CreateUserParams{Email: "m38-dead@example.com", DisplayName: "Dead"})
		for _, m := range []CreateOrgMembershipParams{
			{OrgID: liveOrg.ID, UserID: liveUser.ID, Role: "member"},
			{OrgID: liveOrg.ID, UserID: deadUser.ID, Role: "member"},
			{OrgID: deadOrg.ID, UserID: liveUser.ID, Role: "member"},
		} {
			if _, err := d.CreateOrgMembership(ctx, m); err != nil {
				t.Fatalf("CreateOrgMembership: %v", err)
			}
		}

		enc, secret := "token-enc", "secret-enc"
		server := func(p CreateMCPServerParams) string {
			t.Helper()
			p.AuthTokenEnc, p.OAuthClientSecretEnc = &enc, &secret
			s := mustCreateMCPServer(t, d, p)
			seedMCPOAuthState(t, d, s.ID, liveUser.ID, liveOrg.ID)
			if err := d.UpsertServerTools(ctx, s.ID, []MCPServerTool{{Name: "tool", InputSchema: "{}"}}); err != nil {
				t.Fatalf("UpsertServerTools: %v", err)
			}
			return s.ID
		}

		// Kept: nothing about these may change.
		kept := []string{
			server(defaultMCPParams("global")),
			server(defaultMCPParams("global-inactive")),
			server(orgScopedMCPParams("live-org", liveOrg.ID)),
			server(teamScopedMCPParams("live-team", liveOrg.ID, liveTeam.ID)),
			server(personalParams("live-personal", liveOrg.ID, liveUser.ID)),
		}
		// Live rows whose org, team or owner is deleted.
		orphans := []string{
			server(orgScopedMCPParams("dead-org", deadOrg.ID)),
			server(teamScopedMCPParams("dead-org-team", deadOrg.ID, deadOrgTeam.ID)),
			server(personalParams("dead-org-personal", deadOrg.ID, liveUser.ID)),
			server(teamScopedMCPParams("dead-team", liveOrg.ID, deadTeam.ID)),
			server(personalParams("dead-owner", liveOrg.ID, deadUser.ID)),
		}
		// Deleted earlier, still holding credentials and dependent rows.
		deletedBefore := []string{
			server(defaultMCPParams("old-global")),
			server(orgScopedMCPParams("old-live-org", liveOrg.ID)),
			server(orgScopedMCPParams("old-dead-org", deadOrg.ID)),
		}

		// Sign-ins on a server that stays: the deleted user's go, the live
		// user's (seeded with the server) stays.
		mustExec(t, d, "INSERT INTO mcp_user_tokens (id, server_id, user_id, access_token_enc) VALUES ('token-deaduser', ?, ?, 'enc')",
			kept[0], deadUser.ID)
		mustExec(t, d, "INSERT INTO mcp_oauth_states (id, state_hash, server_id, user_id, org_id, code_verifier_enc, expires_at) "+
			"VALUES ('state-deaduser', 'hash-deaduser', ?, ?, ?, 'enc', '2999-01-01 00:00:00')", kept[0], deadUser.ID, liveOrg.ID)
		// A live user's sign-in to a global server, started from the deleted org.
		mustExec(t, d, "INSERT INTO mcp_oauth_states (id, state_hash, server_id, user_id, org_id, code_verifier_enc, expires_at) "+
			"VALUES ('state-deadorg', 'hash-deadorg', ?, ?, ?, 'enc', '2999-01-01 00:00:00')", kept[0], liveUser.ID, deadOrg.ID)

		sso := func(orgID string) {
			t.Helper()
			if _, err := d.UpsertOrgSSOConfig(ctx, orgID, UpsertOrgSSOParams{
				ClientSecretEnc: "sso-enc", Scopes: "[]", AllowedDomains: "[]", DefaultRole: "member",
			}); err != nil {
				t.Fatalf("UpsertOrgSSOConfig: %v", err)
			}
		}
		sso(liveOrg.ID)
		sso(deadOrg.ID)
		channel := func(id, orgID string, deletedAt any) {
			t.Helper()
			mustExec(t, d, "INSERT INTO budget_alert_channels (id, org_id, name, kind, url_enc, signing_secret_enc, deleted_at) "+
				"VALUES (?, ?, 'c', 'webhook', 'url-enc', 'sign-enc', ?)", id, orgID, deletedAt)
		}
		channel("ch-live", liveOrg.ID, nil)
		channel("ch-live-deleted", liveOrg.ID, "2020-01-01T00:00:00Z")
		channel("ch-dead", deadOrg.ID, nil)
		channel("ch-dead-deleted", deadOrg.ID, "2020-01-01T00:00:00Z")

		policy := func(id, scope, orgID string, teamID, deletedAt any, version int) {
			t.Helper()
			mustExec(t, d, "INSERT INTO pii_policies (id, scope, org_id, team_id, policy, terms_encrypted, updated_by, version, deleted_at) "+
				`VALUES (?, ?, ?, ?, '{"enabled":true}', 'terms-enc', ?, ?, ?)`, id, scope, orgID, teamID, liveUser.ID, version, deletedAt)
		}
		const gone = "2020-01-01T00:00:00Z"
		policy("pii-live", "org", liveOrg.ID, nil, nil, 4)
		policy("pii-live-deleted", "org", liveOrg.ID, nil, gone, 2)
		policy("pii-live-team", "team", liveOrg.ID, liveTeam.ID, nil, 1)
		// Earlier versions left the policy of a deleted team in a live org.
		policy("pii-dead-team", "team", liveOrg.ID, deadTeam.ID, nil, 1)
		policy("pii-dead-team-deleted", "team", liveOrg.ID, deadTeam.ID, gone, 2)
		policy("pii-dead", "org", deadOrg.ID, nil, nil, 3)
		policy("pii-dead-deleted", "org", deadOrg.ID, nil, gone, 2)
		policy("pii-dead-org-team", "team", deadOrg.ID, deadOrgTeam.ID, nil, 1)
		// Already empty: left alone.
		mustExec(t, d, "INSERT INTO pii_policies (id, scope, org_id, version, deleted_at) VALUES ('pii-dead-empty', 'org', ?, 5, ?)",
			deadOrg.ID, gone)

		// Earlier versions only marked the parent.
		const old = "2020-01-01 00:00:00"
		mustExec(t, d, "UPDATE organizations SET deleted_at = ? WHERE id = ?", old, deadOrg.ID)
		mustExec(t, d, "UPDATE teams SET deleted_at = ? WHERE id = ?", old, deadTeam.ID)
		mustExec(t, d, "UPDATE users SET deleted_at = ? WHERE id = ?", old, deadUser.ID)
		mustExec(t, d, "UPDATE mcp_servers SET updated_at = ?", old)
		mustExec(t, d, "UPDATE mcp_servers SET is_active = 0 WHERE id = ?", kept[1])
		for _, id := range deletedBefore {
			mustExec(t, d, "UPDATE mcp_servers SET deleted_at = ? WHERE id = ?", old, id)
		}

		want := snapshotDB(t, d)
		runMigration0038(t, d)
		got := snapshotDB(t, d)

		const null = "<nil>:<nil>"
		for _, id := range deletedBefore {
			want["mcp_servers"][id]["auth_token_enc"] = null
			want["mcp_servers"][id]["oauth_client_secret_enc"] = null
		}
		for _, id := range orphans {
			row := want["mcp_servers"][id]
			after := got["mcp_servers"][id]
			for _, column := range []string{"deleted_at", "updated_at"} {
				if after[column] == null || after[column] == "string:"+old {
					t.Errorf("orphan %s: %s = %s, want the migration time", id, column, after[column])
				}
				row[column] = after[column]
			}
			row["is_active"] = "int64:0"
			row["auth_token_enc"] = null
			row["oauth_client_secret_enc"] = null
		}
		removed := append(slices.Clone(orphans), deletedBefore...)
		for _, seeded := range [][2]string{
			{"mcp_user_tokens", "token-deaduser"}, {"mcp_oauth_states", "state-deaduser"}, {"mcp_oauth_states", "state-deadorg"},
		} {
			table, key := seeded[0], seeded[1]
			if _, ok := want[table][key]; !ok {
				t.Fatalf("%s: %s was not seeded", table, key)
			}
			delete(want[table], key)
		}
		for _, table := range []string{"mcp_user_tokens", "mcp_oauth_states", "mcp_oauth_clients", "mcp_server_tools"} {
			before := len(want[table])
			maps.DeleteFunc(want[table], func(_ string, row map[string]string) bool {
				return slices.Contains(removed, strings.TrimPrefix(row["server_id"], "string:"))
			})
			if before-len(want[table]) != len(removed) || len(want[table]) != len(kept) {
				t.Fatalf("%s: seeded %d rows, %d left to keep", table, before, len(want[table]))
			}
		}
		for _, table := range []string{"org_sso_config", "budget_alert_channels"} {
			maps.DeleteFunc(want[table], func(_ string, row map[string]string) bool {
				return row["org_id"] == "string:"+deadOrg.ID
			})
		}
		if len(want["org_sso_config"]) != 1 || len(want["budget_alert_channels"]) != 2 {
			t.Fatalf("kept %d SSO configs and %d channels, want 1 and 2",
				len(want["org_sso_config"]), len(want["budget_alert_channels"]))
		}
		for _, id := range []string{"pii-dead", "pii-dead-deleted", "pii-dead-org-team", "pii-dead-team", "pii-dead-team-deleted"} {
			row, after := want["pii_policies"][id], got["pii_policies"][id]
			if row == nil || after == nil {
				t.Fatalf("policy %s: seeded %v, kept %v", id, row != nil, after != nil)
			}
			if row["deleted_at"] == null {
				if after["deleted_at"] == null {
					t.Errorf("policy %s was not soft-deleted", id)
				}
				row["deleted_at"] = after["deleted_at"]
			}
			row["policy"] = "string:{}"
			row["terms_encrypted"] = null
			row["updated_by"] = null
		}
		want["pii_policies"]["pii-dead"]["version"] = "int64:4"
		want["pii_policies"]["pii-dead-deleted"]["version"] = "int64:3"
		want["pii_policies"]["pii-dead-org-team"]["version"] = "int64:2"
		want["pii_policies"]["pii-dead-team"]["version"] = "int64:2"
		want["pii_policies"]["pii-dead-team-deleted"]["version"] = "int64:3"
		diffSnapshots(t, want, got)

		// Applying it again changes nothing.
		runMigration0038(t, d)
		diffSnapshots(t, got, snapshotDB(t, d))
	})
}
