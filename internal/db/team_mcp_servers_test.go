package db

import (
	"context"
	"errors"
	"testing"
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

func TestDeleteTeam_DeletesTeamMCPServers(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrgForMCP(t, d, "teamdel")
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

		deleted, err := d.DeleteTeam(ctx, team.ID)
		if err != nil {
			t.Fatalf("DeleteTeam: %v", err)
		}
		if len(deleted) != 2 {
			t.Fatalf("deleted %d servers, want 2", len(deleted))
		}
		for _, id := range []string{active.ID, inactive.ID} {
			var isDeleted bool
			var generation int
			if err := d.SQL().QueryRowContext(ctx,
				"SELECT deleted_at IS NOT NULL, oauth_generation FROM mcp_servers WHERE id = "+d.Dialect().Placeholder(1), id,
			).Scan(&isDeleted, &generation); err != nil {
				t.Fatalf("read row: %v", err)
			}
			// The generation advances with the removal of the dependent OAuth rows.
			if !isDeleted || generation == 0 {
				t.Errorf("server %s: deleted = %v, oauth_generation = %d", id, isDeleted, generation)
			}
		}
		for _, id := range []string{keptTeam.ID, keptOrg.ID} {
			if _, err := d.GetMCPServer(ctx, id); err != nil {
				t.Errorf("unrelated server %s: %v", id, err)
			}
		}
	})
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
