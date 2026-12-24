package app

import (
	"slices"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp"
)

// TestCodeModeServers_NotWidenedByManageView pins the exact set of servers Code
// Mode may use: servers that only the management view lists (inactive ones and
// other teams' servers) must never appear.
func TestCodeModeServers_NotWidenedByManageView(t *testing.T) {
	t.Parallel()

	database := openTestDBForSchemaTests(t)
	ctx := t.Context()

	org, err := database.CreateOrg(ctx, db.CreateOrgParams{Name: "CM Manage", Slug: "cm-manage"})
	if err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}
	mkTeam := func(slug string) string {
		team, err := database.CreateTeam(ctx, db.CreateTeamParams{OrgID: org.ID, Name: slug, Slug: slug})
		if err != nil {
			t.Fatalf("CreateTeam: %v", err)
		}
		return team.ID
	}
	team1, team2 := mkTeam("cm-t1"), mkTeam("cm-t2")
	user, err := database.CreateUser(ctx, db.CreateUserParams{Email: "cm@example.com", DisplayName: "cm", AuthProvider: "local"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := database.CreateOrgMembership(ctx, db.CreateOrgMembershipParams{OrgID: org.ID, UserID: user.ID, Role: auth.RoleOrgAdmin}); err != nil {
		t.Fatalf("CreateOrgMembership: %v", err)
	}
	if _, err := database.CreateTeamMembership(ctx, db.CreateTeamMembershipParams{TeamID: team1, UserID: user.ID, Role: auth.RoleTeamAdmin}); err != nil {
		t.Fatalf("CreateTeamMembership: %v", err)
	}

	enabled := true
	var globals []string
	mk := func(alias string, orgID, teamID, ownerID *string, active bool) {
		s, err := database.CreateMCPServer(ctx, db.CreateMCPServerParams{
			Name: alias, Alias: alias, URL: "https://example.com", AuthType: "none",
			OrgID: orgID, TeamID: teamID, OwnerUserID: ownerID, CodeModeEnabled: &enabled,
		})
		if err != nil {
			t.Fatalf("CreateMCPServer %s: %v", alias, err)
		}
		if orgID == nil {
			globals = append(globals, s.ID)
		}
		if !active {
			if _, err := database.UpdateMCPServer(ctx, s.ID, db.UpdateMCPServerParams{IsActive: &active}); err != nil {
				t.Fatalf("deactivate %s: %v", alias, err)
			}
		}
	}
	mk("global-on", nil, nil, nil, true)
	mk("global-off", nil, nil, nil, false)
	mk("org-on", &org.ID, nil, nil, true)
	mk("org-off", &org.ID, nil, nil, false)
	mk("t1-on", &org.ID, &team1, nil, true)
	mk("t1-off", &org.ID, &team1, nil, false)
	mk("t2-on", &org.ID, &team2, nil, true)
	mk("mine-on", &org.ID, nil, &user.ID, true)
	mk("mine-off", &org.ID, nil, &user.ID, false)
	if err := database.SetOrgMCPAccess(ctx, org.ID, globals); err != nil {
		t.Fatalf("SetOrgMCPAccess: %v", err)
	}

	svc := &codeModeService{db: database, log: newDiscardLogger()}

	tests := []struct {
		name string
		id   mcp.KeyIdentity
		want []string
	}{
		{"org admin without team key", mcp.KeyIdentity{OrgID: org.ID, UserID: user.ID, Role: auth.RoleOrgAdmin},
			[]string{"global-on", "mine-on", "org-on"}},
		{"team key of the user", mcp.KeyIdentity{OrgID: org.ID, TeamID: team1, UserID: user.ID, Role: auth.RoleMember},
			[]string{"global-on", "mine-on", "org-on", "t1-on"}},
		{"service account", mcp.KeyIdentity{OrgID: org.ID, Role: auth.RoleMember},
			[]string{"global-on", "org-on"}},
		{"team key without user", mcp.KeyIdentity{OrgID: org.ID, TeamID: team2, Role: auth.RoleMember},
			[]string{"global-on", "org-on", "t2-on"}},
	}
	for _, tc := range tests {
		servers, err := svc.accessibleServers(ctxWithIdentity(tc.id), true)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := make([]string, len(servers))
		for i, s := range servers {
			got[i] = s.Alias
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
