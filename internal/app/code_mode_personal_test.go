package app

// Isolation matrix for personal (user-scoped) MCP servers across every Code
// Mode surface: accessibleServers (list_servers, search_tools, execute_code
// all derive from it), its in-memory mirror (codeModeAccessChecker, live and
// snapshot) and the alias shadowing rule. Built against a real SQLite DB.

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

func TestCodeModePersonalServers_IsolationMatrix(t *testing.T) {
	t.Parallel()

	database := openTestDBForSchemaTests(t)
	ctx := context.Background()

	org1, err := database.CreateOrg(ctx, db.CreateOrgParams{Name: "Personal Org 1", Slug: "personal-org-1"})
	if err != nil {
		t.Fatalf("CreateOrg org1: %v", err)
	}
	org2, err := database.CreateOrg(ctx, db.CreateOrgParams{Name: "Personal Org 2", Slug: "personal-org-2"})
	if err != nil {
		t.Fatalf("CreateOrg org2: %v", err)
	}
	team1, err := database.CreateTeam(ctx, db.CreateTeamParams{OrgID: org1.ID, Name: "Personal Team", Slug: "personal-team-1"})
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	mkUser := func(email, orgID, role string) *db.User {
		u, uerr := database.CreateUser(ctx, db.CreateUserParams{Email: email, DisplayName: email, AuthProvider: "local"})
		if uerr != nil {
			t.Fatalf("CreateUser %s: %v", email, uerr)
		}
		if _, merr := database.CreateOrgMembership(ctx, db.CreateOrgMembershipParams{OrgID: orgID, UserID: u.ID, Role: role}); merr != nil {
			t.Fatalf("CreateOrgMembership %s: %v", email, merr)
		}
		return u
	}
	owner := mkUser("owner@example.com", org1.ID, auth.RoleMember)
	other := mkUser("other@example.com", org1.ID, auth.RoleMember)
	admin := mkUser("admin@example.com", org1.ID, auth.RoleOrgAdmin)
	outsider := mkUser("outsider@example.com", org2.ID, auth.RoleMember)

	enabled := true
	mk := func(alias string, ownerID *string, orgID string) db.MCPServer {
		p := db.CreateMCPServerParams{
			Name: alias, Alias: alias, URL: "https://" + alias + ".example.com", AuthType: "none",
			OrgID: &orgID, OwnerUserID: ownerID, CodeModeEnabled: &enabled,
		}
		sv, cerr := database.CreateMCPServer(ctx, p)
		if cerr != nil {
			t.Fatalf("CreateMCPServer %s: %v", alias, cerr)
		}
		return *sv
	}
	orgShared := mk("shared", nil, org1.ID)
	personalShared := mk("shared", &owner.ID, org1.ID)
	mine := mk("mine", &owner.ID, org1.ID)
	theirs := mk("theirs", &other.ID, org1.ID)

	all, err := database.LoadAllActiveMCPServers(ctx)
	if err != nil {
		t.Fatalf("LoadAllActiveMCPServers: %v", err)
	}
	serverCache := proxy.NewMCPServerCache()
	serverCache.LoadAll(all)
	accessCache := proxy.NewMCPAccessCache()
	checker := codeModeAccessChecker(serverCache, accessCache)

	toolNames := map[string]string{
		orgShared.ID: "org_shared_tool", personalShared.ID: "personal_shared_tool",
		mine.ID: "mine_tool", theirs.ID: "theirs_tool",
	}
	tools := make(map[string][]mcp.Tool, len(toolNames))
	for id, name := range toolNames {
		tools[id] = []mcp.Tool{{Name: name, Description: name}}
	}
	tc := newPreloadedCache(t, tools)

	var calledServer string
	svc := &codeModeService{
		executor:  newTestExecutor(t),
		toolCache: tc,
		db:        database,
		log:       newDiscardLogger(),
		callMCPTool: func(_ context.Context, _ *auth.KeyInfo, alias, _ string, _ jsonx.RawMessage, _ bool, _ string) (jsonx.RawMessage, error) {
			calledServer = alias
			return jsonx.RawMessage(`"ok"`), nil
		},
		maxToolCalls: 10,
	}

	callers := []struct {
		name string
		id   mcp.KeyIdentity
		want map[string]string // alias -> server ID the caller resolves
	}{
		{"owner", mcp.KeyIdentity{OrgID: org1.ID, UserID: owner.ID, KeyID: "k-owner", Role: auth.RoleMember},
			map[string]string{"shared": personalShared.ID, "mine": mine.ID}},
		{"owner via team key", mcp.KeyIdentity{OrgID: org1.ID, TeamID: team1.ID, UserID: owner.ID, KeyID: "k-owner-team", Role: auth.RoleMember},
			map[string]string{"shared": personalShared.ID, "mine": mine.ID}},
		{"other member", mcp.KeyIdentity{OrgID: org1.ID, UserID: other.ID, KeyID: "k-other", Role: auth.RoleMember},
			map[string]string{"shared": orgShared.ID, "theirs": theirs.ID}},
		{"org admin", mcp.KeyIdentity{OrgID: org1.ID, UserID: admin.ID, KeyID: "k-admin", Role: auth.RoleOrgAdmin},
			map[string]string{"shared": orgShared.ID}},
		{"other org", mcp.KeyIdentity{OrgID: org2.ID, UserID: outsider.ID, KeyID: "k-outsider", Role: auth.RoleMember},
			map[string]string{}},
		{"service account key", mcp.KeyIdentity{OrgID: org1.ID, KeyID: "k-sa", Role: auth.RoleMember},
			map[string]string{"shared": orgShared.ID}},
		{"team key without user", mcp.KeyIdentity{OrgID: org1.ID, TeamID: team1.ID, KeyID: "k-team", Role: auth.RoleMember},
			map[string]string{"shared": orgShared.ID}},
		{"system admin without personal servers", mcp.KeyIdentity{OrgID: org1.ID, UserID: admin.ID, KeyID: "k-sys", Role: auth.RoleSystemAdmin},
			map[string]string{"shared": orgShared.ID}},
	}

	byID := make(map[string]db.MCPServer, len(all))
	for _, sv := range all {
		byID[sv.ID] = sv
	}

	for _, c := range callers {
		t.Run(c.name, func(t *testing.T) {
			cctx := ctxWithIdentity(c.id)

			accessible, aerr := svc.accessibleServers(cctx, true)
			if aerr != nil {
				t.Fatalf("accessibleServers: %v", aerr)
			}
			got := make(map[string]string, len(accessible))
			for _, sv := range accessible {
				got[sv.Alias] = sv.ID
			}
			if !equalStringMaps(got, c.want) {
				t.Errorf("accessibleServers = %v, want %v", got, c.want)
			}

			// The in-memory mirror must agree for every server, live and snapshot.
			wantIDs := make(map[string]bool, len(c.want))
			for _, id := range c.want {
				wantIDs[id] = true
			}
			for _, sv := range all {
				if live := checker(c.id, sv.ID, nil); live != wantIDs[sv.ID] {
					t.Errorf("checker live %s = %v, want %v", sv.Alias+"/"+sv.ID[:6], live, wantIDs[sv.ID])
				}
				snap := notifiedServerScopeFromRow(byID[sv.ID])
				if sn := checker(c.id, "", &snap); sn != wantIDs[sv.ID] {
					t.Errorf("checker snapshot %s = %v, want %v", sv.Alias+"/"+sv.ID[:6], sn, wantIDs[sv.ID])
				}
			}

			// list_servers.
			listed, lerr := svc.ListAccessibleMCPServers(cctx, true)
			if lerr != nil {
				t.Fatalf("ListAccessibleMCPServers: %v", lerr)
			}
			var listedAliases []string
			for _, e := range listed {
				listedAliases = append(listedAliases, e["alias"].(string))
			}
			sort.Strings(listedAliases)
			var wantAliases []string
			for a := range c.want {
				wantAliases = append(wantAliases, a)
			}
			sort.Strings(wantAliases)
			if strings.Join(listedAliases, ",") != strings.Join(wantAliases, ",") {
				t.Errorf("list_servers aliases = %v, want %v", listedAliases, wantAliases)
			}

			// search_tools.
			found, serr := svc.SearchMCPTools(cctx, "tool", nil)
			if serr != nil {
				t.Fatalf("SearchMCPTools: %v", serr)
			}
			for id, name := range toolNames {
				if has := strings.Contains(found, name); has != wantIDs[id] {
					t.Errorf("search_tools mentions %s = %v, want %v", name, has, wantIDs[id])
				}
			}

			// execute_code: a personal alias outside the caller's view is not callable.
			for _, alias := range []string{"mine", "theirs"} {
				calledServer = ""
				tool := alias + "_tool"
				res, xerr := svc.ExecuteCode(cctx, `await tools["`+alias+`"].`+tool+`({}); "done"`, nil)
				if xerr != nil {
					t.Fatalf("ExecuteCode: %v", xerr)
				}
				_, visible := c.want[alias]
				if visible && (res.Error != "" || calledServer != alias) {
					t.Errorf("execute_code %s: error=%q called=%q, want success", alias, res.Error, calledServer)
				}
				if !visible && (res.Error == "" || calledServer != "") {
					t.Errorf("execute_code %s: error=%q called=%q, want failure without a call", alias, res.Error, calledServer)
				}
			}
		})
	}
}

func equalStringMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestPersonalServerHidden_OrgCrossCheck(t *testing.T) {
	t.Parallel()
	owner, org := "u1", "o1"
	sv := db.MCPServer{ID: "s", OwnerUserID: &owner, OrgID: &org}
	cases := []struct {
		name string
		id   mcp.KeyIdentity
		want bool
	}{
		{"owner in org", mcp.KeyIdentity{UserID: "u1", OrgID: "o1"}, false},
		{"owner acting from another org", mcp.KeyIdentity{UserID: "u1", OrgID: "o2"}, true},
		{"owner without org", mcp.KeyIdentity{UserID: "u1"}, true},
		{"other user", mcp.KeyIdentity{UserID: "u2", OrgID: "o1"}, true},
		{"no user", mcp.KeyIdentity{OrgID: "o1"}, true},
	}
	for _, c := range cases {
		if got := personalServerHidden(sv, c.id); got != c.want {
			t.Errorf("%s: hidden = %v, want %v", c.name, got, c.want)
		}
	}
	if personalServerHidden(db.MCPServer{ID: "shared", OrgID: &org}, mcp.KeyIdentity{}) {
		t.Error("a shared server is never hidden by the personal rule")
	}
}

func TestExecuteCode_DispatchPinnedToDiscoveredServer(t *testing.T) {
	t.Parallel()
	org, owner := "org-pin", "user-pin"
	personal := db.MCPServer{ID: "sv-personal", Alias: "dup", Name: "p", OrgID: &org, OwnerUserID: &owner, CodeModeEnabled: true}
	shared := db.MCPServer{ID: "sv-shared", Alias: "dup", Name: "s", OrgID: &org, CodeModeEnabled: true}
	mock := &mockCodeModeDB{orgServers: map[string][]db.MCPServer{org: {shared, personal}}}
	tc := newPreloadedCache(t, map[string][]mcp.Tool{
		personal.ID: {{Name: "ptool", Description: "p"}},
		shared.ID:   {{Name: "stool", Description: "s"}},
	})

	var pinned string
	svc := &codeModeService{
		executor:  newTestExecutor(t),
		toolCache: tc,
		db:        mock,
		log:       newDiscardLogger(),
		callMCPTool: func(ctx context.Context, _ *auth.KeyInfo, _, _ string, _ jsonx.RawMessage, _ bool, _ string) (jsonx.RawMessage, error) {
			pinned, _ = mcp.PinnedServerIDFromCtx(ctx)
			return jsonx.RawMessage(`"ok"`), nil
		},
		maxToolCalls: 5,
	}
	ctx := ctxWithIdentity(mcp.KeyIdentity{OrgID: org, UserID: owner, KeyID: "k", Role: auth.RoleMember})
	res, err := svc.ExecuteCode(ctx, `await tools["dup"].ptool({}); "x"`, nil)
	if err != nil || res.Error != "" {
		t.Fatalf("ExecuteCode: %v / %q", err, res.Error)
	}
	if pinned != personal.ID {
		t.Errorf("dispatch pinned to %q, want the discovery winner %q", pinned, personal.ID)
	}
}
