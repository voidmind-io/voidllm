package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// TestGuardedTeamAdminChangesKeepOneAdmin demotes (or removes) both admins of a
// team at the same time. The count and the write share one transaction, so
// exactly one change wins and the team keeps an admin. It runs on both dialects.
func TestGuardedTeamAdminChangesKeepOneAdmin(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"demote", "remove"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			forEachDialect(t, func(t *testing.T, d *DB) {
				ctx := context.Background()
				org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "lastadmin-" + op})
				team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "lastadmin-t-" + op})
				var ms []*TeamMembership
				for _, email := range []string{"la-a-" + op + "@example.com", "la-b-" + op + "@example.com"} {
					u := mustCreateUser(t, d, CreateUserParams{Email: email, DisplayName: email})
					ms = append(ms, mustCreateTeamMembership(t, d, CreateTeamMembershipParams{TeamID: team.ID, UserID: u.ID, Role: "team_admin"}))
				}

				// Hold each change inside the guard window until both are there,
				// or give up after a moment: without serialization both see two
				// admins and both succeed; with it the second one only enters
				// after the first committed.
				var (
					mu      sync.Mutex
					arrived int
					both    = make(chan struct{})
				)
				d.guardWindowHook = func() {
					mu.Lock()
					arrived++
					if arrived == len(ms) {
						close(both)
					}
					mu.Unlock()
					select {
					case <-both:
					case <-time.After(400 * time.Millisecond):
					}
				}

				member := "member"
				errs := make([]error, len(ms))
				var wg sync.WaitGroup
				for i, m := range ms {
					wg.Add(1)
					go func() {
						defer wg.Done()
						if op == "demote" {
							_, errs[i] = d.UpdateTeamMembership(ctx, m.ID, UpdateTeamMembershipParams{Role: &member, KeepLastAdmin: true})
							return
						}
						_, errs[i] = d.DeleteTeamMembershipAndRevokeKeys(ctx, m.ID, m.UserID, team.ID, true)
					}()
				}
				wg.Wait()

				refused := 0
				for _, err := range errs {
					switch {
					case err == nil:
					case errors.Is(err, ErrLastTeamAdmin):
						refused++
					default:
						t.Fatalf("unexpected error: %v", err)
					}
				}
				var admins int
				if err := d.sql.QueryRowContext(ctx,
					"SELECT COUNT(*) FROM team_memberships WHERE team_id = "+d.dialect.Placeholder(1)+" AND role = 'team_admin'",
					team.ID).Scan(&admins); err != nil {
					t.Fatalf("count admins: %v", err)
				}
				if admins != 1 || refused != 1 {
					t.Errorf("admins left = %d, refused = %d, want 1 and 1", admins, refused)
				}
			})
		})
	}
}

// TestGuardedTeamAdminChangesOnlyProtectAdmins checks that members can always
// be demoted or removed, that an unguarded change ignores the rule, and that a
// promotion is never blocked.
func TestGuardedTeamAdminChangesOnlyProtectAdmins(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "lastadmin-misc"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "lastadmin-misc-t"})
		adm := mustCreateUser(t, d, CreateUserParams{Email: "la-misc-a@example.com", DisplayName: "A"})
		mem := mustCreateUser(t, d, CreateUserParams{Email: "la-misc-m@example.com", DisplayName: "M"})
		am := mustCreateTeamMembership(t, d, CreateTeamMembershipParams{TeamID: team.ID, UserID: adm.ID, Role: "team_admin"})
		mm := mustCreateTeamMembership(t, d, CreateTeamMembershipParams{TeamID: team.ID, UserID: mem.ID, Role: "member"})

		member, admin := "member", "team_admin"
		if _, err := d.UpdateTeamMembership(ctx, mm.ID, UpdateTeamMembershipParams{Role: &member, KeepLastAdmin: true}); err != nil {
			t.Errorf("re-sending a member role: %v", err)
		}
		if _, err := d.UpdateTeamMembership(ctx, am.ID, UpdateTeamMembershipParams{Role: &member, KeepLastAdmin: true}); !errors.Is(err, ErrLastTeamAdmin) {
			t.Errorf("demoting the only admin: error = %v, want ErrLastTeamAdmin", err)
		}
		if _, err := d.UpdateTeamMembership(ctx, mm.ID, UpdateTeamMembershipParams{Role: &admin, KeepLastAdmin: true}); err != nil {
			t.Errorf("promoting a member: %v", err)
		}
		if _, err := d.UpdateTeamMembership(ctx, am.ID, UpdateTeamMembershipParams{Role: &member}); err != nil {
			t.Errorf("unguarded demotion: %v", err)
		}
		if _, err := d.DeleteTeamMembershipAndRevokeKeys(ctx, "missing", adm.ID, team.ID, true); !errors.Is(err, ErrNotFound) {
			t.Errorf("guarded delete of a missing membership: error = %v, want ErrNotFound", err)
		}
	})
}

// TestUnguardedTeamAdminChangeTakesTheTeamLock checks on PostgreSQL that an org
// admin's demotion, which skips the last-admin rule, still waits for the team
// lock, so it serializes with guarded changes. SQLite has one writer and no
// row locks, so only PostgreSQL runs it.
func TestUnguardedTeamAdminChangeTakesTheTeamLock(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		if _, ok := d.dialect.(PostgresDialect); !ok {
			t.Skip("row locks exist on PostgreSQL only")
		}
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "lock-o"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "lock-t"})
		u := mustCreateUser(t, d, CreateUserParams{Email: "lock-u@example.com", DisplayName: "U"})
		m := mustCreateTeamMembership(t, d, CreateTeamMembershipParams{TeamID: team.ID, UserID: u.ID, Role: "team_admin"})

		tx, err := d.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := d.lockTeam(ctx, tx, team.ID); err != nil {
			t.Fatalf("lock: %v", err)
		}

		member := "member"
		done := make(chan error, 1)
		go func() {
			_, err := d.UpdateTeamMembership(ctx, m.ID, UpdateTeamMembershipParams{Role: &member})
			done <- err
		}()
		select {
		case err := <-done:
			t.Fatalf("unguarded demotion finished while the team was locked: %v", err)
		case <-time.After(400 * time.Millisecond):
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("unguarded demotion after unlock: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("unguarded demotion did not finish after the lock was released")
		}
	})
}
