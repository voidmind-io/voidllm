package db

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"
)

// removalRace is a member of an org whose removal is stopped after it has
// listed and locked the member's teams; the member then joins late.
type removalRace struct {
	t                *testing.T
	ctx              context.Context
	d                *DB
	orgID, userID    string
	lateID, serverID string
	lateMember       *TeamMembership
	release          func()
	done             chan error
	revoked          []string
}

// begin opens a transaction that takes the row lock of query and returns it
// with its backend pid.
func (r *removalRace) begin(query, arg string) (*sql.Tx, int) {
	r.t.Helper()
	tx, err := r.d.SQL().BeginTx(r.ctx, nil)
	if err != nil {
		r.t.Fatalf("begin: %v", err)
	}
	r.t.Cleanup(func() { _ = tx.Rollback() })
	var got string
	if err := tx.QueryRowContext(r.ctx, query, arg).Scan(&got); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	var pid int
	if err := tx.QueryRowContext(r.ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		r.t.Fatalf("backend pid: %v", err)
	}
	return tx, pid
}

// newRemovalRace starts the removal, stops it at the user row and lets the
// user join a team in role. The lock mode on the user row leaves inserts that
// reference the user possible. release lets the removal continue.
func newRemovalRace(t *testing.T, role string) *removalRace {
	t.Helper()
	dsn := postgresTestDSN()
	if dsn == "" {
		t.Skip("VOIDLLM_TEST_POSTGRES_DSN is not set")
	}
	d := openMigratedPostgresDB(t, dsn)
	// The holding transactions, the removal, the write under test and the
	// query that watches them.
	d.SQL().SetMaxOpenConns(8)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	r := &removalRace{t: t, ctx: ctx, d: d, done: make(chan error, 1)}
	org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "race"})
	user := mustCreateUser(t, d, CreateUserParams{Email: "race@example.com", DisplayName: "R"})
	membership, err := d.CreateOrgMembership(ctx, CreateOrgMembershipParams{OrgID: org.ID, UserID: user.ID, Role: "member"})
	if err != nil {
		t.Fatalf("CreateOrgMembership: %v", err)
	}
	r.orgID, r.userID = org.ID, user.ID
	r.lateID = mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Late", Slug: "late"}).ID
	r.serverID = mustCreateMCPServer(t, d, orgScopedMCPParams("org-server", org.ID)).ID

	blocker, pid := r.begin("SELECT id FROM users WHERE id = $1 FOR NO KEY UPDATE", user.ID)
	go func() {
		revoked, _, err := d.DeleteOrgMembership(ctx, membership.ID)
		r.revoked = revoked
		r.done <- err
	}()
	if err := awaitBlockedBy(ctx, d, pid, r.done); err != nil {
		t.Fatal(err)
	}
	r.lateMember, err = d.CreateTeamMembership(ctx, CreateTeamMembershipParams{TeamID: r.lateID, UserID: user.ID, Role: role})
	if err != nil {
		t.Fatalf("CreateTeamMembership: %v", err)
	}
	r.release = func() {
		if err := blocker.Commit(); err != nil {
			t.Fatalf("release: %v", err)
		}
	}
	return r
}

// removed waits for the removal and checks that nothing of the member is left.
func (r *removalRace) removed() {
	r.t.Helper()
	if err := <-r.done; err != nil {
		r.t.Fatalf("removal: %v", err)
	}
	for _, table := range []string{"org_memberships", "team_memberships"} {
		if n := countRows(r.t, r.d, table, "user_id", r.userID); n != 0 {
			r.t.Errorf("%d rows left in %s", n, table)
		}
	}
}

// The removal starts over when a team was joined, and takes that team's lock
// before it touches the org membership: a sign-in holding the team can still
// read the membership, so the two cannot deadlock.
func TestPostgresOrgMembershipRemovalStartsOverForALateTeam(t *testing.T) {
	t.Parallel()
	r := newRemovalRace(t, "member")
	signIn, pid := r.begin("SELECT id FROM teams WHERE id = $1 FOR SHARE", r.lateID)
	r.release()
	if err := awaitBlockedBy(r.ctx, r.d, pid, r.done); err != nil {
		t.Fatal(err)
	}
	var role string
	if err := signIn.QueryRowContext(r.ctx, "SELECT role FROM org_memberships WHERE user_id = $1 AND org_id = $2 FOR SHARE",
		r.userID, r.orgID).Scan(&role); err != nil {
		t.Fatalf("org membership while the removal waits for the team: %v", err)
	}
	if err := signIn.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	r.removed()
}

// A guarded demotion of the other admin of a late team waits for the removal
// and then sees that the member who left no longer counts.
func TestPostgresOrgMembershipRemovalKeepsTheLastTeamAdminGuard(t *testing.T) {
	t.Parallel()
	r := newRemovalRace(t, "team_admin")
	other := mustCreateUser(t, r.d, CreateUserParams{Email: "other@example.com", DisplayName: "O"})
	otherMember, err := r.d.CreateTeamMembership(r.ctx, CreateTeamMembershipParams{TeamID: r.lateID, UserID: other.ID, Role: "team_admin"})
	if err != nil {
		t.Fatalf("CreateTeamMembership: %v", err)
	}
	// Stops the removal before it commits, after the memberships are deleted.
	server, serverPID := r.begin("SELECT id FROM mcp_servers WHERE id = $1 FOR UPDATE", r.serverID)
	r.release()
	if err := awaitBlockedBy(r.ctx, r.d, serverPID, r.done); err != nil {
		t.Fatal(err)
	}
	var removalPID int
	if err := r.d.SQL().QueryRowContext(r.ctx,
		"SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))", serverPID).Scan(&removalPID); err != nil {
		t.Fatalf("removal pid: %v", err)
	}
	demoted := make(chan error, 1)
	go func() {
		member := "member"
		_, err := r.d.UpdateTeamMembership(r.ctx, otherMember.ID, UpdateTeamMembershipParams{Role: &member, KeepLastAdmin: true})
		demoted <- err
	}()
	if err := awaitBlockedBy(r.ctx, r.d, removalPID, demoted); err != nil {
		t.Errorf("demotion during the removal: %v", err)
		demoted <- nil
	}
	if err := server.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	r.removed()
	if err := <-demoted; !errors.Is(err, ErrLastTeamAdmin) {
		t.Errorf("demotion of the last admin: err = %v, want ErrLastTeamAdmin", err)
	}
}

// The removal waits for a key insert of a late team that has not committed yet
// and revokes the key.
func TestPostgresOrgMembershipRemovalRevokesAKeyBeingInserted(t *testing.T) {
	t.Parallel()
	r := newRemovalRace(t, "member")
	insert, err := r.d.SQL().BeginTx(r.ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = insert.Rollback() })
	if _, err := insert.ExecContext(r.ctx, "INSERT INTO api_keys (id, key_hash, key_hint, key_type, name, org_id, team_id, user_id, created_by, created_at, updated_at)"+
		" VALUES ('late-key', 'late-hash', 'vl', 'user_key', 'late', $1, $2, $3, $3, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)",
		r.orgID, r.lateID, r.userID); err != nil {
		t.Fatalf("insert key: %v", err)
	}
	var pid int
	if err := insert.QueryRowContext(r.ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("backend pid: %v", err)
	}
	r.release()
	if err := awaitBlockedBy(r.ctx, r.d, pid, r.done); err != nil {
		t.Errorf("removal during the key insert: %v", err)
		r.done <- nil
	}
	if err := insert.Commit(); err != nil {
		t.Fatalf("commit key: %v", err)
	}
	r.removed()
	var live int
	if err := r.d.SQL().QueryRowContext(r.ctx, "SELECT COUNT(*) FROM api_keys WHERE id = 'late-key' AND deleted_at IS NULL").Scan(&live); err != nil {
		t.Fatalf("count keys: %v", err)
	}
	if live != 0 || !slices.Contains(r.revoked, "late-hash") {
		t.Errorf("live keys = %d, revoked = %v, want the late key revoked", live, r.revoked)
	}
}

// Sign-in state of a team server needs a membership of the team, unless the
// user is an org admin, and neither a state nor a grant is stored for a
// deactivated server.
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
		state := func(hash string) error {
			_, err := d.CreateMCPOAuthState(ctx, hash, MCPOAuthState{ServerID: srv.ID, UserID: member, OrgID: org.ID, CodeVerifierEnc: "v"},
				time.Now().Add(time.Minute), srv.OAuthGeneration)
			return err
		}
		if err := state("while-active"); err != nil {
			t.Errorf("state for an active server: %v", err)
		}
		inactive := false
		if _, err := d.UpdateMCPServer(ctx, srv.ID, UpdateMCPServerParams{IsActive: &inactive}); err != nil {
			t.Fatalf("deactivate: %v", err)
		}
		if err := grant(member); !errors.Is(err, ErrNotFound) {
			t.Errorf("grant for a deactivated server: err = %v, want ErrNotFound", err)
		}
		if err := state("while-inactive"); !errors.Is(err, ErrNotFound) {
			t.Errorf("state for a deactivated server: err = %v, want ErrNotFound", err)
		}
	})
}
