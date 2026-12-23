package db

import (
	"context"
	"errors"
	"testing"
)

// teamRoleOf returns the role of a user in a team, or "" when the user is not
// a member.
func teamRoleOf(t *testing.T, d *DB, userID, teamID string) string {
	t.Helper()
	role, err := d.GetTeamMemberRole(context.Background(), userID, teamID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ""
		}
		t.Fatalf("GetTeamMemberRole(%s, %s): %v", userID, teamID, err)
	}
	return role
}

// orgRoleOf returns the org membership role of a user.
func orgRoleOf(t *testing.T, d *DB, userID, orgID string) string {
	t.Helper()
	role, err := d.GetOrgMembershipRole(context.Background(), userID, orgID)
	if err != nil {
		t.Fatalf("GetOrgMembershipRole(%s, %s): %v", userID, orgID, err)
	}
	return role
}

// TestMigration0037_PromotesLegacyOrgTeamAdmins runs the 0037 data migration
// against rows in the legacy shape and checks that legacy org-level team admins
// become team admins in their teams of that org, nobody loses access, and no
// org membership keeps the retired team_admin role.
func TestMigration0037_PromotesLegacyOrgTeamAdmins(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()

		org1 := mustCreateOrg(t, d, CreateOrgParams{Name: "O1", Slug: "m37-o1"})
		org2 := mustCreateOrg(t, d, CreateOrgParams{Name: "O2", Slug: "m37-o2"})
		t1 := mustCreateTeam(t, d, CreateTeamParams{OrgID: org1.ID, Name: "T1", Slug: "m37-t1"})
		t2 := mustCreateTeam(t, d, CreateTeamParams{OrgID: org1.ID, Name: "T2", Slug: "m37-t2"})
		t3 := mustCreateTeam(t, d, CreateTeamParams{OrgID: org1.ID, Name: "T3", Slug: "m37-t3"})
		gone := mustCreateTeam(t, d, CreateTeamParams{OrgID: org1.ID, Name: "Gone", Slug: "m37-gone"})
		deadOrg := mustCreateOrg(t, d, CreateOrgParams{Name: "Dead", Slug: "m37-dead"})
		deadOrgTeam := mustCreateTeam(t, d, CreateTeamParams{OrgID: deadOrg.ID, Name: "DeadTeam", Slug: "m37-dead-team"})
		foreign := mustCreateTeam(t, d, CreateTeamParams{OrgID: org2.ID, Name: "Foreign", Slug: "m37-foreign"})

		mkUser := func(email string) *User {
			return mustCreateUser(t, d, CreateUserParams{Email: email, DisplayName: email})
		}
		legacy := mkUser("m37-legacy@example.com")
		plain := mkUser("m37-plain@example.com")
		boss := mkUser("m37-boss@example.com")
		lonely := mkUser("m37-lonely@example.com")

		mkOrg := func(orgID, userID, role string) {
			t.Helper()
			if _, err := d.CreateOrgMembership(ctx, CreateOrgMembershipParams{OrgID: orgID, UserID: userID, Role: role}); err != nil {
				t.Fatalf("CreateOrgMembership(%s, %s, %s): %v", orgID, userID, role, err)
			}
		}
		mkTeam := func(teamID, userID, role string) {
			t.Helper()
			mustCreateTeamMembership(t, d, CreateTeamMembershipParams{TeamID: teamID, UserID: userID, Role: role})
		}

		mkOrg(org1.ID, legacy.ID, "team_admin")
		mkOrg(org2.ID, legacy.ID, "member")
		mkOrg(org1.ID, plain.ID, "member")
		mkOrg(org1.ID, boss.ID, "org_admin")
		mkOrg(org1.ID, lonely.ID, "team_admin")

		mkTeam(t1.ID, legacy.ID, "member")
		mkTeam(t2.ID, legacy.ID, "team_admin")
		mkTeam(gone.ID, legacy.ID, "member")
		mkTeam(foreign.ID, legacy.ID, "member")
		mkOrg(deadOrg.ID, legacy.ID, "team_admin")
		mkTeam(deadOrgTeam.ID, legacy.ID, "member")
		// A dormant team_admin row of a person whose org role is member: the
		// migration leaves it alone and it becomes effective, as intended.
		dormant := mkUser("m37-dormant@example.com")
		mkOrg(org1.ID, dormant.ID, "member")
		mkTeam(t3.ID, dormant.ID, "team_admin")
		mkTeam(t1.ID, plain.ID, "member")
		mkTeam(t1.ID, boss.ID, "member")
		mkTeam(t3.ID, boss.ID, "member")

		if _, err := d.DeleteTeam(ctx, gone.ID); err != nil {
			t.Fatalf("DeleteTeam: %v", err)
		}
		if _, err := d.DeleteOrg(ctx, deadOrg.ID); err != nil {
			t.Fatalf("DeleteOrg: %v", err)
		}

		content, err := migrationsFS.ReadFile("migrations/0037_team_admin_per_team.up.sql")
		if err != nil {
			t.Fatalf("read migration: %v", err)
		}
		// Running the migration twice proves it is safe to repeat.
		for range 2 {
			if _, err := d.sql.ExecContext(ctx, string(content)); err != nil {
				t.Fatalf("run 0037: %v", err)
			}
		}

		wantTeam := []struct {
			name         string
			user, team   string
			wantTeamRole string
		}{
			{"legacy admin in an org team", legacy.ID, t1.ID, "team_admin"},
			{"legacy admin keeps a team_admin role", legacy.ID, t2.ID, "team_admin"},
			{"legacy admin is not added to teams it was not in", legacy.ID, t3.ID, ""},
			{"deleted teams are not touched", legacy.ID, gone.ID, "member"},
			{"teams of another org are not touched", legacy.ID, foreign.ID, "member"},
			{"teams of a soft-deleted org are not touched", legacy.ID, deadOrgTeam.ID, "member"},
			{"a dormant team_admin row stays and is effective", dormant.ID, t3.ID, "team_admin"},
			{"plain member stays member", plain.ID, t1.ID, "member"},
			{"org admin team role stays member", boss.ID, t1.ID, "member"},
		}
		for _, tc := range wantTeam {
			if got := teamRoleOf(t, d, tc.user, tc.team); got != tc.wantTeamRole {
				t.Errorf("%s: team role = %q, want %q", tc.name, got, tc.wantTeamRole)
			}
		}

		wantOrg := []struct {
			name      string
			user, org string
			want      string
		}{
			{"legacy org team_admin becomes member", legacy.ID, org1.ID, "member"},
			{"legacy admin without teams becomes member", lonely.ID, org1.ID, "member"},
			{"other org role untouched", legacy.ID, org2.ID, "member"},
			{"org admin untouched", boss.ID, org1.ID, "org_admin"},
			{"plain member untouched", plain.ID, org1.ID, "member"},
		}
		for _, tc := range wantOrg {
			if got := orgRoleOf(t, d, tc.user, tc.org); got != tc.want {
				t.Errorf("%s: org role = %q, want %q", tc.name, got, tc.want)
			}
		}

		var left int
		if err := d.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM org_memberships WHERE role = 'team_admin'").Scan(&left); err != nil {
			t.Fatalf("count legacy org roles: %v", err)
		}
		if left != 0 {
			t.Errorf("org memberships with role team_admin = %d, want 0", left)
		}
	})
}
