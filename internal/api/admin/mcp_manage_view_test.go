package admin_test

// Tests for the management view of the MCP server lists (view=manage) and for
// the member reads of active global servers.

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// manageFixture is a two-org world with MCP servers of every scope, active and
// inactive, and one key per caller kind.
type manageFixture struct {
	app        *fiber.App
	database   *db.DB
	orgA, orgB string
	ids        map[string]string // alias -> server ID
	keys       map[string]string // caller name -> API key
}

const manageSecret = "manage-view-secret-token"

func newManageFixture(t *testing.T) *manageFixture {
	t.Helper()
	ctx := context.Background()
	database, keyCache, app := setupMCPServersTestAppWithToolCache(t,
		"file:"+t.Name()+"?mode=memory&cache=private", []mcp.Tool{{Name: "blocked-tool"}, {Name: "open-tool"}})

	f := &manageFixture{app: app, database: database, ids: map[string]string{}, keys: map[string]string{}}
	f.orgA = mustCreateOrg(t, database, "Manage A", "manage-a").ID
	f.orgB = mustCreateOrg(t, database, "Manage B", "manage-b").ID
	teamA1 := mustCreateTeam(t, database, f.orgA, "A1", "a1").ID
	teamA2 := mustCreateTeam(t, database, f.orgA, "A2", "a2").ID
	teamB1 := mustCreateTeam(t, database, f.orgB, "B1", "b1").ID
	goneTeam := mustCreateTeam(t, database, f.orgA, "Gone", "gone").ID

	mkUser := func(name, orgID, orgRole string, teams map[string]string) string {
		u, err := database.CreateUser(ctx, db.CreateUserParams{Email: name + "@example.com", DisplayName: name, AuthProvider: "local"})
		if err != nil {
			t.Fatalf("CreateUser %s: %v", name, err)
		}
		if _, err := database.CreateOrgMembership(ctx, db.CreateOrgMembershipParams{OrgID: orgID, UserID: u.ID, Role: orgRole}); err != nil {
			t.Fatalf("CreateOrgMembership %s: %v", name, err)
		}
		for teamID, role := range teams {
			if _, err := database.CreateTeamMembership(ctx, db.CreateTeamMembershipParams{TeamID: teamID, UserID: u.ID, Role: role}); err != nil {
				t.Fatalf("CreateTeamMembership %s: %v", name, err)
			}
		}
		return u.ID
	}
	sysAdmin := mkUser("sysadmin", f.orgB, auth.RoleMember, nil)
	orgAdmin := mkUser("orgadmin", f.orgA, auth.RoleOrgAdmin, nil)
	teamAdmin := mkUser("teamadmin", f.orgA, auth.RoleMember, map[string]string{teamA1: auth.RoleTeamAdmin, teamA2: auth.RoleMember})
	member := mkUser("member", f.orgA, auth.RoleMember, map[string]string{teamA1: auth.RoleMember})
	bound := mkUser("bound", f.orgA, auth.RoleMember, map[string]string{teamA1: auth.RoleTeamAdmin, teamA2: auth.RoleTeamAdmin})
	noTeam := mkUser("noteam", f.orgA, auth.RoleMember, nil)
	outsider := mkUser("outsider", f.orgB, auth.RoleMember, map[string]string{teamB1: auth.RoleMember})

	mk := func(alias string, orgID, teamID, ownerID *string) string {
		token := manageSecret
		s, err := database.CreateMCPServer(ctx, db.CreateMCPServerParams{
			Name: alias, Alias: alias, URL: "https://example.com/private-path", AuthType: "bearer",
			AuthTokenEnc: &token, OrgID: orgID, TeamID: teamID, OwnerUserID: ownerID,
		})
		if err != nil {
			t.Fatalf("CreateMCPServer %s: %v", alias, err)
		}
		f.ids[alias] = s.ID
		return s.ID
	}
	pair := func(name string, orgID, teamID, ownerID *string) {
		mk(name+"-on", orgID, teamID, ownerID)
		off := mk(name+"-off", orgID, teamID, ownerID)
		inactive := false
		if _, err := database.UpdateMCPServer(ctx, off, db.UpdateMCPServerParams{IsActive: &inactive}); err != nil {
			t.Fatalf("deactivate %s: %v", name, err)
		}
	}
	pair("global", nil, nil, nil)
	pair("orga", &f.orgA, nil, nil)
	pair("orgb", &f.orgB, nil, nil)
	pair("a1", &f.orgA, &teamA1, nil)
	pair("a2", &f.orgA, &teamA2, nil)
	pair("b1", &f.orgB, &teamB1, nil)
	pair("pmember", &f.orgA, nil, &member)
	pair("pteamadmin", &f.orgA, nil, &teamAdmin)
	pair("poutsider", &f.orgB, nil, &outsider)

	for _, id := range []string{
		mk("deleted-global", nil, nil, nil),
		mk("deleted-orga", &f.orgA, nil, nil),
	} {
		if err := database.DeleteMCPServer(ctx, id); err != nil {
			t.Fatalf("DeleteMCPServer: %v", err)
		}
	}
	mk("deleted-team", &f.orgA, &goneTeam, nil)
	if _, err := database.SQL().ExecContext(ctx, "UPDATE teams SET deleted_at = CURRENT_TIMESTAMP WHERE id = ?", goneTeam); err != nil {
		t.Fatalf("delete team: %v", err)
	}

	for name, ki := range map[string]auth.KeyInfo{
		"sysadmin":   {KeyType: keygen.KeyTypeSession, Role: auth.RoleSystemAdmin, UserID: sysAdmin},
		"orgadmin":   {KeyType: keygen.KeyTypeSession, Role: auth.RoleOrgAdmin, OrgID: f.orgA, UserID: orgAdmin},
		"teamadmin":  {KeyType: keygen.KeyTypeSession, Role: auth.RoleMember, OrgID: f.orgA, UserID: teamAdmin},
		"member":     {KeyType: keygen.KeyTypeSession, Role: auth.RoleMember, OrgID: f.orgA, UserID: member},
		"member-a1":  {KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: f.orgA, TeamID: teamA1, UserID: member},
		"bound-a2":   {KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: f.orgA, TeamID: teamA2, UserID: bound},
		"noteam":     {KeyType: keygen.KeyTypeSession, Role: auth.RoleMember, OrgID: f.orgA, UserID: noTeam},
		"outsider":   {KeyType: keygen.KeyTypeSession, Role: auth.RoleMember, OrgID: f.orgB, UserID: outsider},
		"teamkey":    {KeyType: keygen.KeyTypeTeam, Role: auth.RoleMember, OrgID: f.orgA, TeamID: teamA1},
		"sa":         {KeyType: keygen.KeyTypeSA, Role: auth.RoleMember, OrgID: f.orgA},
		"sa-orgrole": {KeyType: keygen.KeyTypeSA, Role: auth.RoleOrgAdmin, OrgID: f.orgA},
	} {
		ki.ID = "manage-" + name
		f.keys[name] = addTestKeyInfo(t, keyCache, ki)
	}
	return f
}

// onOff returns the active and inactive alias of every name.
func onOff(names ...string) []string {
	var out []string
	for _, n := range names {
		out = append(out, n+"-on", n+"-off")
	}
	return out
}

// list returns the status, the sorted aliases and the raw body of a list call.
func (f *manageFixture) list(t *testing.T, caller, url string) (int, []string, string) {
	t.Helper()
	resp := mcpServerRequest(t, f.app, http.MethodGet, url, f.keys[caller], nil)
	defer func() { _ = resp.Body.Close() }()
	var raw json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
	if resp.StatusCode != fiber.StatusOK {
		return resp.StatusCode, nil, string(raw)
	}
	var servers []struct {
		Alias string `json:"alias"`
	}
	if err := json.Unmarshal(raw, &servers); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
	aliases := []string{}
	for _, s := range servers {
		aliases = append(aliases, s.Alias)
	}
	slices.Sort(aliases)
	return resp.StatusCode, aliases, string(raw)
}

func sorted(s ...[]string) []string {
	out := slices.Concat(s...)
	slices.Sort(out)
	return out
}

func TestListOrgMCPServers_ManageView(t *testing.T) {
	t.Parallel()
	f := newManageFixture(t)

	shared := []string{"global-on", "orga-on"}
	cases := []struct {
		caller string
		org    string
		manage []string // nil: 403
		plain  []string
	}{
		{"sysadmin", f.orgA, sorted(onOff("global", "orga", "a1", "a2")), shared},
		{"sysadmin", f.orgB, sorted(onOff("global", "orgb", "b1")), []string{"global-on", "orgb-on"}},
		{"orgadmin", f.orgA, sorted(shared, []string{"orga-off"}, onOff("a1", "a2")), shared},
		{"teamadmin", f.orgA, sorted(shared, onOff("a1", "pteamadmin"), []string{"a2-on"}), sorted(shared, []string{"pteamadmin-on"})},
		{"member", f.orgA, sorted(shared, []string{"a1-on"}, onOff("pmember")), sorted(shared, []string{"pmember-on"})},
		{"member-a1", f.orgA, sorted(shared, []string{"a1-on"}, onOff("pmember")), sorted(shared, []string{"pmember-on"})},
		{"bound-a2", f.orgA, sorted(shared, []string{"a1-on"}, onOff("a2")), shared},
		{"noteam", f.orgA, shared, shared},
		{"outsider", f.orgB, sorted([]string{"global-on", "orgb-on", "b1-on"}, onOff("poutsider")), []string{"global-on", "orgb-on", "poutsider-on"}},
		{"teamkey", f.orgA, shared, shared},
		{"sa", f.orgA, shared, shared},
		{"sa-orgrole", f.orgA, shared, shared},
		{"outsider", f.orgA, nil, nil},
		{"orgadmin", f.orgB, nil, nil},
		{"teamkey", f.orgB, nil, nil},
		{"sa", f.orgB, nil, nil},
	}

	for _, tc := range cases {
		base := "/api/v1/orgs/" + tc.org + "/mcp-servers"
		for url, want := range map[string][]string{base + "?view=manage": tc.manage, base: tc.plain} {
			status, got, body := f.list(t, tc.caller, url)
			if want == nil {
				if status != fiber.StatusForbidden {
					t.Errorf("%s %s: status = %d, want 403", tc.caller, url, status)
				}
				continue
			}
			if status != fiber.StatusOK || !slices.Equal(got, sorted(want)) {
				t.Errorf("%s %s: status %d, got %v, want %v", tc.caller, url, status, got, sorted(want))
			}
			if strings.Contains(body, manageSecret) {
				t.Errorf("%s %s: response contains the stored credential", tc.caller, url)
			}
		}
	}

	for _, query := range []string{"?view=all", "?view=", "?view=MANAGE"} {
		if status, _, _ := f.list(t, "orgadmin", "/api/v1/orgs/"+f.orgA+"/mcp-servers"+query); status != fiber.StatusBadRequest {
			t.Errorf("org list %s: status = %d, want 400", query, status)
		}
		if status, _, _ := f.list(t, "sysadmin", "/api/v1/mcp-servers"+query); status != fiber.StatusBadRequest {
			t.Errorf("global list %s: status = %d, want 400", query, status)
		}
	}
}

func TestListMCPServers_ManageView(t *testing.T) {
	t.Parallel()
	f := newManageFixture(t)

	for url, want := range map[string][]string{
		"/api/v1/mcp-servers":             {"global-on"},
		"/api/v1/mcp-servers?view=manage": {"global-off", "global-on"},
	} {
		if status, got, _ := f.list(t, "sysadmin", url); status != fiber.StatusOK || !slices.Equal(got, want) {
			t.Errorf("%s: status %d, got %v, want %v", url, status, got, want)
		}
		for _, caller := range []string{"orgadmin", "member", "teamkey", "sa"} {
			if status, _, _ := f.list(t, caller, url); status != fiber.StatusForbidden {
				t.Errorf("%s %s: status = %d, want 403", caller, url, status)
			}
		}
	}
}

func TestGetMCPServer_Matrix(t *testing.T) {
	t.Parallel()
	f := newManageFixture(t)

	// The aliases each caller may read; every other one is refused.
	orgRead := sorted([]string{"global-on"}, onOff("orga"))
	allowed := map[string][]string{
		"sysadmin":   sorted(onOff("global", "orga", "orgb", "a1", "a2", "b1", "pmember", "pteamadmin", "poutsider")),
		"orgadmin":   sorted(orgRead, onOff("a1", "a2", "pmember", "pteamadmin")),
		"teamadmin":  sorted(orgRead, onOff("a1", "pteamadmin"), []string{"a2-on"}),
		"member":     sorted(orgRead, []string{"a1-on"}, onOff("pmember")),
		"member-a1":  sorted(orgRead, []string{"a1-on"}, onOff("pmember")),
		"bound-a2":   sorted(orgRead, []string{"a1-on"}, onOff("a2")),
		"noteam":     orgRead,
		"outsider":   sorted([]string{"global-on", "b1-on"}, onOff("orgb", "poutsider")),
		"teamkey":    sorted(orgRead, onOff("a1")),
		"sa":         orgRead,
		"sa-orgrole": sorted(orgRead, onOff("a1", "a2")),
	}

	for caller, want := range allowed {
		for alias, id := range f.ids {
			resp := mcpServerRequest(t, f.app, http.MethodGet, "/api/v1/mcp-servers/"+id, f.keys[caller], nil)
			_ = resp.Body.Close()
			status := resp.StatusCode
			switch {
			case strings.HasPrefix(alias, "deleted-"):
				if status != fiber.StatusNotFound {
					t.Errorf("%s reads %s: status = %d, want 404", caller, alias, status)
				}
			case slices.Contains(want, alias):
				if status != fiber.StatusOK {
					t.Errorf("%s reads %s: status = %d, want 200", caller, alias, status)
				}
			case status != fiber.StatusForbidden && status != fiber.StatusNotFound:
				t.Errorf("%s reads %s: status = %d, want 403 or 404", caller, alias, status)
			}
		}
	}
}

func TestGlobalMCPServer_MemberReads(t *testing.T) {
	t.Parallel()
	f := newManageFixture(t)
	ctx := context.Background()
	id := f.ids["global-on"]
	if _, err := f.database.CreateToolBlocklistEntry(ctx, id, "blocked-tool", "internal reason", ""); err != nil {
		t.Fatalf("CreateToolBlocklistEntry: %v", err)
	}
	base := "/api/v1/mcp-servers/" + id
	if err := f.database.SetOrgMCPAccess(ctx, f.orgA, []string{id}); err != nil {
		t.Fatalf("SetOrgMCPAccess: %v", err)
	}

	for _, caller := range []string{"member", "teamadmin", "orgadmin", "teamkey", "sa"} {
		_, _, listBody := f.list(t, caller, "/api/v1/orgs/"+f.orgA+"/mcp-servers")
		var listed []map[string]any
		if err := json.Unmarshal([]byte(listBody), &listed); err != nil {
			t.Fatalf("decode list: %v", err)
		}
		resp := mcpServerRequest(t, f.app, http.MethodGet, base, f.keys[caller], nil)
		var single map[string]any
		decodeBody(t, resp.Body, &single)
		_ = resp.Body.Close()
		i := slices.IndexFunc(listed, func(m map[string]any) bool { return m["id"] == id })
		if i < 0 {
			t.Fatalf("%s: global server missing from list", caller)
		}
		got, _ := json.Marshal(single)
		want, _ := json.Marshal(listed[i])
		if string(got) != string(want) {
			t.Errorf("%s: single read = %s, list entry = %s", caller, got, want)
		}
		if single["url"] != "https://example.com" {
			t.Errorf("%s: url = %v, want the reduced URL", caller, single["url"])
		}

		resp = mcpServerRequest(t, f.app, http.MethodGet, base+"/tools", f.keys[caller], nil)
		var tools []map[string]any
		decodeBody(t, resp.Body, &tools)
		_ = resp.Body.Close()
		if resp.StatusCode != fiber.StatusOK || len(tools) != 2 {
			t.Fatalf("%s tools: status %d, %v", caller, resp.StatusCode, tools)
		}
		for _, tool := range tools {
			if len(tool) != 3 || tool["blocked"] != (tool["name"] == "blocked-tool") {
				t.Errorf("%s tools: unexpected entry %v", caller, tool)
			}
		}

		resp = mcpServerRequest(t, f.app, http.MethodGet, "/api/v1/mcp-servers/"+f.ids["global-off"]+"/tools", f.keys[caller], nil)
		_ = resp.Body.Close()
		if resp.StatusCode != fiber.StatusForbidden {
			t.Errorf("%s: tools of inactive global server: status = %d, want 403", caller, resp.StatusCode)
		}

		for _, ep := range []struct{ method, suffix, body string }{
			{http.MethodGet, "/blocklist", ""},
			{http.MethodPost, "/blocklist", `{"tool_name":"open-tool"}`},
			{http.MethodDelete, "/blocklist?tool_name=blocked-tool", ""},
			{http.MethodPost, "/refresh-tools", ""},
			{http.MethodPost, "/test", ""},
			{http.MethodPatch, "", `{"name":"x"}`},
			{http.MethodPatch, "/activate", ""},
			{http.MethodPatch, "/deactivate", ""},
			{http.MethodDelete, "", ""},
		} {
			var body any
			if ep.body != "" {
				body = json.RawMessage(ep.body)
			}
			resp := mcpServerRequest(t, f.app, ep.method, base+ep.suffix, f.keys[caller], body)
			_ = resp.Body.Close()
			if resp.StatusCode != fiber.StatusForbidden {
				t.Errorf("%s %s %s: status = %d, want 403", caller, ep.method, ep.suffix, resp.StatusCode)
			}
		}
	}
}
