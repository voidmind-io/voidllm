package db

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// signInFixture is an org with two members, a system administrator without a
// membership and an org and a global server with per-user OAuth.
type signInFixture struct {
	personalFixture
	admin       *User
	org, global *MCPServer
}

func newSignInFixture(t *testing.T, d *DB) signInFixture {
	t.Helper()
	f := signInFixture{personalFixture: newPersonalFixture(t, d)}
	f.admin = mustCreateUser(t, d, CreateUserParams{Email: "sysadmin@example.com", DisplayName: "Admin"})
	mustExec(t, d, "UPDATE users SET is_system_admin = 1 WHERE id = ?", f.admin.ID)
	oauth := func(p CreateMCPServerParams) *MCPServer {
		p.AuthType = "oauth_user"
		return mustCreateMCPServer(t, d, p)
	}
	f.org = oauth(orgScopedMCPParams("org-oauth", f.personalFixture.org.ID))
	f.global = oauth(defaultMCPParams("global-oauth"))
	return f
}

// signIn starts a sign-in and stores a grant for userID on s, as the callback
// does, and returns both errors.
func (f signInFixture) signIn(d *DB, s *MCPServer, userID, orgID, hash string) (stateErr, tokenErr error) {
	ctx := context.Background()
	_, stateErr = d.CreateMCPOAuthState(ctx, hash, MCPOAuthState{ServerID: s.ID, UserID: userID, OrgID: orgID, CodeVerifierEnc: "v"},
		time.Now().Add(time.Hour), s.OAuthGeneration)
	tokenErr = d.UpsertMCPUserToken(ctx, MCPUserToken{ServerID: s.ID, UserID: userID, SignInOrgID: orgID, AccessTokenEnc: "a"}, s.OAuthGeneration)
	return stateErr, tokenErr
}

// membershipOf returns the id of the membership of userID in orgID.
func membershipOf(t *testing.T, d *DB, userID, orgID string) string {
	t.Helper()
	var id string
	if err := d.SQL().QueryRowContext(context.Background(), "SELECT id FROM org_memberships WHERE user_id = "+
		d.Dialect().Placeholder(1)+" AND org_id = "+d.Dialect().Placeholder(2), userID, orgID).Scan(&id); err != nil {
		t.Fatalf("read membership: %v", err)
	}
	return id
}

// countRows returns the number of rows of table that match where.
func countRows(t *testing.T, d *DB, table, column, value string) int {
	t.Helper()
	var n int
	if err := d.SQL().QueryRowContext(context.Background(),
		"SELECT COUNT(*) FROM "+table+" WHERE "+column+" = "+d.Dialect().Placeholder(1), value).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// The membership or org goes between reading the sign-in and writing it.
func TestSignInWrites_RefusedOnceAccessEnded(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newSignInFixture(t, d)
		orgID := f.personalFixture.org.ID
		if _, _, err := d.DeleteOrgMembership(ctx, membershipOf(t, d, f.owner.ID, orgID)); err != nil {
			t.Fatalf("DeleteOrgMembership: %v", err)
		}
		for i, tc := range []struct {
			name   string
			server *MCPServer
			userID string
			orgID  string
			want   error
		}{
			{"removed member, org server", f.org, f.owner.ID, orgID, ErrNotFound},
			{"removed member, global server", f.global, f.owner.ID, orgID, ErrNotFound},
			{"member, org server", f.org, f.other.ID, orgID, nil},
			{"member, global server", f.global, f.other.ID, orgID, nil},
			{"system admin, org server", f.org, f.admin.ID, orgID, nil},
			{"system admin, global server", f.global, f.admin.ID, orgID, nil},
			{"no org, global server", f.global, f.owner.ID, "", nil},
		} {
			stateErr, tokenErr := f.signIn(d, tc.server, tc.userID, tc.orgID, fmt.Sprintf("h-%d", i))
			if !errors.Is(stateErr, tc.want) || !errors.Is(tokenErr, tc.want) {
				t.Errorf("%s: state err = %v, token err = %v, want %v", tc.name, stateErr, tokenErr, tc.want)
			}
		}

		if _, err := d.DeleteOrg(ctx, orgID); err != nil {
			t.Fatalf("DeleteOrg: %v", err)
		}
		stateErr, tokenErr := f.signIn(d, f.global, f.other.ID, orgID, "h-dead-org")
		if !errors.Is(stateErr, ErrNotFound) || !errors.Is(tokenErr, ErrNotFound) {
			t.Errorf("deleted org: state err = %v, token err = %v, want ErrNotFound", stateErr, tokenErr)
		}

		// A system administrator may start from one org for another's server;
		// both have to be live.
		p := orgScopedMCPParams("elsewhere-oauth", f.otherOrg.ID)
		p.AuthType = "oauth_user"
		elsewhere := mustCreateMCPServer(t, d, p)
		stateErr, tokenErr = f.signIn(d, elsewhere, f.admin.ID, orgID, "h-dead-start")
		if !errors.Is(stateErr, ErrNotFound) || !errors.Is(tokenErr, ErrNotFound) {
			t.Errorf("deleted starting org: state err = %v, token err = %v, want ErrNotFound", stateErr, tokenErr)
		}
		stateErr, tokenErr = f.signIn(d, elsewhere, f.admin.ID, "", "h-live-server")
		if stateErr != nil || tokenErr != nil {
			t.Errorf("system admin without a starting org: state err = %v, token err = %v", stateErr, tokenErr)
		}
	})
}

func TestRemoval_DeletesPendingSignInsForGlobalServers(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newSignInFixture(t, d)
		orgID, otherOrg := f.personalFixture.org.ID, f.otherOrg.ID
		if _, err := d.CreateOrgMembership(ctx, CreateOrgMembershipParams{OrgID: otherOrg, UserID: f.owner.ID, Role: "member"}); err != nil {
			t.Fatalf("CreateOrgMembership: %v", err)
		}
		for hash, who := range map[string][2]string{
			"owner-here": {f.owner.ID, orgID}, "owner-elsewhere": {f.owner.ID, otherOrg}, "other-here": {f.other.ID, orgID},
		} {
			if stateErr, _ := f.signIn(d, f.global, who[0], who[1], hash); stateErr != nil {
				t.Fatalf("sign in %s: %v", hash, stateErr)
			}
		}
		assertStates := func(step string, want ...string) {
			t.Helper()
			for _, hash := range []string{"owner-here", "owner-elsewhere", "other-here"} {
				expected := 0
				for _, w := range want {
					if w == hash {
						expected = 1
					}
				}
				if got := countRows(t, d, "mcp_oauth_states", "state_hash", hash); got != expected {
					t.Errorf("after %s: %d states %s, want %d", step, got, hash, expected)
				}
			}
		}
		if _, _, err := d.DeleteOrgMembership(ctx, membershipOf(t, d, f.owner.ID, orgID)); err != nil {
			t.Fatalf("DeleteOrgMembership: %v", err)
		}
		assertStates("membership removal", "owner-elsewhere", "other-here")
		if _, err := d.DeleteOrg(ctx, orgID); err != nil {
			t.Fatalf("DeleteOrg: %v", err)
		}
		assertStates("org deletion", "owner-elsewhere")
	})
}

// The org or server goes between the caller's check and its write.
func TestWritesAfterDeletion_StoreNothing(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newSignInFixture(t, d)
		orgID := f.personalFixture.org.ID

		// A server deleted by an earlier version kept its registration.
		previous := MCPOAuthClient{ServerID: f.global.ID, Issuer: "https://as.example", ClientID: "old"}
		id, err := d.UpsertMCPOAuthClient(ctx, previous)
		if err != nil {
			t.Fatalf("UpsertMCPOAuthClient: %v", err)
		}
		previous.ID = id
		created := previous
		created.ClientID = "new"
		if _, err := d.UpsertMCPOAuthClient(ctx, created); err != nil {
			t.Fatalf("replace client: %v", err)
		}
		mustExec(t, d, "UPDATE mcp_servers SET deleted_at = CURRENT_TIMESTAMP WHERE id = ?", f.global.ID)
		if err := d.RollBackMCPOAuthClient(ctx, created, &previous); err != nil {
			t.Fatalf("RollBackMCPOAuthClient: %v", err)
		}
		if n := countRows(t, d, "mcp_oauth_clients", "server_id", f.global.ID); n != 0 {
			t.Errorf("%d client rows after the roll back, want 0", n)
		}

		if _, err := d.DeleteOrg(ctx, orgID); err != nil {
			t.Fatalf("DeleteOrg: %v", err)
		}
		if err := d.UpsertServerTools(ctx, f.org.ID, []MCPServerTool{{Name: "late", InputSchema: "{}"}}); err != nil {
			t.Errorf("UpsertServerTools: %v", err)
		}
		if _, err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: f.org.ID, Issuer: "https://as.example", ClientID: "late"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("UpsertMCPOAuthClient: err = %v, want ErrNotFound", err)
		}
		if _, err := d.UpsertOrgSSOConfig(ctx, orgID, ssoParams()); !errors.Is(err, ErrNotFound) {
			t.Errorf("UpsertOrgSSOConfig: err = %v, want ErrNotFound", err)
		}
		if _, err := d.CreateBudgetAlertChannel(ctx, orgID, channelParams("late")); !errors.Is(err, ErrNotFound) {
			t.Errorf("CreateBudgetAlertChannel: err = %v, want ErrNotFound", err)
		}
		for table, column := range map[string]string{
			"mcp_server_tools": "server_id", "mcp_oauth_clients": "server_id",
		} {
			if n := countRows(t, d, table, column, f.org.ID); n != 0 {
				t.Errorf("%s: %d rows", table, n)
			}
		}
		for _, table := range []string{"org_sso_config", "budget_alert_channels"} {
			if n := countRows(t, d, table, "org_id", orgID); n != 0 {
				t.Errorf("%s: %d rows", table, n)
			}
		}
	})
}

func ssoParams() UpsertOrgSSOParams {
	return UpsertOrgSSOParams{ClientSecretEnc: "enc", Scopes: "[]", AllowedDomains: "[]", DefaultRole: "member"}
}

func channelParams(id string) BudgetAlertChannelParams {
	return BudgetAlertChannelParams{ID: id, Name: "c", Kind: "webhook", URLEnc: "enc", Thresholds: []int{80}}
}

// On PostgreSQL every write and the deletion it races exclude each other in
// both orders. A lock held by a third transaction stops the first operation
// halfway, and the second one is shown to wait for it.
func TestPostgresWritesRacingDeletions(t *testing.T) {
	t.Parallel()
	dsn := postgresTestDSN()
	if dsn == "" {
		t.Skip("VOIDLLM_TEST_POSTGRES_DSN is not set")
	}
	d := openMigratedPostgresDB(t, dsn)
	f := newSignInFixture(t, d)
	n := 0
	// fresh returns a new org with one member and an org server.
	fresh := func(t *testing.T) (orgID, userID, membershipID string, server *MCPServer) {
		t.Helper()
		n++
		org := mustCreateOrgForMCP(t, d, fmt.Sprintf("race-%d", n))
		user := mustCreateUser(t, d, CreateUserParams{Email: fmt.Sprintf("race-%d@example.com", n), DisplayName: "R"})
		m, err := d.CreateOrgMembership(context.Background(), CreateOrgMembershipParams{OrgID: org.ID, UserID: user.ID, Role: "member"})
		if err != nil {
			t.Fatalf("CreateOrgMembership: %v", err)
		}
		p := orgScopedMCPParams(fmt.Sprintf("race-%d", n), org.ID)
		p.AuthType = "oauth_user"
		return org.ID, user.ID, m.ID, mustCreateMCPServer(t, d, p)
	}
	deadline := func(t *testing.T) context.Context {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)
		return ctx
	}

	t.Run("membership removal, then grant", func(t *testing.T) {
		ctx := deadline(t)
		orgID, userID, membershipID, s := fresh(t)
		removeErr, grantErr := runBlocked(t, ctx, d, "SELECT id FROM mcp_servers WHERE id = '"+s.ID+"' FOR UPDATE",
			func() error { _, _, err := d.DeleteOrgMembership(ctx, membershipID); return err },
			func() error {
				return d.UpsertMCPUserToken(ctx, MCPUserToken{ServerID: s.ID, UserID: userID, SignInOrgID: orgID, AccessTokenEnc: "a"}, s.OAuthGeneration)
			})
		if removeErr != nil || !errors.Is(grantErr, ErrNotFound) {
			t.Errorf("removal = %v, grant = %v, want nil and ErrNotFound", removeErr, grantErr)
		}
		if got := countRows(t, d, "mcp_user_tokens", "user_id", userID); got != 0 {
			t.Errorf("%d tokens of the removed member", got)
		}
	})

	t.Run("grant, then membership removal", func(t *testing.T) {
		ctx := deadline(t)
		orgID, userID, membershipID, s := fresh(t)
		grantErr, removeErr := runBlocked(t, ctx, d, "LOCK TABLE mcp_user_tokens IN SHARE MODE",
			func() error {
				return d.UpsertMCPUserToken(ctx, MCPUserToken{ServerID: s.ID, UserID: userID, SignInOrgID: orgID, AccessTokenEnc: "a"}, s.OAuthGeneration)
			},
			func() error { _, _, err := d.DeleteOrgMembership(ctx, membershipID); return err })
		if grantErr != nil || removeErr != nil {
			t.Errorf("grant = %v, removal = %v", grantErr, removeErr)
		}
		if got := countRows(t, d, "mcp_user_tokens", "user_id", userID); got != 0 {
			t.Errorf("%d tokens of the removed member", got)
		}
	})

	t.Run("org deletion, then sign-in start for a global server", func(t *testing.T) {
		ctx := deadline(t)
		orgID, userID, _, _ := fresh(t)
		deleteErr, stateErr := runBlocked(t, ctx, d, "LOCK TABLE org_sso_config IN SHARE MODE",
			func() error { _, err := d.DeleteOrg(ctx, orgID); return err },
			func() error {
				_, err := d.CreateMCPOAuthState(ctx, "late-"+orgID, MCPOAuthState{ServerID: f.global.ID, UserID: userID, OrgID: orgID, CodeVerifierEnc: "v"},
					time.Now().Add(time.Hour), f.global.OAuthGeneration)
				return err
			})
		if deleteErr != nil || !errors.Is(stateErr, ErrNotFound) {
			t.Errorf("deletion = %v, state = %v, want nil and ErrNotFound", deleteErr, stateErr)
		}
	})

	// An org write and the org deletion, stopped at the table the write fills.
	for name, c := range map[string]struct {
		table string
		write func(ctx context.Context, orgID string) error
	}{
		"sso configuration": {"org_sso_config", func(ctx context.Context, orgID string) error {
			_, err := d.UpsertOrgSSOConfig(ctx, orgID, ssoParams())
			return err
		}},
		"pii policy": {"pii_policies", func(ctx context.Context, orgID string) error {
			_, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: orgID, Policy: piipolicy.Policy{Enabled: boolPtr(true)}})
			return err
		}},
		"alert channel": {"budget_alert_channels", func(ctx context.Context, orgID string) error {
			_, err := d.CreateBudgetAlertChannel(ctx, orgID, channelParams("ch-"+orgID))
			return err
		}},
	} {
		for _, writeFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, write first %v", name, writeFirst), func(t *testing.T) {
				ctx := deadline(t)
				orgID, _, _, _ := fresh(t)
				write := func() error { return c.write(ctx, orgID) }
				remove := func() error { _, err := d.DeleteOrg(ctx, orgID); return err }
				hold := "LOCK TABLE " + c.table + " IN SHARE MODE"
				var writeErr, deleteErr error
				if writeFirst {
					writeErr, deleteErr = runBlocked(t, ctx, d, hold, write, remove)
				} else {
					deleteErr, writeErr = runBlocked(t, ctx, d, hold, remove, write)
					if errors.Is(writeErr, ErrNotFound) {
						writeErr = nil
					} else {
						t.Errorf("late write = %v, want ErrNotFound", writeErr)
					}
				}
				if writeErr != nil || deleteErr != nil {
					t.Errorf("write = %v, deletion = %v", writeErr, deleteErr)
				}
				left := "SELECT COUNT(*) FROM " + c.table + " WHERE org_id = $1"
				if c.table == "pii_policies" {
					left += " AND (deleted_at IS NULL OR policy <> '{}' OR terms_encrypted IS NOT NULL OR updated_by IS NOT NULL)"
				}
				var got int
				if err := d.sql.QueryRowContext(ctx, left, orgID).Scan(&got); err != nil || got != 0 {
					t.Errorf("%d rows of the deleted org keep content, err = %v", got, err)
				}
			})
		}
	}

	// A team policy write and the team deletion, in both orders.
	for _, writeFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("team pii policy, write first %v", writeFirst), func(t *testing.T) {
			ctx := deadline(t)
			orgID, _, _, _ := fresh(t)
			team := mustCreateTeamForMCP(t, d, orgID, "race-pii")
			write := func() error {
				_, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeTeam, OrgID: orgID, TeamID: team.ID,
					Policy: piipolicy.Policy{Enabled: boolPtr(true)}})
				return err
			}
			remove := func() error { _, err := d.DeleteTeam(ctx, team.ID); return err }
			const hold = "LOCK TABLE pii_policies IN SHARE MODE"
			if writeFirst {
				writeErr, deleteErr := runBlocked(t, ctx, d, hold, write, remove)
				if writeErr != nil || deleteErr != nil {
					t.Errorf("write = %v, deletion = %v", writeErr, deleteErr)
				}
			} else {
				deleteErr, writeErr := runBlocked(t, ctx, d, hold, remove, write)
				if deleteErr != nil || !errors.Is(writeErr, ErrNotFound) {
					t.Errorf("deletion = %v, late write = %v, want nil and ErrNotFound", deleteErr, writeErr)
				}
			}
			var got int
			if err := d.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM pii_policies WHERE team_id = $1 AND "+
				"(deleted_at IS NULL OR policy <> '{}' OR terms_encrypted IS NOT NULL)", team.ID).Scan(&got); err != nil || got != 0 {
				t.Errorf("%d rows of the deleted team keep content, err = %v", got, err)
			}
		})
	}

	// A write that depends on a server and the server's deletion.
	for name, c := range map[string]struct {
		table   string
		lateErr error
		write   func(ctx context.Context, serverID string) error
	}{
		"cached tools": {"mcp_server_tools", nil, func(ctx context.Context, serverID string) error {
			return d.UpsertServerTools(ctx, serverID, []MCPServerTool{{Name: "t", InputSchema: "{}"}})
		}},
		"registered client": {"mcp_oauth_clients", ErrNotFound, func(ctx context.Context, serverID string) error {
			_, err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: serverID, Issuer: "https://as.example", ClientID: "c"})
			return err
		}},
	} {
		for _, writeFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, write first %v", name, writeFirst), func(t *testing.T) {
				ctx := deadline(t)
				_, _, _, s := fresh(t)
				write := func() error { return c.write(ctx, s.ID) }
				remove := func() error { return d.DeleteMCPServer(ctx, s.ID) }
				hold := "LOCK TABLE " + c.table + " IN SHARE MODE"
				if writeFirst {
					writeErr, deleteErr := runBlocked(t, ctx, d, hold, write, remove)
					if writeErr != nil || deleteErr != nil {
						t.Errorf("write = %v, deletion = %v", writeErr, deleteErr)
					}
				} else {
					deleteErr, writeErr := runBlocked(t, ctx, d, hold, remove, write)
					if deleteErr != nil || !errors.Is(writeErr, c.lateErr) {
						t.Errorf("deletion = %v, late write = %v, want nil and %v", deleteErr, writeErr, c.lateErr)
					}
				}
				if got := countRows(t, d, c.table, "server_id", s.ID); got != 0 {
					t.Errorf("%d rows of the deleted server", got)
				}
			})
		}
	}

	// Two deletions whose pending sign-ins cross: each would delete a state the
	// other one needs. The holder stops the first one between its two deletes
	// of states.
	const holdClients = "LOCK TABLE mcp_oauth_clients IN SHARE MODE"
	// pending stores a sign-in of userID to s, started from orgID.
	pending := func(t *testing.T, s *MCPServer, userID, orgID string) {
		t.Helper()
		n++
		if _, err := d.CreateMCPOAuthState(context.Background(), fmt.Sprintf("cross-%d", n),
			MCPOAuthState{ServerID: s.ID, UserID: userID, OrgID: orgID, CodeVerifierEnc: "v"},
			time.Now().Add(time.Hour), s.OAuthGeneration); err != nil {
			t.Fatalf("CreateMCPOAuthState: %v", err)
		}
	}
	noStates := func(t *testing.T, column, value string) {
		t.Helper()
		if got := countRows(t, d, "mcp_oauth_states", column, value); got != 0 {
			t.Errorf("%d states left with %s", got, column)
		}
	}

	t.Run("crossing sign-ins, two org deletions", func(t *testing.T) {
		ctx := deadline(t)
		orgA, _, _, serverA := fresh(t)
		orgB, _, _, serverB := fresh(t)
		pending(t, serverA, f.admin.ID, orgB)
		pending(t, serverB, f.admin.ID, orgA)
		firstErr, secondErr := runBlocked(t, ctx, d, holdClients,
			func() error { _, err := d.DeleteOrg(ctx, orgA); return err },
			func() error { _, err := d.DeleteOrg(ctx, orgB); return err })
		if firstErr != nil || secondErr != nil {
			t.Errorf("first = %v, second = %v", firstErr, secondErr)
		}
		noStates(t, "server_id", serverA.ID)
		noStates(t, "server_id", serverB.ID)
	})

	t.Run("crossing sign-ins, org and user deletion", func(t *testing.T) {
		ctx := deadline(t)
		orgID, userID, _, server := fresh(t)
		pending(t, f.global, userID, orgID)
		pending(t, server, userID, orgID)
		orgErr, userErr := runBlocked(t, ctx, d, holdClients,
			func() error { _, err := d.DeleteOrg(ctx, orgID); return err },
			func() error { _, _, err := d.DeleteUserAndCleanup(ctx, userID); return err })
		if orgErr != nil || userErr != nil {
			t.Errorf("org deletion = %v, user deletion = %v", orgErr, userErr)
		}
		noStates(t, "user_id", userID)
	})

	t.Run("crossing sign-ins, org deletion and membership removal", func(t *testing.T) {
		ctx := deadline(t)
		orgA, userID, membershipID, serverA := fresh(t)
		orgB, _, _, serverB := fresh(t)
		mustExec(t, d, "UPDATE users SET is_system_admin = 1 WHERE id = ?", userID)
		// A third organization, so that the admin keeps one after both.
		orgC, _, _, _ := fresh(t)
		mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: orgC, UserID: userID, Role: "member"})
		pending(t, serverA, userID, orgB)
		pending(t, serverB, userID, orgA)
		orgErr, removeErr := runBlocked(t, ctx, d, holdClients,
			func() error { _, err := d.DeleteOrg(ctx, orgB); return err },
			func() error { _, _, err := d.DeleteOrgMembership(ctx, membershipID); return err })
		if orgErr != nil || removeErr != nil {
			t.Errorf("org deletion = %v, membership removal = %v", orgErr, removeErr)
		}
		noStates(t, "user_id", userID)
	})

	// A membership removal waits for a user deletion at the user row, before it
	// holds the membership the deletion needs.
	t.Run("membership removal and user deletion", func(t *testing.T) {
		ctx := deadline(t)
		orgID, userID, membershipID, _ := fresh(t)
		team := mustCreateTeamForMCP(t, d, orgID, "race-order")
		if _, err := d.CreateTeamMembership(ctx, CreateTeamMembershipParams{TeamID: team.ID, UserID: userID, Role: "member"}); err != nil {
			t.Fatalf("CreateTeamMembership: %v", err)
		}
		removed, deleted := make(chan error, 1), make(chan error, 1)
		err := d.WithTx(ctx, func(tx Querier) error {
			var holder int
			if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holder); err != nil {
				return err
			}
			var id string
			if err := tx.QueryRowContext(ctx, "SELECT id FROM users WHERE id = $1 FOR UPDATE", userID).Scan(&id); err != nil {
				return err
			}
			go func() { _, _, err := d.DeleteOrgMembership(ctx, membershipID); removed <- err }()
			if _, err := awaitWaiter(ctx, d, holder, removed); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, "SELECT id FROM org_memberships WHERE id = $1 FOR UPDATE NOWAIT", membershipID).Scan(&id); err != nil {
				return fmt.Errorf("the removal holds the membership before the user: %w", err)
			}
			// Teams come before users: the removal already holds the team.
			if _, err := d.sql.ExecContext(ctx, "SELECT id FROM teams WHERE id = '"+team.ID+"' FOR UPDATE NOWAIT"); err == nil {
				return errors.New("the removal waits for the user without holding the team")
			}
			go func() { _, _, err := d.DeleteUserAndCleanup(ctx, userID); deleted <- err }()
			return nil
		})
		if err != nil {
			t.Fatalf("holding transaction: %v", err)
		}
		if err := <-removed; err != nil && !errors.Is(err, ErrNotFound) {
			t.Errorf("membership removal: %v", err)
		}
		if err := <-deleted; err != nil {
			t.Errorf("user deletion: %v", err)
		}
	})
}

func TestDeleteOrg_RemovesPIIPolicies(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := piiTestKey()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-gone"})
		other := mustCreateOrg(t, d, CreateOrgParams{Name: "Other", Slug: "pii-stays"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Team", Slug: "pii-gone-team"})
		policy := piipolicy.Policy{Enabled: boolPtr(true), AlwaysMask: []piipolicy.Term{{Term: "Falke", Type: piipolicy.TypeCustom}}}
		put := func(scope, orgID, teamID string) error {
			_, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: scope, OrgID: orgID, TeamID: teamID, Policy: policy})
			return err
		}
		mustPut := func(scope, orgID, teamID string) {
			t.Helper()
			if err := put(scope, orgID, teamID); err != nil {
				t.Fatalf("put %s policy: %v", scope, err)
			}
		}
		// A soft-deleted and a live row per org.
		for _, id := range []string{org.ID, other.ID} {
			mustPut(PIIScopeOrg, id, "")
			if err := d.DeleteOrgPIIPolicy(ctx, id, nil); err != nil {
				t.Fatalf("DeleteOrgPIIPolicy: %v", err)
			}
			mustPut(PIIScopeOrg, id, "")
		}
		mustPut(PIIScopeTeam, org.ID, team.ID)
		before, err := d.LoadPIIPolicySnapshot(ctx, key)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		untouched := snapshotDB(t, d)["pii_policies"]

		if _, err := d.DeleteOrg(ctx, org.ID); err != nil {
			t.Fatalf("DeleteOrg: %v", err)
		}
		// assertEmptied checks that the deleted org keeps three empty rows and
		// the other org's two rows are as they were.
		assertEmptied := func(step string) {
			t.Helper()
			rows := snapshotDB(t, d)["pii_policies"]
			empty := 0
			for id, row := range rows {
				if row["org_id"] != "string:"+org.ID {
					if !maps.Equal(row, untouched[id]) {
						t.Errorf("%s: row of the other org changed: %v", step, row)
					}
					continue
				}
				if row["policy"] == "string:{}" && row["terms_encrypted"] == "<nil>:<nil>" &&
					row["updated_by"] == "<nil>:<nil>" && row["deleted_at"] != "<nil>:<nil>" {
					empty++
				}
			}
			if len(rows) != 5 || empty != 3 {
				t.Errorf("%s: %d rows with %d empty ones, want 5 and 3", step, len(rows), empty)
			}
		}
		assertEmptied("after the deletion")
		after, err := d.LoadPIIPolicySnapshot(ctx, key)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		if after.Version != before.Version+3 || !after.NotOlderThan(before) || len(after.Entries) != 1 {
			t.Errorf("snapshot after deletion = version %d with %d entries, want version %d with 1",
				after.Version, len(after.Entries), before.Version+3)
		}
		if err := put(PIIScopeOrg, org.ID, ""); !errors.Is(err, ErrNotFound) {
			t.Errorf("org policy of a deleted org: err = %v, want ErrNotFound", err)
		}
		if err := put(PIIScopeTeam, org.ID, team.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("team policy of a deleted org: err = %v, want ErrNotFound", err)
		}
		assertEmptied("after the late writes")
	})
}

func TestDeleteTeam_EmptiesPIIPolicies(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := piiTestKey()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-team"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Gone", Slug: "pii-team-gone"})
		kept := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Kept", Slug: "pii-team-kept"})
		policy := piipolicy.Policy{Enabled: boolPtr(true), AlwaysMask: []piipolicy.Term{{Term: "Falke", Type: piipolicy.TypeCustom}}}
		put := func(scope, teamID string) error {
			_, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: scope, OrgID: org.ID, TeamID: teamID, Policy: policy})
			return err
		}
		mustPut := func(scope, teamID string) {
			t.Helper()
			if err := put(scope, teamID); err != nil {
				t.Fatalf("put %s policy: %v", scope, err)
			}
		}
		mustPut(PIIScopeOrg, "")
		mustPut(PIIScopeTeam, kept.ID)
		// A soft-deleted and a live row of the team.
		mustPut(PIIScopeTeam, team.ID)
		if err := d.DeleteTeamPIIPolicy(ctx, team.ID, nil); err != nil {
			t.Fatalf("DeleteTeamPIIPolicy: %v", err)
		}
		mustPut(PIIScopeTeam, team.ID)
		before, err := d.LoadPIIPolicySnapshot(ctx, key)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		untouched := snapshotDB(t, d)["pii_policies"]

		if _, err := d.DeleteTeam(ctx, team.ID); err != nil {
			t.Fatalf("DeleteTeam: %v", err)
		}
		if err := put(PIIScopeTeam, team.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("policy of a deleted team: err = %v, want ErrNotFound", err)
		}
		rows := snapshotDB(t, d)["pii_policies"]
		empty := 0
		for id, row := range rows {
			if row["team_id"] != "string:"+team.ID {
				if !maps.Equal(row, untouched[id]) {
					t.Errorf("another row changed: %v", row)
				}
				continue
			}
			if row["policy"] == "string:{}" && row["terms_encrypted"] == "<nil>:<nil>" &&
				row["updated_by"] == "<nil>:<nil>" && row["deleted_at"] != "<nil>:<nil>" {
				empty++
			}
		}
		if len(rows) != 4 || empty != 2 {
			t.Errorf("%d rows with %d empty ones, want 4 and 2", len(rows), empty)
		}
		after, err := d.LoadPIIPolicySnapshot(ctx, key)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		if after.Version != before.Version+2 || len(after.Entries) != 2 {
			t.Errorf("snapshot = version %d with %d entries, want version %d with 2", after.Version, len(after.Entries), before.Version+2)
		}
	})
}
