package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

// teamMCPServerVisible reports which lookups still return the team server.
func teamMCPServerVisible(t *testing.T, d *DB, s *MCPServer) []string {
	t.Helper()
	ctx := context.Background()
	var found []string
	for name, err := range map[string]error{
		"by id":           func() error { _, err := d.GetMCPServer(ctx, s.ID); return err }(),
		"by alias scoped": func() error { _, err := d.GetMCPServerByAliasScoped(ctx, s.Alias, *s.OrgID, *s.TeamID, ""); return err }(),
	} {
		switch {
		case err == nil:
			found = append(found, name)
		case !errors.Is(err, ErrNotFound):
			t.Fatalf("lookup %s: %v", name, err)
		}
	}
	loaded, err := d.LoadAllActiveMCPServers(ctx)
	if err != nil {
		t.Fatalf("LoadAllActiveMCPServers: %v", err)
	}
	listed, err := d.ListMCPServersByTeam(ctx, *s.TeamID, *s.OrgID, "")
	if err != nil {
		t.Fatalf("ListMCPServersByTeam: %v", err)
	}
	for name, list := range map[string][]MCPServer{"load all": loaded, "list by team": listed} {
		for i := range list {
			if list[i].ID == s.ID {
				found = append(found, name)
			}
		}
	}
	tools, err := d.ListAllServerTools(ctx)
	if err != nil {
		t.Fatalf("ListAllServerTools: %v", err)
	}
	if len(tools[s.ID]) > 0 {
		found = append(found, "tools")
	}
	return found
}

// seedMCPOAuthState stores a user token, a pending state and a registered
// client for serverID.
func seedMCPOAuthState(t *testing.T, d *DB, serverID, userID, orgID string) {
	t.Helper()
	p := d.Dialect().Placeholder
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{"INSERT INTO mcp_user_tokens (id, server_id, user_id, access_token_enc) VALUES (" +
			p(1) + ", " + p(2) + ", " + p(3) + ", 'enc')", []any{"token-" + serverID, serverID, userID}},
		{"INSERT INTO mcp_oauth_states (id, state_hash, server_id, user_id, org_id, code_verifier_enc, expires_at) VALUES (" +
			p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " + p(5) + ", 'enc', '2999-01-01 00:00:00')",
			[]any{"state-" + serverID, "hash-" + serverID, serverID, userID, orgID}},
		{"INSERT INTO mcp_oauth_clients (id, server_id, issuer, client_id) VALUES (" +
			p(1) + ", " + p(2) + ", 'https://issuer.example.com', 'client')", []any{"client-" + serverID, serverID}},
	} {
		if _, err := d.SQL().ExecContext(context.Background(), stmt.query, stmt.args...); err != nil {
			t.Fatalf("seed oauth state: %v", err)
		}
	}
}

// mcpOAuthRows counts the OAuth rows stored for serverID.
func mcpOAuthRows(t *testing.T, d *DB, serverID string) int {
	t.Helper()
	total := 0
	for _, table := range []string{"mcp_user_tokens", "mcp_oauth_states", "mcp_oauth_clients"} {
		var n int
		if err := d.SQL().QueryRowContext(context.Background(),
			"SELECT COUNT(*) FROM "+table+" WHERE server_id = "+d.Dialect().Placeholder(1), serverID).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		total += n
	}
	return total
}

// rowDeleted reads deleted_at of a row directly, past every lookup filter.
func rowDeleted(t *testing.T, d *DB, table, id string) bool {
	t.Helper()
	var deleted bool
	if err := d.SQL().QueryRowContext(context.Background(),
		"SELECT deleted_at IS NOT NULL FROM "+table+" WHERE id = "+d.Dialect().Placeholder(1), id).Scan(&deleted); err != nil {
		t.Fatalf("read %s row: %v", table, err)
	}
	return deleted
}

func TestDeleteTeam_DeletesTeamMCPServers(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrgForMCP(t, d, "teamdel")
		user := mustCreateUser(t, d, CreateUserParams{Email: "teamdel@example.com", DisplayName: "Team Del"})
		team := mustCreateTeamForMCP(t, d, org.ID, "gone")
		other := mustCreateTeamForMCP(t, d, org.ID, "kept")
		active := mustCreateMCPServer(t, d, teamScopedMCPParams("active", org.ID, team.ID))
		inactive := mustCreateMCPServer(t, d, teamScopedMCPParams("inactive", org.ID, team.ID))
		off := false
		if _, err := d.UpdateMCPServer(ctx, inactive.ID, UpdateMCPServerParams{IsActive: &off}); err != nil {
			t.Fatalf("deactivate: %v", err)
		}
		keptTeam := mustCreateMCPServer(t, d, teamScopedMCPParams("kept", org.ID, other.ID))
		keptOrg := mustCreateMCPServer(t, d, orgScopedMCPParams("org-wide", org.ID))
		for _, s := range []*MCPServer{active, inactive, keptTeam} {
			seedMCPOAuthState(t, d, s.ID, user.ID, org.ID)
		}

		deleted, err := d.DeleteTeam(ctx, team.ID)
		if err != nil {
			t.Fatalf("DeleteTeam: %v", err)
		}
		if len(deleted) != 2 {
			t.Fatalf("deleted %d servers, want 2", len(deleted))
		}
		for _, id := range []string{active.ID, inactive.ID} {
			if !rowDeleted(t, d, "mcp_servers", id) {
				t.Errorf("server %s: deleted_at is not set", id)
			}
			if n := mcpOAuthRows(t, d, id); n != 0 {
				t.Errorf("server %s: %d OAuth rows left", id, n)
			}
		}
		for _, id := range []string{keptTeam.ID, keptOrg.ID} {
			if rowDeleted(t, d, "mcp_servers", id) {
				t.Errorf("unrelated server %s was deleted", id)
			}
		}
		if n := mcpOAuthRows(t, d, keptTeam.ID); n != 3 {
			t.Errorf("unrelated server has %d OAuth rows, want 3", n)
		}
	})
}

func TestDeleteTeam_RollsBackWhenServerCleanupFails(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrgForMCP(t, d, "rollback")
		team := mustCreateTeamForMCP(t, d, org.ID, "rollback")
		s := mustCreateMCPServer(t, d, teamScopedMCPParams("rollback", org.ID, team.ID))

		// The cleanup deletes from this table after it marked the server.
		if _, err := d.SQL().ExecContext(ctx, "ALTER TABLE mcp_oauth_states RENAME TO mcp_oauth_states_gone"); err != nil {
			t.Fatalf("break cleanup: %v", err)
		}
		if _, err := d.DeleteTeam(ctx, team.ID); err == nil {
			t.Fatal("DeleteTeam succeeded, want the cleanup error")
		}
		if rowDeleted(t, d, "teams", team.ID) {
			t.Error("team is deleted although the server cleanup failed")
		}
		if rowDeleted(t, d, "mcp_servers", s.ID) {
			t.Error("server is deleted although the transaction failed")
		}
	})
}

func TestCreateMCPServer_DeletedTeamIsNotFound(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrgForMCP(t, d, "late")
		team := mustCreateTeamForMCP(t, d, org.ID, "late")
		if _, err := d.DeleteTeam(ctx, team.ID); err != nil {
			t.Fatalf("DeleteTeam: %v", err)
		}
		if _, err := d.CreateMCPServer(ctx, teamScopedMCPParams("late", org.ID, team.ID)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("CreateMCPServer error = %v, want ErrNotFound", err)
		}
		var n int
		if err := d.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_servers").Scan(&n); err != nil {
			t.Fatalf("count servers: %v", err)
		}
		if n != 0 {
			t.Errorf("%d server rows stored, want 0", n)
		}
	})
}

// On PostgreSQL a create for a team that is being deleted waits for the
// deletion and then fails. SQLite has one writer at a time.
func TestPostgresCreateMCPServerWaitsForTeamDelete(t *testing.T) {
	t.Parallel()
	dsn := postgresTestDSN()
	if dsn == "" {
		t.Skip("VOIDLLM_TEST_POSTGRES_DSN is not set")
	}
	d := openMigratedPostgresDB(t, dsn)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	org := mustCreateOrgForMCP(t, d, "race")
	team := mustCreateTeamForMCP(t, d, org.ID, "race")

	done := make(chan error, 1)
	err := d.WithTx(ctx, func(tx Querier) error {
		// The update DeleteTeam runs, held open.
		if _, err := tx.ExecContext(ctx,
			"UPDATE teams SET slug = slug || ':deleted:' || id, deleted_at = CURRENT_TIMESTAMP WHERE id = $1", team.ID); err != nil {
			return err
		}
		var holder int
		if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holder); err != nil {
			return err
		}
		go func() {
			_, err := d.CreateMCPServer(ctx, teamScopedMCPParams("race", org.ID, team.ID))
			done <- err
		}()
		return awaitBlockedBy(ctx, d, holder, done)
	})
	if err != nil {
		t.Fatalf("holding transaction: %v", err)
	}
	if err := <-done; !errors.Is(err, ErrNotFound) {
		t.Errorf("CreateMCPServer error = %v, want ErrNotFound", err)
	}
}

func TestMCPServerLookups_IgnoreServersOfDeletedTeam(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrgForMCP(t, d, "orphan")
		team := mustCreateTeamForMCP(t, d, org.ID, "orphan")
		s := mustCreateMCPServer(t, d, teamScopedMCPParams("orphan", org.ID, team.ID))
		if err := d.UpsertServerTools(ctx, s.ID, []MCPServerTool{{ServerID: s.ID, Name: "tool", InputSchema: "{}"}}); err != nil {
			t.Fatalf("UpsertServerTools: %v", err)
		}
		if got := teamMCPServerVisible(t, d, s); len(got) != 5 {
			t.Fatalf("before: visible %v, want all five lookups", got)
		}

		// A team deleted by an earlier version left its servers untouched.
		if _, err := d.SQL().ExecContext(ctx,
			"UPDATE teams SET deleted_at = CURRENT_TIMESTAMP WHERE id = "+d.Dialect().Placeholder(1), team.ID); err != nil {
			t.Fatalf("mark team deleted: %v", err)
		}
		if got := teamMCPServerVisible(t, d, s); len(got) != 0 {
			t.Errorf("after: still visible %v", got)
		}
	})
}
