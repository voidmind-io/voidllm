package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// credentialedMCPServer creates a server with both credentials, OAuth rows for
// userID and one cached tool.
func credentialedMCPServer(t *testing.T, d *DB, p CreateMCPServerParams, userID, orgID string) *MCPServer {
	t.Helper()
	enc, secret := "token-enc", "secret-enc"
	p.AuthTokenEnc, p.OAuthClientSecretEnc = &enc, &secret
	s := mustCreateMCPServer(t, d, p)
	seedMCPOAuthState(t, d, s.ID, userID, orgID)
	if err := d.UpsertServerTools(context.Background(), s.ID, []MCPServerTool{{Name: "tool", InputSchema: "{}"}}); err != nil {
		t.Fatalf("UpsertServerTools: %v", err)
	}
	return s
}

// assertServerRemoved checks the row of a deleted server and its dependents.
func assertServerRemoved(t *testing.T, d *DB, id string) {
	t.Helper()
	var deleted, inactive, cleared bool
	if err := d.SQL().QueryRowContext(context.Background(),
		"SELECT deleted_at IS NOT NULL, is_active = 0, auth_token_enc IS NULL AND oauth_client_secret_enc IS NULL"+
			" FROM mcp_servers WHERE id = "+d.Dialect().Placeholder(1), id).Scan(&deleted, &inactive, &cleared); err != nil {
		t.Fatalf("read server: %v", err)
	}
	if !deleted || !inactive || !cleared {
		t.Errorf("server %s: deleted=%v inactive=%v credentials cleared=%v", id, deleted, inactive, cleared)
	}
	if n := mcpOAuthRows(t, d, id); n != 0 {
		t.Errorf("server %s: %d OAuth rows left", id, n)
	}
	if tools, err := d.ListServerTools(context.Background(), id); err != nil || len(tools) != 0 {
		t.Errorf("server %s: tools = %v, err = %v", id, tools, err)
	}
}

// assertServerUntouched checks that a server still has everything it was
// created with.
func assertServerUntouched(t *testing.T, d *DB, id string) {
	t.Helper()
	s, err := d.GetMCPServer(context.Background(), id)
	if err != nil {
		t.Fatalf("GetMCPServer(%s): %v", id, err)
	}
	if !s.IsActive || s.AuthTokenEnc == nil || s.OAuthClientSecretEnc == nil || mcpOAuthRows(t, d, id) != 3 {
		t.Errorf("server %s was changed: active=%v, %d OAuth rows", id, s.IsActive, mcpOAuthRows(t, d, id))
	}
}

func serverIDs(servers []MCPServer) []string {
	ids := make([]string, len(servers))
	for i := range servers {
		ids[i] = servers[i].ID
	}
	slices.Sort(ids)
	return ids
}

func sortedIDs(servers ...*MCPServer) []string {
	ids := make([]string, len(servers))
	for i, s := range servers {
		ids[i] = s.ID
	}
	slices.Sort(ids)
	return ids
}

func TestDeleteMCPServer_ClearsCredentials(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		f := newPersonalFixture(t, d)
		s := credentialedMCPServer(t, d, orgScopedMCPParams("gone", f.org.ID), f.owner.ID, f.org.ID)
		keep := credentialedMCPServer(t, d, orgScopedMCPParams("kept", f.org.ID), f.owner.ID, f.org.ID)
		if err := d.DeleteMCPServer(context.Background(), s.ID); err != nil {
			t.Fatalf("DeleteMCPServer: %v", err)
		}
		assertServerRemoved(t, d, s.ID)
		assertServerUntouched(t, d, keep.ID)
	})
}

func TestDeleteOrg_RemovesEverythingWithSecrets(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newPersonalFixture(t, d)
		team := mustCreateTeamForMCP(t, d, f.org.ID, "orgdel")
		add := func(p CreateMCPServerParams) *MCPServer {
			return credentialedMCPServer(t, d, p, f.owner.ID, f.org.ID)
		}
		oauth := orgScopedMCPParams("oauth", f.org.ID)
		oauth.AuthType = "oauth_user"
		removed := []*MCPServer{
			add(orgScopedMCPParams("org", f.org.ID)),
			add(teamScopedMCPParams("team", f.org.ID, team.ID)),
			add(personalParams("mine", f.org.ID, f.owner.ID)),
			add(oauth),
		}
		early := add(orgScopedMCPParams("early", f.org.ID))
		// Deleted by an earlier version, which left the dependent rows.
		mustExec(t, d, "UPDATE mcp_servers SET deleted_at = CURRENT_TIMESTAMP, is_active = 0 WHERE id = ?", early.ID)
		// Their pending sign-ins were started from the other org.
		other := credentialedMCPServer(t, d, orgScopedMCPParams("other", f.otherOrg.ID), f.owner.ID, f.otherOrg.ID)
		global := credentialedMCPServer(t, d, defaultMCPParams("global"), f.owner.ID, f.otherOrg.ID)

		for i, orgID := range []string{f.org.ID, f.otherOrg.ID} {
			if _, err := d.UpsertOrgSSOConfig(ctx, orgID, UpsertOrgSSOParams{
				ClientSecretEnc: "sso-enc", Scopes: "[]", AllowedDomains: "[]", DefaultRole: "member",
			}); err != nil {
				t.Fatalf("UpsertOrgSSOConfig: %v", err)
			}
			mustExec(t, d, "INSERT INTO budget_alert_channels (id, org_id, name, kind, url_enc) VALUES (?, ?, 'c', 'webhook', 'enc')",
				fmt.Sprintf("channel-%d", i), orgID)
		}

		deleted, err := d.DeleteOrg(ctx, f.org.ID)
		if err != nil {
			t.Fatalf("DeleteOrg: %v", err)
		}
		if got, want := serverIDs(deleted), sortedIDs(removed...); !slices.Equal(got, want) {
			t.Errorf("returned %v, want %v", got, want)
		}
		for _, s := range removed {
			assertServerRemoved(t, d, s.ID)
		}
		assertServerRemoved(t, d, early.ID)
		assertServerUntouched(t, d, other.ID)
		assertServerUntouched(t, d, global.ID)
		for _, table := range []string{"org_sso_config", "budget_alert_channels"} {
			var gone, kept int
			if err := d.SQL().QueryRowContext(ctx, "SELECT "+
				"(SELECT COUNT(*) FROM "+table+" WHERE org_id = "+d.Dialect().Placeholder(1)+"), "+
				"(SELECT COUNT(*) FROM "+table+" WHERE org_id = "+d.Dialect().Placeholder(2)+")",
				f.org.ID, f.otherOrg.ID).Scan(&gone, &kept); err != nil {
				t.Fatalf("count %s: %v", table, err)
			}
			if gone != 0 || kept != 1 {
				t.Errorf("%s: deleted org has %d rows, other org %d, want 0 and 1", table, gone, kept)
			}
		}
	})
}

func TestMembershipAndUserDeletion_RemovePersonalServers(t *testing.T) {
	t.Parallel()
	for _, byMembership := range []bool{true, false} {
		t.Run(fmt.Sprintf("membership=%v", byMembership), func(t *testing.T) {
			t.Parallel()
			forEachDialect(t, func(t *testing.T, d *DB) {
				ctx := context.Background()
				f := newPersonalFixture(t, d)
				oauth := personalParams("oauth", f.org.ID, f.owner.ID)
				oauth.AuthType = "oauth_user"
				mine := []*MCPServer{
					credentialedMCPServer(t, d, personalParams("mine", f.org.ID, f.owner.ID), f.owner.ID, f.org.ID),
					credentialedMCPServer(t, d, oauth, f.owner.ID, f.org.ID),
				}
				others := []*MCPServer{
					credentialedMCPServer(t, d, personalParams("theirs", f.org.ID, f.other.ID), f.other.ID, f.org.ID),
					credentialedMCPServer(t, d, orgScopedMCPParams("org", f.org.ID), f.other.ID, f.org.ID),
					credentialedMCPServer(t, d, defaultMCPParams("global"), f.other.ID, f.org.ID),
				}

				var deleted []MCPServer
				var err error
				if byMembership {
					ms, listErr := d.ListOrgMemberships(ctx, f.org.ID, "", 50)
					if listErr != nil {
						t.Fatalf("ListOrgMemberships: %v", listErr)
					}
					for _, m := range ms {
						if m.UserID == f.owner.ID {
							_, deleted, err = d.DeleteOrgMembership(ctx, m.ID)
						}
					}
				} else {
					_, deleted, err = d.DeleteUserAndCleanup(ctx, f.owner.ID)
				}
				if err != nil {
					t.Fatalf("delete: %v", err)
				}
				if got, want := serverIDs(deleted), sortedIDs(mine...); !slices.Equal(got, want) {
					t.Errorf("returned %v, want %v", got, want)
				}
				for _, s := range mine {
					assertServerRemoved(t, d, s.ID)
				}
				for _, s := range others {
					assertServerUntouched(t, d, s.ID)
				}
			})
		})
	}
}

func TestMCPServerLookups_IgnoreServersOfDeletedOrg(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newPersonalFixture(t, d)
		team := mustCreateTeamForMCP(t, d, f.org.ID, "lookup")
		servers := []*MCPServer{
			credentialedMCPServer(t, d, orgScopedMCPParams("org", f.org.ID), f.owner.ID, f.org.ID),
			credentialedMCPServer(t, d, teamScopedMCPParams("team", f.org.ID, team.ID), f.owner.ID, f.org.ID),
			credentialedMCPServer(t, d, personalParams("mine", f.org.ID, f.owner.ID), f.owner.ID, f.org.ID),
		}
		// An org deleted by an earlier version left its servers untouched.
		mustExec(t, d, "UPDATE organizations SET deleted_at = CURRENT_TIMESTAMP WHERE id = ?", f.org.ID)

		for _, s := range servers {
			if _, err := d.GetMCPServer(ctx, s.ID); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s by id: err = %v, want ErrNotFound", s.Alias, err)
			}
			if _, err := d.GetMCPServerByAliasScoped(ctx, s.Alias, f.org.ID, team.ID, f.owner.ID); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s by alias: err = %v, want ErrNotFound", s.Alias, err)
			}
		}
		lists := map[string]func() (int, error){
			"all": func() (int, error) { l, err := d.LoadAllActiveMCPServers(ctx); return len(l), err },
			"org": func() (int, error) { l, err := d.ListMCPServersByOrg(ctx, f.org.ID, f.owner.ID); return len(l), err },
			"team": func() (int, error) {
				l, err := d.ListMCPServersByTeam(ctx, team.ID, f.org.ID, f.owner.ID)
				return len(l), err
			},
			"owner": func() (int, error) { l, err := d.ListMCPServersByOwner(ctx, f.owner.ID, f.org.ID); return len(l), err },
			"admin": func() (int, error) { l, err := d.ListPersonalMCPServersByOrg(ctx, f.org.ID); return len(l), err },
			"tools": func() (int, error) { l, err := d.ListAllServerTools(ctx); return len(l), err },
		}
		for name, list := range lists {
			if n, err := list(); err != nil || n != 0 {
				t.Errorf("list %s: %d entries, err = %v, want none", name, n, err)
			}
		}
	})
}

func TestCreateMCPServer_DeletedOrgIsNotFound(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newPersonalFixture(t, d)
		team := mustCreateTeamForMCP(t, d, f.org.ID, "late-org")
		if _, err := d.DeleteOrg(ctx, f.org.ID); err != nil {
			t.Fatalf("DeleteOrg: %v", err)
		}
		for _, p := range []CreateMCPServerParams{
			orgScopedMCPParams("org", f.org.ID),
			teamScopedMCPParams("team", f.org.ID, team.ID),
			personalParams("mine", f.org.ID, f.owner.ID),
		} {
			if _, err := d.CreateMCPServer(ctx, p); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: err = %v, want ErrNotFound", p.Alias, err)
			}
		}
	})
}

// liveServersOfOrg counts rows past every lookup filter.
func liveServersOfOrg(t *testing.T, d *DB, orgID string) int {
	t.Helper()
	var n int
	if err := d.SQL().QueryRowContext(context.Background(),
		"SELECT COUNT(*) FROM mcp_servers WHERE deleted_at IS NULL AND org_id = "+d.Dialect().Placeholder(1), orgID).Scan(&n); err != nil {
		t.Fatalf("count servers: %v", err)
	}
	return n
}

func TestCreateMCPServer_ConcurrentOrgDeletion(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newPersonalFixture(t, d)
		done := make(chan error, 1)
		started := make(chan struct{})
		go func() {
			var unexpected error
			for i := range 30 {
				p := orgScopedMCPParams(fmt.Sprintf("race-%d", i), f.org.ID)
				if i%2 == 1 {
					p = personalParams(p.Alias, f.org.ID, f.owner.ID)
				}
				if _, err := d.CreateMCPServer(ctx, p); err != nil && !errors.Is(err, ErrNotFound) {
					unexpected = errors.Join(unexpected, err)
				}
				if i == 3 {
					close(started)
				}
			}
			done <- unexpected
		}()
		<-started
		if _, err := d.DeleteOrg(ctx, f.org.ID); err != nil {
			t.Errorf("DeleteOrg: %v", err)
		}
		if err := <-done; err != nil {
			t.Errorf("CreateMCPServer: %v", err)
		}
		if n := liveServersOfOrg(t, d, f.org.ID); n != 0 {
			t.Errorf("%d live servers in the deleted org", n)
		}
	})
}

// runBlocked starts first, which stops at the lock taken by hold, then second,
// which must wait for first, and releases the lock. PostgreSQL only.
func runBlocked(t *testing.T, ctx context.Context, d *DB, hold string, first, second func() error) (firstErr, secondErr error) {
	t.Helper()
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	err := d.WithTx(ctx, func(tx Querier) error {
		if _, err := tx.ExecContext(ctx, hold); err != nil {
			return err
		}
		var holder int
		if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holder); err != nil {
			return err
		}
		go func() { firstDone <- first() }()
		firstPID, err := awaitWaiter(ctx, d, holder, firstDone)
		if err != nil {
			return fmt.Errorf("first operation: %w", err)
		}
		go func() { secondDone <- second() }()
		if _, err := awaitWaiter(ctx, d, firstPID, secondDone); err != nil {
			return fmt.Errorf("second operation: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("holding transaction: %v", err)
	}
	return <-firstDone, <-secondDone
}

// On PostgreSQL DeleteOrg and a create in the same org exclude each other in
// either order, see TestPostgresTeamDeleteAndMCPServerCreate.
func TestPostgresOrgDeleteAndMCPServerCreate(t *testing.T) {
	t.Parallel()
	dsn := postgresTestDSN()
	if dsn == "" {
		t.Skip("VOIDLLM_TEST_POSTGRES_DSN is not set")
	}
	d := openMigratedPostgresDB(t, dsn)

	t.Run("delete first", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		org := mustCreateOrgForMCP(t, d, "org-delete-first")
		existing := mustCreateMCPServer(t, d, orgScopedMCPParams("existing", org.ID))
		// The lock on the server row stops the delete after its org update.
		deleteErr, createErr := runBlocked(t, ctx, d,
			"SELECT id FROM mcp_servers WHERE id = '"+existing.ID+"' FOR UPDATE",
			func() error { _, err := d.DeleteOrg(ctx, org.ID); return err },
			func() error { _, err := d.CreateMCPServer(ctx, orgScopedMCPParams("late", org.ID)); return err })
		if deleteErr != nil {
			t.Errorf("DeleteOrg: %v", deleteErr)
		}
		if !errors.Is(createErr, ErrNotFound) {
			t.Errorf("CreateMCPServer error = %v, want ErrNotFound", createErr)
		}
	})

	t.Run("create first", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		org := mustCreateOrgForMCP(t, d, "org-create-first")
		var created *MCPServer
		var deleted []MCPServer
		// The table lock stops the create at its insert, after it locked the org.
		createErr, deleteErr := runBlocked(t, ctx, d,
			"LOCK TABLE mcp_servers IN SHARE MODE",
			func() (err error) {
				created, err = d.CreateMCPServer(ctx, orgScopedMCPParams("early", org.ID))
				return err
			},
			func() (err error) {
				deleted, err = d.DeleteOrg(ctx, org.ID)
				return err
			})
		if createErr != nil || deleteErr != nil {
			t.Fatalf("CreateMCPServer: %v, DeleteOrg: %v", createErr, deleteErr)
		}
		if len(deleted) != 1 || deleted[0].ID != created.ID {
			t.Errorf("deleted = %+v, want the new server %s", deleted, created.ID)
		}
		assertServerRemoved(t, d, created.ID)
	})
}
