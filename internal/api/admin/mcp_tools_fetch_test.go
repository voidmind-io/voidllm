package admin_test

// Tests that count every upstream tool fetch, shared and per user, for keys
// bound to a team and for inactive servers.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// fetchFixture is an app whose two tool caches count their upstream fetches.
type fetchFixture struct {
	t        *testing.T
	app      *fiber.App
	database *db.DB
	keys     *cache.Cache[string, auth.KeyInfo]
	shared   *mcp.ToolCache
	perUser  *mcp.UserToolCache
	fetches  atomic.Int32
	orgID    string
}

func newFetchFixture(t *testing.T) *fetchFixture {
	t.Helper()
	database, keyCache, _ := setupMCPServersTestAppWithToolCache(t, guardDSN(t), nil)
	f := &fetchFixture{t: t, database: database, keys: keyCache}
	listing := func() (*mcp.ToolListing, error) {
		f.fetches.Add(1)
		return &mcp.ToolListing{Tools: []mcp.Tool{{Name: "fetched"}}}, nil
	}
	f.shared = mcp.NewToolCache(func(context.Context, string) (*mcp.ToolListing, error) { return listing() }, time.Hour)
	f.perUser = mcp.NewUserToolCache(func(context.Context, string, string) (*mcp.ToolListing, error) { return listing() }, time.Hour, 0)
	handler := &admin.Handler{
		Resolver:   noLookupResolver{},
		DB:         database,
		HMACSecret: testHMACSecret,
		KeyCache:   keyCache,
		License:    license.NewHolder(license.Verify("", true)),
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		ToolCache:  f.shared,
		UserTools:  f.perUser,
	}
	f.app = fiber.New()
	admin.RegisterRoutes(f.app, handler, keyCache, testHMACSecret, nil)
	f.orgID = mustCreateOrg(t, database, "Fetch", "fetch").ID
	return f
}

// user creates a member of the fixture org with the given team roles.
func (f *fetchFixture) user(name, orgRole string, teams map[string]string) string {
	f.t.Helper()
	ctx := context.Background()
	u, err := f.database.CreateUser(ctx, db.CreateUserParams{Email: name + "@example.com", DisplayName: name, AuthProvider: "local"})
	if err != nil {
		f.t.Fatalf("CreateUser: %v", err)
	}
	if _, err := f.database.CreateOrgMembership(ctx, db.CreateOrgMembershipParams{OrgID: f.orgID, UserID: u.ID, Role: orgRole}); err != nil {
		f.t.Fatalf("CreateOrgMembership: %v", err)
	}
	for teamID, role := range teams {
		if _, err := f.database.CreateTeamMembership(ctx, db.CreateTeamMembershipParams{TeamID: teamID, UserID: u.ID, Role: role}); err != nil {
			f.t.Fatalf("CreateTeamMembership: %v", err)
		}
	}
	return u.ID
}

func (f *fetchFixture) key(name, role, userID, teamID string) string {
	f.t.Helper()
	keyType := keygen.KeyTypeSession
	if teamID != "" {
		keyType = keygen.KeyTypeUser
	}
	return addTestKeyInfo(f.t, f.keys, auth.KeyInfo{
		ID: "fetch-" + name, KeyType: keyType, Role: role, OrgID: f.orgID, UserID: userID, TeamID: teamID,
	})
}

func (f *fetchFixture) server(alias, authType string, orgID, teamID, ownerID *string, active bool) string {
	f.t.Helper()
	ctx := context.Background()
	s, err := f.database.CreateMCPServer(ctx, db.CreateMCPServerParams{
		Name: alias, Alias: alias, URL: "https://example.com", AuthType: authType,
		OrgID: orgID, TeamID: teamID, OwnerUserID: ownerID,
	})
	if err != nil {
		f.t.Fatalf("CreateMCPServer %s: %v", alias, err)
	}
	if !active {
		if _, err := f.database.UpdateMCPServer(ctx, s.ID, db.UpdateMCPServerParams{IsActive: &active}); err != nil {
			f.t.Fatalf("deactivate %s: %v", alias, err)
		}
	}
	return s.ID
}

// tools returns the status and tool names of the tool list of serverID.
func (f *fetchFixture) tools(key, serverID string) (int, []string) {
	f.t.Helper()
	resp := mcpServerRequest(f.t, f.app, http.MethodGet, "/api/v1/mcp-servers/"+serverID+"/tools", key, nil)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != fiber.StatusOK {
		return resp.StatusCode, nil
	}
	var tools []struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tools); err != nil {
		f.t.Fatalf("decode tools: %v", err)
	}
	names := []string{}
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return resp.StatusCode, names
}

func (f *fetchFixture) status(key, url string) int {
	f.t.Helper()
	resp := mcpServerRequest(f.t, f.app, http.MethodGet, url, key, nil)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// TestMCPServer_BoundKeyStaysInItsTeam covers a key bound to team A whose
// owner is also in team B.
func TestMCPServer_BoundKeyStaysInItsTeam(t *testing.T) {
	t.Parallel()

	f := newFetchFixture(t)
	teamA := mustCreateTeam(t, f.database, f.orgID, "A", "fa").ID
	teamB := mustCreateTeam(t, f.database, f.orgID, "B", "fb").ID
	teams := map[string]string{teamA: auth.RoleMember, teamB: auth.RoleTeamAdmin}
	userID := f.user("both", auth.RoleMember, teams)
	adminID := f.user("orgadmin", auth.RoleOrgAdmin, teams)
	aOn := f.server("a-on", "none", &f.orgID, &teamA, nil, true)
	bOn := f.server("b-on", "none", &f.orgID, &teamB, nil, true)
	bOff := f.server("b-off", "none", &f.orgID, &teamB, nil, false)
	bUser := f.server("b-oauth", mcp.AuthTypeOAuthUser, &f.orgID, &teamB, nil, true)

	bound := f.key("bound", auth.RoleMember, userID, teamA)
	session := f.key("session", auth.RoleMember, userID, "")
	adminBound := f.key("admin-bound", auth.RoleOrgAdmin, adminID, teamA)
	listURL := "/api/v1/orgs/" + f.orgID + "/mcp-servers?view=manage"

	aliases := func(key string) []string {
		resp := mcpServerRequest(t, f.app, http.MethodGet, listURL, key, nil)
		defer func() { _ = resp.Body.Close() }()
		var servers []struct {
			Alias string `json:"alias"`
		}
		decodeBody(t, resp.Body, &servers)
		var out []string
		for _, s := range servers {
			out = append(out, s.Alias)
		}
		return out
	}

	if got, want := aliases(bound), []string{"a-on"}; !slices.Equal(got, want) {
		t.Errorf("bound key list = %v, want %v", got, want)
	}
	for _, id := range []string{bOn, bOff, bUser} {
		if status := f.status(bound, "/api/v1/mcp-servers/"+id); status != fiber.StatusForbidden {
			t.Errorf("bound key read of team B: status = %d, want 403", status)
		}
		if status, _ := f.tools(bound, id); status != fiber.StatusForbidden {
			t.Errorf("bound key tools of team B: status = %d, want 403", status)
		}
	}
	if n := f.fetches.Load(); n != 0 {
		t.Errorf("refused requests caused %d upstream fetches", n)
	}
	if status, _ := f.tools(bound, aOn); status != fiber.StatusOK {
		t.Errorf("bound key tools of its team: status = %d, want 200", status)
	}

	want := []string{"a-on", "b-oauth", "b-off", "b-on"}
	if got := aliases(session); !slices.Equal(got, want) {
		t.Errorf("session key list = %v, want %v", got, want)
	}
	if got := aliases(adminBound); !slices.Equal(got, want) {
		t.Errorf("org admin bound key list = %v, want %v", got, want)
	}
	for _, key := range []string{session, adminBound} {
		for _, id := range []string{bOn, bOff} {
			if status := f.status(key, "/api/v1/mcp-servers/"+id); status != fiber.StatusOK {
				t.Errorf("read of team B: status = %d, want 200", status)
			}
		}
	}
}

// TestMCPServerTools_InactiveNeverFetches covers inactive servers of every
// scope with nothing cached and with a cached listing.
func TestMCPServerTools_InactiveNeverFetches(t *testing.T) {
	t.Parallel()

	for _, warm := range []bool{false, true} {
		t.Run(map[bool]string{false: "cold", true: "warm"}[warm], func(t *testing.T) {
			t.Parallel()
			testInactiveTools(t, warm)
		})
	}
}

func testInactiveTools(t *testing.T, warm bool) {
	f := newFetchFixture(t)
	teamID := mustCreateTeam(t, f.database, f.orgID, "T", "ft").ID
	ownerID := f.user("owner", auth.RoleMember, map[string]string{teamID: auth.RoleTeamAdmin})
	adminID := f.user("orgadmin", auth.RoleOrgAdmin, nil)
	sysID := f.user("sys", auth.RoleMember, nil)

	owner := f.key("owner", auth.RoleMember, ownerID, "")
	orgAdmin := f.key("orgadmin", auth.RoleOrgAdmin, adminID, "")
	sysAdmin := f.key("sys", auth.RoleSystemAdmin, sysID, "")

	global := f.server("in-global", "none", nil, nil, nil, false)
	org := f.server("in-org", "none", &f.orgID, nil, nil, false)
	team := f.server("in-team", "none", &f.orgID, &teamID, nil, false)
	personal := f.server("in-personal", "none", &f.orgID, nil, &ownerID, false)
	perUser := f.server("in-oauth", mcp.AuthTypeOAuthUser, &f.orgID, nil, nil, false)

	want := []string{}
	if warm {
		want = []string{"cached"}
		for _, id := range []string{global, org, team, personal} {
			f.shared.SetTools(id, []mcp.Tool{{Name: "cached"}})
		}
		// Only the owner has a listing of the per-user server.
		if err := f.perUser.Refresh(context.Background(), perUser, ownerID); err != nil {
			t.Fatalf("warm per-user cache: %v", err)
		}
	}
	before := f.fetches.Load()

	cases := []struct {
		name, key, id string
		want          []string
	}{
		{"sysadmin global", sysAdmin, global, want},
		{"sysadmin org", sysAdmin, org, want},
		{"sysadmin team", sysAdmin, team, want},
		{"org admin org", orgAdmin, org, want},
		{"org admin team", orgAdmin, team, want},
		{"team admin team", owner, team, want},
		{"member org", owner, org, want},
		{"owner personal", owner, personal, want},
		{"owner per-user", owner, perUser, map[bool][]string{false: {}, true: {"fetched"}}[warm]},
		{"org admin per-user", orgAdmin, perUser, []string{}},
		{"sysadmin per-user", sysAdmin, perUser, []string{}},
	}
	for _, tc := range cases {
		status, got := f.tools(tc.key, tc.id)
		if status != fiber.StatusOK || !slices.Equal(got, tc.want) {
			t.Errorf("%s: status %d, tools %v, want %v", tc.name, status, got, tc.want)
		}
	}
	if n := f.fetches.Load() - before; n != 0 {
		t.Errorf("inactive servers caused %d upstream fetches", n)
	}
}
