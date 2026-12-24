package admin_test

// Tests for who may list the tools of an MCP server, and that a refused caller
// never causes a request to the upstream server.

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

func TestMCPServerTools_GlobalNeedsGrant(t *testing.T) {
	t.Parallel()

	for _, useCache := range []bool{false, true} {
		for _, warm := range []bool{false, true} {
			name := map[bool]string{false: "database", true: "cache"}[useCache] +
				"/" + map[bool]string{false: "cold", true: "warm"}[warm]
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				testGlobalToolsGrant(t, useCache, warm)
			})
		}
	}
}

func testGlobalToolsGrant(t *testing.T, useCache, warm bool) {
	ctx := context.Background()
	var fetches atomic.Int32
	database, keyCache, _, toolCache := setupGuardProbeApp(t, guardDSN(t), &fetches)

	orgID := mustCreateOrg(t, database, "Granted", "granted").ID
	otherOrg := mustCreateOrg(t, database, "Ungranted", "ungranted").ID
	openTeam := mustCreateTeam(t, database, orgID, "open", "open").ID
	closedTeam := mustCreateTeam(t, database, orgID, "closed", "closed").ID
	server := mustCreateGlobalMCPServer(t, database, "Global", "global-tools")
	elsewhere := mustCreateGlobalMCPServer(t, database, "Elsewhere", "global-elsewhere")

	// The org grants server, the closed team and the closed key only the other one.
	if err := database.SetOrgMCPAccess(ctx, orgID, []string{server.ID, elsewhere.ID}); err != nil {
		t.Fatalf("SetOrgMCPAccess: %v", err)
	}
	if err := database.SetTeamMCPAccess(ctx, closedTeam, []string{elsewhere.ID}); err != nil {
		t.Fatalf("SetTeamMCPAccess: %v", err)
	}
	creator, err := database.CreateUser(ctx, db.CreateUserParams{Email: "creator@example.com", DisplayName: "creator", AuthProvider: "local"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	closedKey, err := database.CreateAPIKey(ctx, db.CreateAPIKeyParams{
		KeyHash: "closed-key-hash", KeyHint: "vl_tk_...", KeyType: keygen.KeyTypeTeam,
		Name: "closed", OrgID: orgID, TeamID: &openTeam, CreatedBy: creator.ID,
	})
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	if err := database.SetKeyMCPAccess(ctx, closedKey.ID, []string{elsewhere.ID}); err != nil {
		t.Fatalf("SetKeyMCPAccess: %v", err)
	}

	handler := &admin.Handler{
		Resolver:   noLookupResolver{},
		DB:         database,
		HMACSecret: testHMACSecret,
		KeyCache:   keyCache,
		License:    license.NewHolder(license.Verify("", true)),
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		ToolCache:  toolCache,
	}
	if useCache {
		orgs, teams, keys, err := database.LoadAllMCPAccess(ctx)
		if err != nil {
			t.Fatalf("LoadAllMCPAccess: %v", err)
		}
		handler.MCPAccessCache = proxy.NewMCPAccessCache()
		handler.MCPAccessCache.Load(orgs, teams, keys)
	}
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)

	url := "/api/v1/mcp-servers/" + server.ID + "/tools"
	key := func(ki auth.KeyInfo) string {
		if ki.ID == "" {
			ki.ID = "key-" + ki.KeyType + "-" + ki.Role + "-" + ki.OrgID + ki.TeamID
		}
		return addTestKeyInfo(t, keyCache, ki)
	}
	get := func(k string) (int, string) {
		return guardDo(t, app, http.MethodGet, url, k, nil)
	}
	sysAdmin := key(auth.KeyInfo{KeyType: keygen.KeyTypeSession, Role: auth.RoleSystemAdmin})
	if warm {
		if status, body := get(sysAdmin); status != fiber.StatusOK {
			t.Fatalf("warm-up status = %d: %s", status, body)
		}
	}
	before := fetches.Load()

	refused := map[string]auth.KeyInfo{
		"member of ungranted org": {KeyType: keygen.KeyTypeSession, Role: auth.RoleMember, OrgID: otherOrg, UserID: "u1"},
		"org admin of ungranted":  {KeyType: keygen.KeyTypeSession, Role: auth.RoleOrgAdmin, OrgID: otherOrg, UserID: "u2"},
		"restricted team key":     {KeyType: keygen.KeyTypeTeam, Role: auth.RoleMember, OrgID: orgID, TeamID: closedTeam},
		"restricted key":          {ID: closedKey.ID, KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: orgID, UserID: "u3"},
		"ungranted service key":   {KeyType: keygen.KeyTypeSA, Role: auth.RoleMember, OrgID: otherOrg},
	}
	for caller, ki := range refused {
		status, body := get(key(ki))
		if status != fiber.StatusForbidden || !strings.Contains(body, "not enabled for your organization") {
			t.Errorf("%s: status = %d, body = %s", caller, status, body)
		}
		if strings.Contains(body, "fetched_tool") {
			t.Errorf("%s: body leaks tools: %s", caller, body)
		}
	}
	if n := fetches.Load(); n != before {
		t.Errorf("refused callers caused %d upstream requests", n-before)
	}
	if !warm && toolCache.ToolCount(server.ID) != 0 {
		t.Error("refused callers populated the tool cache")
	}

	allowed := map[string]auth.KeyInfo{
		"member":           {KeyType: keygen.KeyTypeSession, Role: auth.RoleMember, OrgID: orgID, UserID: "u4"},
		"open team key":    {KeyType: keygen.KeyTypeTeam, Role: auth.RoleMember, OrgID: orgID, TeamID: openTeam},
		"service key":      {KeyType: keygen.KeyTypeSA, Role: auth.RoleMember, OrgID: orgID},
		"ungranted sysadm": {KeyType: keygen.KeyTypeSession, Role: auth.RoleSystemAdmin, OrgID: otherOrg},
	}
	for caller, ki := range allowed {
		if status, body := get(key(ki)); status != fiber.StatusOK || !strings.Contains(body, "fetched_tool") {
			t.Errorf("%s: status = %d, body = %s", caller, status, body)
		}
	}
	if n := fetches.Load(); n != 1 {
		t.Errorf("upstream requests = %d, want 1", n)
	}
}

// TestMCPServerTools_BuiltinNeedsNoGrant covers the built-in server, which the
// proxy and Code Mode offer without a grant.
func TestMCPServerTools_BuiltinNeedsNoGrant(t *testing.T) {
	t.Parallel()

	app, _, memberKey, id, _, _ := setupBuiltinMCPTestApp(t, "file:"+t.Name()+"?mode=memory&cache=private", false)
	resp := mcpServerRequest(t, app, http.MethodGet, "/api/v1/mcp-servers/"+id+"/tools", memberKey, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

// TestMCPServerDetail_TeamMember checks that the tool list of a team server
// follows the same rule as its metadata, and that the other endpoints of the
// server stay closed to a plain member.
func TestMCPServerDetail_TeamMember(t *testing.T) {
	t.Parallel()

	f := newManageFixture(t)
	cases := []struct {
		caller, alias string
		want          int
	}{
		{"member", "a1-on", 200}, {"member", "a1-off", 403}, {"member", "a2-on", 403},
		{"member-a1", "a1-off", 403}, {"teamadmin", "a1-off", 200}, {"teamadmin", "a2-on", 200},
		{"teamadmin", "a2-off", 403}, {"bound-a2", "a1-on", 200}, {"bound-a2", "a1-off", 403},
		{"bound-a2", "a2-off", 200}, {"noteam", "a1-on", 403}, {"outsider", "a1-on", 403},
		{"member", "b1-on", 403},
	}
	for _, tc := range cases {
		base := "/api/v1/mcp-servers/" + f.ids[tc.alias]
		for _, url := range []string{base, base + "/tools"} {
			// The bearer servers of the fixture have a static tool fetcher.
			resp := mcpServerRequest(t, f.app, http.MethodGet, url, f.keys[tc.caller], nil)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Errorf("%s %s (%s): status = %d, want %d", tc.caller, tc.alias, url, resp.StatusCode, tc.want)
			}
		}
	}

	base := "/api/v1/mcp-servers/" + f.ids["a1-on"]
	for _, ep := range []struct{ method, suffix string }{
		{http.MethodGet, "/blocklist"}, {http.MethodPost, "/refresh-tools"}, {http.MethodPost, "/test"},
		{http.MethodPatch, "/deactivate"}, {http.MethodDelete, ""},
	} {
		resp := mcpServerRequest(t, f.app, ep.method, base+ep.suffix, f.keys["member"], nil)
		_ = resp.Body.Close()
		if resp.StatusCode != fiber.StatusForbidden {
			t.Errorf("member %s %s: status = %d, want 403", ep.method, ep.suffix, resp.StatusCode)
		}
	}
	// A deleted membership closes the read again.
	if _, err := f.database.SQL().ExecContext(context.Background(), "DELETE FROM team_memberships"); err != nil {
		t.Fatalf("delete memberships: %v", err)
	}
	resp := mcpServerRequest(t, f.app, http.MethodGet, base, f.keys["member"], nil)
	_ = resp.Body.Close()
	if resp.StatusCode != fiber.StatusForbidden {
		t.Errorf("former member: status = %d, want 403", resp.StatusCode)
	}
}
