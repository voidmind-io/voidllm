package db

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// TestTeamRoleQueries covers the per-team role lookups on both dialects.
func TestTeamRoleQueries(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "trq-o"})
		other := mustCreateOrg(t, d, CreateOrgParams{Name: "O2", Slug: "trq-o2"})
		a := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "A", Slug: "trq-a"})
		b := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "B", Slug: "trq-b"})
		c := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "C", Slug: "trq-c"})
		gone := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Gone", Slug: "trq-gone"})
		foreign := mustCreateTeam(t, d, CreateTeamParams{OrgID: other.ID, Name: "F", Slug: "trq-f"})
		u := mustCreateUser(t, d, CreateUserParams{Email: "trq-u@example.com", DisplayName: "U"})
		v := mustCreateUser(t, d, CreateUserParams{Email: "trq-v@example.com", DisplayName: "V"})

		for _, m := range []CreateTeamMembershipParams{
			{TeamID: a.ID, UserID: u.ID, Role: "team_admin"},
			{TeamID: b.ID, UserID: u.ID, Role: "member"},
			{TeamID: gone.ID, UserID: u.ID, Role: "team_admin"},
			{TeamID: foreign.ID, UserID: u.ID, Role: "team_admin"},
			{TeamID: a.ID, UserID: v.ID, Role: "team_admin"},
		} {
			mustCreateTeamMembership(t, d, m)
		}
		if _, err := d.DeleteTeam(ctx, gone.ID); err != nil {
			t.Fatalf("DeleteTeam: %v", err)
		}

		if got, err := d.GetTeamMemberRole(ctx, u.ID, a.ID); err != nil || got != "team_admin" {
			t.Errorf("GetTeamMemberRole(a) = %q, %v, want team_admin", got, err)
		}
		if got, err := d.GetTeamMemberRole(ctx, u.ID, b.ID); err != nil || got != "member" {
			t.Errorf("GetTeamMemberRole(b) = %q, %v, want member", got, err)
		}
		if _, err := d.GetTeamMemberRole(ctx, u.ID, c.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("GetTeamMemberRole(no membership) error = %v, want ErrNotFound", err)
		}

		ids, err := d.ListAdminTeamIDs(ctx, u.ID, org.ID)
		if err != nil {
			t.Fatalf("ListAdminTeamIDs: %v", err)
		}
		if want := []string{a.ID}; !reflect.DeepEqual(ids, want) {
			t.Errorf("ListAdminTeamIDs = %v, want %v (member roles, deleted and foreign teams excluded)", ids, want)
		}

		if n, err := d.CountDistinctTeamMembers(ctx, []string{a.ID, b.ID}); err != nil || n != 2 {
			t.Errorf("CountDistinctTeamMembers(a, b) = %d, %v, want 2 (u and v, u counted once)", n, err)
		}
		if n, err := d.CountDistinctTeamMembers(ctx, nil); err != nil || n != 0 {
			t.Errorf("CountDistinctTeamMembers(none) = %d, %v, want 0", n, err)
		}

		roles, err := d.ListUserTeamRoles(ctx, u.ID, org.ID)
		if err != nil {
			t.Fatalf("ListUserTeamRoles: %v", err)
		}
		want := []UserTeamRole{{TeamID: a.ID, Name: "A", Role: "team_admin"}, {TeamID: b.ID, Name: "B", Role: "member"}}
		if !reflect.DeepEqual(roles, want) {
			t.Errorf("ListUserTeamRoles = %v, want %v", roles, want)
		}
	})
}
