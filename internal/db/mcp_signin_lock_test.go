package db

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

// A team joined while an org membership is being removed is left without taking
// its lock: a sign-in on a server of that team holds the team and then waits for
// the org membership, so a lock taken by the removal would deadlock with it.
func TestPostgresOrgMembershipRemovalDoesNotLockALateTeam(t *testing.T) {
	t.Parallel()
	dsn := postgresTestDSN()
	if dsn == "" {
		t.Skip("VOIDLLM_TEST_POSTGRES_DSN is not set")
	}
	d := openMigratedPostgresDB(t, dsn)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "late-team"})
	user := mustCreateUser(t, d, CreateUserParams{Email: "late@example.com", DisplayName: "L"})
	membership, err := d.CreateOrgMembership(ctx, CreateOrgMembershipParams{OrgID: org.ID, UserID: user.ID, Role: "member"})
	if err != nil {
		t.Fatalf("CreateOrgMembership: %v", err)
	}
	team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Late", Slug: "late"})

	// begin opens a transaction that takes the given row lock.
	begin := func(query, arg string) *sql.Tx {
		t.Helper()
		tx, err := d.SQL().BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		var got string
		if err := tx.QueryRowContext(ctx, query, arg).Scan(&got); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return tx
	}

	// Stops the removal at the user row, after it has listed and locked the
	// teams. The lock mode leaves the insert of a membership possible.
	blocker := begin("SELECT id FROM users WHERE id = $1 FOR NO KEY UPDATE", user.ID)
	var blockerPID int
	if err := blocker.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&blockerPID); err != nil {
		t.Fatalf("backend pid: %v", err)
	}
	removeCtx, cancelRemove := context.WithTimeout(ctx, 4*time.Second)
	defer cancelRemove()
	done := make(chan error, 1)
	go func() {
		_, _, err := d.DeleteOrgMembership(removeCtx, membership.ID)
		done <- err
	}()
	if err := awaitBlockedBy(ctx, d, blockerPID, done); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CreateTeamMembership(ctx, CreateTeamMembershipParams{TeamID: team.ID, UserID: user.ID, Role: "member"}); err != nil {
		t.Fatalf("CreateTeamMembership: %v", err)
	}
	// The first lock a sign-in on a server of the new team takes on it.
	signIn := begin("SELECT id FROM teams WHERE id = $1 FOR SHARE", team.ID)
	if err := blocker.Commit(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("removal while a sign-in holds the new team: %v", err)
	}
	var role string
	err = signIn.QueryRowContext(ctx, "SELECT role FROM org_memberships WHERE user_id = $1 AND org_id = $2 FOR SHARE",
		user.ID, org.ID).Scan(&role)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("org membership after the removal: role %q, err %v, want no rows", role, err)
	}
	if n := countRows(t, d, "team_memberships", "user_id", user.ID); n != 0 {
		t.Errorf("%d team memberships left", n)
	}
}

// Sign-in state of a team server needs a membership of the team, unless the
// user is an org admin, and a grant is not stored for a deactivated server.
func TestMCPSignInAccessOnTeamServers(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "team-sign-in"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Team", Slug: "team"})
		user := func(email, role string) string {
			u := mustCreateUser(t, d, CreateUserParams{Email: email, DisplayName: "U"})
			if _, err := d.CreateOrgMembership(ctx, CreateOrgMembershipParams{OrgID: org.ID, UserID: u.ID, Role: role}); err != nil {
				t.Fatalf("CreateOrgMembership: %v", err)
			}
			return u.ID
		}
		member, outsider, admin := user("m@example.com", "member"), user("o@example.com", "member"), user("a@example.com", "org_admin")
		if _, err := d.CreateTeamMembership(ctx, CreateTeamMembershipParams{TeamID: team.ID, UserID: member, Role: "member"}); err != nil {
			t.Fatalf("CreateTeamMembership: %v", err)
		}
		params := orgScopedMCPParams("team-server", org.ID)
		params.TeamID, params.AuthType = &team.ID, "oauth_user"
		srv := mustCreateMCPServer(t, d, params)
		grant := func(userID string) error {
			return d.UpsertMCPUserToken(ctx, MCPUserToken{ServerID: srv.ID, UserID: userID, SignInOrgID: org.ID, AccessTokenEnc: "a"}, srv.OAuthGeneration)
		}
		for name, c := range map[string]struct {
			userID string
			want   error
		}{"member": {member, nil}, "outside the team": {outsider, ErrNotFound}, "org admin": {admin, nil}} {
			if err := grant(c.userID); !errors.Is(err, c.want) {
				t.Errorf("%s: grant err = %v, want %v", name, err, c.want)
			}
			if err := d.CheckMCPSignInAccess(ctx, srv.ID, c.userID, org.ID); !errors.Is(err, c.want) {
				t.Errorf("%s: check err = %v, want %v", name, err, c.want)
			}
		}
		inactive := false
		if _, err := d.UpdateMCPServer(ctx, srv.ID, UpdateMCPServerParams{IsActive: &inactive}); err != nil {
			t.Fatalf("deactivate: %v", err)
		}
		if err := grant(member); !errors.Is(err, ErrNotFound) {
			t.Errorf("grant for a deactivated server: err = %v, want ErrNotFound", err)
		}
	})
}
