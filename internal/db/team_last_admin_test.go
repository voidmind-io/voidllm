package db

import (
	"context"
	"errors"
	"sync"
	"testing"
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
