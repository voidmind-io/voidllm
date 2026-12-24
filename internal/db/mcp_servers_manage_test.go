package db

import (
	"context"
	"slices"
	"testing"
)

// TestListMCPServersForManagement runs the management query on every dialect
// against servers of each scope, active and inactive.
func TestListMCPServersForManagement(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()

		org, err := d.CreateOrg(ctx, CreateOrgParams{Name: "Manage", Slug: "manage"})
		if err != nil {
			t.Fatalf("CreateOrg: %v", err)
		}
		other, err := d.CreateOrg(ctx, CreateOrgParams{Name: "Other", Slug: "manage-other"})
		if err != nil {
			t.Fatalf("CreateOrg: %v", err)
		}
		mkTeam := func(orgID, slug string) string {
			team, err := d.CreateTeam(ctx, CreateTeamParams{OrgID: orgID, Name: slug, Slug: slug})
			if err != nil {
				t.Fatalf("CreateTeam %s: %v", slug, err)
			}
			return team.ID
		}
		team1, team2 := mkTeam(org.ID, "t1"), mkTeam(org.ID, "t2")
		gone, otherTeam := mkTeam(org.ID, "gone"), mkTeam(other.ID, "o1")

		mkUser := func(email, orgID string) string {
			u, err := d.CreateUser(ctx, CreateUserParams{Email: email, DisplayName: email, AuthProvider: "local"})
			if err != nil {
				t.Fatalf("CreateUser %s: %v", email, err)
			}
			if _, err := d.CreateOrgMembership(ctx, CreateOrgMembershipParams{OrgID: orgID, UserID: u.ID, Role: "member"}); err != nil {
				t.Fatalf("CreateOrgMembership %s: %v", email, err)
			}
			return u.ID
		}
		me, you := mkUser("me@example.com", org.ID), mkUser("you@example.com", org.ID)
		for _, teamID := range []string{team1, team2} {
			if _, err := d.CreateTeamMembership(ctx, CreateTeamMembershipParams{TeamID: teamID, UserID: me, Role: "member"}); err != nil {
				t.Fatalf("CreateTeamMembership: %v", err)
			}
		}

		mk := func(alias string, orgID, teamID, ownerID *string, active bool) {
			s, err := d.CreateMCPServer(ctx, CreateMCPServerParams{
				Name: alias, Alias: alias, URL: "https://example.com", AuthType: "none",
				OrgID: orgID, TeamID: teamID, OwnerUserID: ownerID,
			})
			if err != nil {
				t.Fatalf("CreateMCPServer %s: %v", alias, err)
			}
			if !active {
				if _, err := d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{IsActive: &active}); err != nil {
					t.Fatalf("deactivate %s: %v", alias, err)
				}
			}
		}
		for _, active := range []bool{true, false} {
			suffix := "-on"
			if !active {
				suffix = "-off"
			}
			mk("global"+suffix, nil, nil, nil, active)
			mk("org"+suffix, &org.ID, nil, nil, active)
			mk("team1"+suffix, &org.ID, &team1, nil, active)
			mk("team2"+suffix, &org.ID, &team2, nil, active)
			mk("mine"+suffix, &org.ID, nil, &me, active)
			mk("yours"+suffix, &org.ID, nil, &you, active)
			mk("other"+suffix, &other.ID, nil, nil, active)
			mk("otherteam"+suffix, &other.ID, &otherTeam, nil, active)
		}
		// An inconsistent row: the team belongs to another org than the server.
		mk("crossed-on", &org.ID, &otherTeam, nil, true)
		mk("goneteam-on", &org.ID, &gone, nil, true)
		if _, err := d.SQL().ExecContext(ctx,
			"UPDATE teams SET deleted_at = CURRENT_TIMESTAMP WHERE id = "+d.Dialect().Placeholder(1), gone); err != nil {
			t.Fatalf("delete team: %v", err)
		}

		tests := []struct {
			name   string
			filter MCPServerManageFilter
			want   []string
		}{
			{"global only", MCPServerManageFilter{}, []string{"global-on"}},
			{"global with inactive", MCPServerManageFilter{InactiveGlobal: true}, []string{"global-off", "global-on"}},
			{"no user", MCPServerManageFilter{OrgID: org.ID}, []string{"global-on", "org-on"}},
			{"team member", MCPServerManageFilter{OrgID: org.ID, UserID: me},
				[]string{"global-on", "mine-off", "mine-on", "org-on", "team1-on", "team2-on"}},
			{"key bound to one of two teams", MCPServerManageFilter{OrgID: org.ID, UserID: me, BoundTeamID: team1},
				[]string{"global-on", "mine-off", "mine-on", "org-on", "team1-on"}},
			{"other org", MCPServerManageFilter{OrgID: other.ID, OrgManager: true},
				[]string{"global-on", "other-off", "other-on", "otherteam-off", "otherteam-on"}},
			{"team admin", MCPServerManageFilter{OrgID: org.ID, UserID: me, AdminTeamIDs: []string{team1}},
				[]string{"global-on", "mine-off", "mine-on", "org-on", "team1-off", "team1-on", "team2-on"}},
			{"two admin teams", MCPServerManageFilter{OrgID: org.ID, UserID: me, AdminTeamIDs: []string{team1, team2}},
				[]string{"global-on", "mine-off", "mine-on", "org-on", "team1-off", "team1-on", "team2-off", "team2-on"}},
			{"admin team of another org", MCPServerManageFilter{OrgID: org.ID, UserID: you, AdminTeamIDs: []string{otherTeam, gone}},
				[]string{"global-on", "org-on", "yours-off", "yours-on"}},
			{"org manager", MCPServerManageFilter{OrgID: org.ID, UserID: me, OrgManager: true, AdminTeamIDs: []string{team1}},
				[]string{"global-on", "mine-off", "mine-on", "org-off", "org-on", "team1-off", "team1-on", "team2-off", "team2-on"}},
		}
		for _, tc := range tests {
			servers, err := d.ListMCPServersForManagement(ctx, tc.filter)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			got := make([]string, len(servers))
			for i, s := range servers {
				got[i] = s.Alias
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
			}
		}
	})
}
