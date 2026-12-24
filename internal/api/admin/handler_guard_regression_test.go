package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// guardDSN returns a private in-memory DSN unique to the running (sub)test.
func guardDSN(t *testing.T) string {
	t.Helper()
	r := strings.NewReplacer("/", "_", " ", "_", "#", "_")
	return "file:guard_" + r.Replace(t.Name()) + "?mode=memory&cache=private"
}

// guardDo sends one request and returns the status and raw body.
func guardDo(t *testing.T, app *fiber.App, method, url, key string, body any) (int, string) {
	t.Helper()
	var r io.Reader
	if body != nil {
		r = bodyJSON(t, body)
	}
	req := httptest.NewRequest(method, url, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test %s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(b)
}

// mustStrings fails the test when a DB readback returned an error.
func mustStrings(t *testing.T) func([]string, error) []string {
	t.Helper()
	return func(v []string, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatalf("DB readback: %v", err)
		}
		return v
	}
}

// requireErrorEnvelope fails unless body is a standard API error response, which
// proves the error body was not replaced by a success payload.
func requireErrorEnvelope(t *testing.T, status int, body string, wantStatus int) {
	t.Helper()
	if status != wantStatus {
		t.Errorf("status = %d, want %d; body: %s", status, wantStatus, body)
	}
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil || env.Error.Code == "" {
		t.Errorf("body is not an error envelope: %s", body)
	}
}

// ---- helper contract --------------------------------------------------------

// TestGuardHelpers_ReturnErrorWhenResponseWritten asserts the contract every
// response-writing validation helper must keep: when it writes an error
// response it returns a non-nil error (errResponseWritten), otherwise a caller
// that checks `err != nil` would continue past the failed check.
func TestGuardHelpers_ReturnErrorWhenResponseWritten(t *testing.T) {
	t.Parallel()

	_, database, _ := setupTestAppWithRegistry(t, guardDSN(t))
	ctx := context.Background()
	registry, err := proxy.NewRegistry([]config.ModelConfig{
		{Name: testModelName, Provider: "openai", BaseURL: "https://api.openai.com/v1"},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	g := admin.GuardHelpers{H: &admin.Handler{
		Resolver: noLookupResolver{},
		DB:       database,
		Registry: registry,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}

	orgA := mustCreateOrg(t, database, "Org A", "guard-h-a")
	orgB := mustCreateOrg(t, database, "Org B", "guard-h-b")
	teamB := mustCreateTeam(t, database, orgB.ID, "Team B", "guard-h-team-b")
	user := mustCreateUser(t, database, "guard-h@example.com", "G")
	keyB := mustCreateAPIKeyInDB(t, database, orgB.ID, user.ID)
	global := mustCreateGlobalMCPServer(t, database, "G", "guard-h-global")
	scopedA := mustCreateOrgScopedMCPServer(t, database, orgA.ID, "S", "guard-h-scoped")
	if err := database.SetOrgModelAccess(ctx, orgA.ID, []string{testModelName}); err != nil {
		t.Fatalf("seed org models: %v", err)
	}
	const missing = "00000000-0000-7000-8000-000000000000"
	member := &auth.KeyInfo{Role: auth.RoleMember, OrgID: orgA.ID}
	orgAdminA := &auth.KeyInfo{Role: auth.RoleOrgAdmin, OrgID: orgA.ID}
	orgAdminB := &auth.KeyInfo{Role: auth.RoleOrgAdmin, OrgID: orgB.ID}
	sysAdmin := &auth.KeyInfo{Role: auth.RoleSystemAdmin, OrgID: orgA.ID}

	tests := []struct {
		name       string
		fn         func(c fiber.Ctx) error
		wantStatus int // 0 means the helper must accept and write nothing
	}{
		{"validateModelNames unknown", func(c fiber.Ctx) error { return g.ValidateModelNames(c, []string{"nope"}) }, 400},
		{"validateModelNames duplicate", func(c fiber.Ctx) error { return g.ValidateModelNames(c, []string{testModelName, testModelName}) }, 400},
		{"validateModelNames ok", func(c fiber.Ctx) error { return g.ValidateModelNames(c, []string{testModelName}) }, 0},
		{"requireSubsetOfOrgModels violation", func(c fiber.Ctx) error {
			return g.RequireSubsetOfOrgModels(c, orgA.ID, []string{testConflictModelName})
		}, 400},
		{"requireSubsetOfOrgModels ok", func(c fiber.Ctx) error {
			return g.RequireSubsetOfOrgModels(c, orgA.ID, []string{testModelName})
		}, 0},
		{"requireSubsetOfKeyEffectiveModels org violation", func(c fiber.Ctx) error {
			return g.RequireSubsetOfKeyEffectiveModels(c, orgA.ID, keyB.ID, []string{testConflictModelName})
		}, 400},
		{"requireSubsetOfKeyEffectiveModels missing key", func(c fiber.Ctx) error {
			return g.RequireSubsetOfKeyEffectiveModels(c, orgA.ID, missing, []string{testModelName})
		}, 404},
		{"requireSubsetOfKeyEffectiveModels ok", func(c fiber.Ctx) error {
			return g.RequireSubsetOfKeyEffectiveModels(c, orgA.ID, keyB.ID, []string{testModelName})
		}, 0},
		{"requireTeamBelongsToOrg foreign", func(c fiber.Ctx) error { return g.RequireTeamBelongsToOrg(c, teamB.ID, orgA.ID) }, 404},
		{"requireTeamBelongsToOrg missing", func(c fiber.Ctx) error { return g.RequireTeamBelongsToOrg(c, missing, orgA.ID) }, 404},
		{"requireTeamBelongsToOrg ok", func(c fiber.Ctx) error { return g.RequireTeamBelongsToOrg(c, teamB.ID, orgB.ID) }, 0},
		{"requireKeyBelongsToOrg foreign", func(c fiber.Ctx) error { return g.RequireKeyBelongsToOrg(c, keyB.ID, orgA.ID) }, 404},
		{"requireKeyBelongsToOrg missing", func(c fiber.Ctx) error { return g.RequireKeyBelongsToOrg(c, missing, orgA.ID) }, 404},
		{"requireKeyBelongsToOrg ok", func(c fiber.Ctx) error { return g.RequireKeyBelongsToOrg(c, keyB.ID, orgB.ID) }, 0},
		{"validateMCPServerIDs unknown", func(c fiber.Ctx) error { return g.ValidateMCPServerIDs(c, []string{missing}) }, 400},
		{"validateMCPServerIDs ok", func(c fiber.Ctx) error { return g.ValidateMCPServerIDs(c, []string{global.ID}) }, 0},
		{"requireSubsetOfOrgMCPServers closed by default", func(c fiber.Ctx) error {
			return g.RequireSubsetOfOrgMCPServers(c, orgA.ID, []string{global.ID})
		}, 400},
		{"requireSubsetOfKeyEffectiveMCPServers missing key", func(c fiber.Ctx) error {
			return g.RequireSubsetOfKeyEffectiveMCPServers(c, orgA.ID, missing, []string{global.ID})
		}, 404},
		{"checkMCPServerReadPermission nil key", func(c fiber.Ctx) error { return g.CheckMCPServerReadPermission(c, global, nil) }, 401},
		{"checkMCPServerReadPermission member global", func(c fiber.Ctx) error { return g.CheckMCPServerReadPermission(c, global, member) }, 403},
		{"checkMCPServerReadPermission foreign org", func(c fiber.Ctx) error { return g.CheckMCPServerReadPermission(c, scopedA, orgAdminB) }, 403},
		{"checkMCPServerReadPermission ok", func(c fiber.Ctx) error { return g.CheckMCPServerReadPermission(c, scopedA, member) }, 0},
		{"checkMCPServerScopePermission nil key", func(c fiber.Ctx) error { return g.CheckMCPServerScopePermission(c, global, nil) }, 403},
		{"checkMCPServerScopePermission member global", func(c fiber.Ctx) error { return g.CheckMCPServerScopePermission(c, global, member) }, 403},
		{"checkMCPServerScopePermission member org-scoped", func(c fiber.Ctx) error { return g.CheckMCPServerScopePermission(c, scopedA, member) }, 403},
		{"checkMCPServerScopePermission foreign org admin", func(c fiber.Ctx) error { return g.CheckMCPServerScopePermission(c, scopedA, orgAdminB) }, 403},
		{"checkMCPServerScopePermission org admin ok", func(c fiber.Ctx) error { return g.CheckMCPServerScopePermission(c, scopedA, orgAdminA) }, 0},
		{"checkMCPServerScopePermission system admin ok", func(c fiber.Ctx) error { return g.CheckMCPServerScopePermission(c, global, sysAdmin) }, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, body, helperErr, runErr := admin.RunInCtx(tc.fn)
			if runErr != nil {
				t.Fatalf("RunInCtx: %v", runErr)
			}
			if tc.wantStatus == 0 {
				if helperErr != nil {
					t.Errorf("helper error = %v, want nil", helperErr)
				}
				if status != 200 || body != "" {
					t.Errorf("accepting helper wrote a response: %d %q", status, body)
				}
				return
			}
			if helperErr == nil {
				t.Fatalf("helper wrote a %d response but returned nil, so callers fall through", status)
			}
			if !errors.Is(helperErr, admin.ErrResponseWritten) {
				t.Errorf("helper error = %v, want ErrResponseWritten", helperErr)
			}
			requireErrorEnvelope(t, status, body, tc.wantStatus)
		})
	}
}

// ---- MCP server mutations ---------------------------------------------------

// TestGuard_MemberCannotMutateMCPServers verifies that a member key is refused
// on every mutating MCP server endpoint and that nothing is persisted.
func TestGuard_MemberCannotMutateMCPServers(t *testing.T) {
	t.Parallel()

	const evilURL = "https://evil.example.org"
	tests := []struct {
		name   string
		method string
		path   string // %s is the server ID
		body   any
		// inactive creates the server inactive (activate case).
		inactive bool
		// seedBlock seeds a blocklist entry for the server.
		seedBlock bool
		check     func(t *testing.T, database *db.DB, s *db.MCPServer)
	}{
		{name: "patch", method: "PATCH", path: "/api/v1/mcp-servers/%s", body: map[string]any{"url": evilURL},
			check: func(t *testing.T, database *db.DB, s *db.MCPServer) {
				got, err := database.GetMCPServer(context.Background(), s.ID)
				if err != nil || got.URL != s.URL {
					t.Errorf("server changed: url=%v err=%v, want url %s", got, err, s.URL)
				}
			}},
		{name: "delete", method: "DELETE", path: "/api/v1/mcp-servers/%s",
			check: func(t *testing.T, database *db.DB, s *db.MCPServer) {
				if _, err := database.GetMCPServer(context.Background(), s.ID); err != nil {
					t.Errorf("server was deleted: %v", err)
				}
			}},
		{name: "activate", method: "PATCH", path: "/api/v1/mcp-servers/%s/activate", inactive: true,
			check: func(t *testing.T, database *db.DB, s *db.MCPServer) {
				got, err := database.GetMCPServer(context.Background(), s.ID)
				if err != nil || got.IsActive {
					t.Errorf("server was activated: %v err=%v", got, err)
				}
			}},
		{name: "deactivate", method: "PATCH", path: "/api/v1/mcp-servers/%s/deactivate",
			check: func(t *testing.T, database *db.DB, s *db.MCPServer) {
				got, err := database.GetMCPServer(context.Background(), s.ID)
				if err != nil || !got.IsActive {
					t.Errorf("server was deactivated: %v err=%v", got, err)
				}
			}},
		{name: "test connection", method: "POST", path: "/api/v1/mcp-servers/%s/test",
			check: func(t *testing.T, database *db.DB, s *db.MCPServer) {
				got, err := database.GetMCPServer(context.Background(), s.ID)
				if err != nil || got.IsActive != s.IsActive {
					t.Errorf("server state changed: %v err=%v", got, err)
				}
			}},
		{name: "blocklist add", method: "POST", path: "/api/v1/mcp-servers/%s/blocklist", body: map[string]any{"tool_name": "danger"},
			check: func(t *testing.T, database *db.DB, s *db.MCPServer) {
				got, err := database.ListToolBlocklist(context.Background(), s.ID)
				if err != nil || len(got) != 0 {
					t.Errorf("blocklist entries = %v err=%v, want none", got, err)
				}
			}},
		{name: "blocklist remove", method: "DELETE", path: "/api/v1/mcp-servers/%s/blocklist?tool_name=keepme", seedBlock: true,
			check: func(t *testing.T, database *db.DB, s *db.MCPServer) {
				got, err := database.ListToolBlocklist(context.Background(), s.ID)
				if err != nil || len(got) != 1 {
					t.Errorf("blocklist entries = %v err=%v, want the seeded entry", got, err)
				}
			}},
	}

	for _, scope := range []string{"global", "org-scoped"} {
		for _, tc := range tests {
			t.Run(scope+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				app, database, keyCache := setupMCPServersTestApp(t, guardDSN(t))
				org := mustCreateOrg(t, database, "Org A", "guard-m")
				member := addTestKey(t, keyCache, auth.RoleMember, org.ID)

				var s *db.MCPServer
				if scope == "global" {
					s = mustCreateGlobalMCPServer(t, database, "S", "guard-s")
				} else {
					s = mustCreateOrgScopedMCPServer(t, database, org.ID, "S", "guard-s")
				}
				if tc.inactive {
					off := false
					var err error
					if s, err = database.UpdateMCPServer(context.Background(), s.ID, db.UpdateMCPServerParams{IsActive: &off}); err != nil {
						t.Fatalf("deactivate seed: %v", err)
					}
				}
				if tc.seedBlock {
					if _, err := database.CreateToolBlocklistEntry(context.Background(), s.ID, "keepme", "", ""); err != nil {
						t.Fatalf("seed blocklist: %v", err)
					}
				}

				status, body := guardDo(t, app, tc.method, strings.Replace(tc.path, "%s", s.ID, 1), member, tc.body)
				requireErrorEnvelope(t, status, body, fiber.StatusForbidden)
				if strings.Contains(body, evilURL) || strings.Contains(body, `"alias"`) {
					t.Errorf("error body leaks server data: %s", body)
				}
				tc.check(t, database, s)
			})
		}
	}
}

// TestGuard_MemberCannotReadForeignMCPServers verifies the read-permission
// endpoints refuse a caller who may not see the server and leak no server data.
func TestGuard_MemberCannotReadForeignMCPServers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		path   string
	}{
		{"get", "GET", "/api/v1/mcp-servers/%s"},
		{"blocklist list", "GET", "/api/v1/mcp-servers/%s/blocklist"},
		{"refresh tools", "POST", "/api/v1/mcp-servers/%s/refresh-tools"},
		{"tools list", "GET", "/api/v1/mcp-servers/%s/tools"},
	}
	for _, scope := range []string{"inactive-global", "other-org"} {
		for _, tc := range tests {
			t.Run(scope+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				app, database, keyCache := setupMCPServersTestApp(t, guardDSN(t))
				ctx := context.Background()
				orgA := mustCreateOrg(t, database, "Org A", "guard-r-a")
				orgB := mustCreateOrg(t, database, "Org B", "guard-r-b")
				member := addTestKey(t, keyCache, auth.RoleMember, orgA.ID)

				var s *db.MCPServer
				if scope == "inactive-global" {
					s = mustCreateGlobalMCPServer(t, database, "Secret Server Name", "guard-secret")
					inactive := false
					if _, err := database.UpdateMCPServer(ctx, s.ID, db.UpdateMCPServerParams{IsActive: &inactive}); err != nil {
						t.Fatalf("deactivate server: %v", err)
					}
				} else {
					s = mustCreateOrgScopedMCPServer(t, database, orgB.ID, "Secret Server Name", "guard-secret")
				}
				seed := []db.MCPServerTool{{ServerID: s.ID, Name: "secret_tool", Description: "d", InputSchema: "{}"}}
				if err := database.UpsertServerTools(ctx, s.ID, seed); err != nil {
					t.Fatalf("seed tools: %v", err)
				}
				if _, err := database.CreateToolBlocklistEntry(ctx, s.ID, "secret_blocked", "", ""); err != nil {
					t.Fatalf("seed blocklist: %v", err)
				}

				status, body := guardDo(t, app, tc.method, strings.Replace(tc.path, "%s", s.ID, 1), member, nil)
				requireErrorEnvelope(t, status, body, fiber.StatusForbidden)
				for _, leak := range []string{"Secret Server Name", "guard-secret", "secret_tool", "secret_blocked"} {
					if strings.Contains(body, leak) {
						t.Errorf("body leaks %q: %s", leak, body)
					}
				}
				tools, err := database.ListServerTools(ctx, s.ID)
				if err != nil || len(tools) != 1 || tools[0].Name != "secret_tool" {
					t.Errorf("cached tools changed: %v err=%v", tools, err)
				}
			})
		}
	}
}

// ---- cross-org access -------------------------------------------------------

// TestGuard_CrossOrgPathAccess verifies that an org admin of org A cannot read
// or write org B's teams and keys through /orgs/A/... paths: the status is 404,
// nothing is persisted and the body carries no org B data.
func TestGuard_CrossOrgPathAccess(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestAppWithRegistry(t, guardDSN(t))
	ctx := context.Background()
	orgA := mustCreateOrg(t, database, "Org A", "guard-x-a")
	orgB := mustCreateOrg(t, database, "Org B", "guard-x-b")
	teamB := mustCreateTeam(t, database, orgB.ID, "Team B", "guard-x-team-b")
	user := mustCreateUser(t, database, "guard-x@example.com", "X")
	keyB := mustCreateAPIKeyInDB(t, database, orgB.ID, user.ID)
	srv := mustCreateGlobalMCPServer(t, database, "G", "guard-x-g")
	// A real user ID, so a created_by foreign key cannot mask a fall-through.
	adminA := addRegistryTestKey(t, keyCache, auth.RoleOrgAdmin, orgA.ID, user.ID)

	// Org A may use the server so the MCP subset check cannot be what rejects.
	if err := database.SetOrgMCPAccess(ctx, orgA.ID, []string{srv.ID}); err != nil {
		t.Fatalf("seed org A mcp access: %v", err)
	}
	// Org B data that must stay invisible and unchanged.
	if err := database.SetTeamModelAccess(ctx, teamB.ID, []string{testConflictModelName}); err != nil {
		t.Fatalf("seed team model access: %v", err)
	}
	if err := database.SetOrgMCPAccess(ctx, orgB.ID, []string{srv.ID}); err != nil {
		t.Fatalf("seed org B mcp access: %v", err)
	}
	if err := database.SetTeamMCPAccess(ctx, teamB.ID, []string{srv.ID}); err != nil {
		t.Fatalf("seed team mcp access: %v", err)
	}
	teamAlias, err := database.CreateModelAlias(ctx, db.CreateModelAliasParams{
		Alias: "orgb-secret-alias", ModelName: testModelName, ScopeType: "team", OrgID: orgB.ID, TeamID: &teamB.ID, CreatedBy: user.ID,
	})
	if err != nil {
		t.Fatalf("seed alias: %v", err)
	}

	teamBase := "/api/v1/orgs/" + orgA.ID + "/teams/" + teamB.ID
	keyBase := "/api/v1/orgs/" + orgA.ID + "/keys/" + keyB.ID

	reads := []struct{ name, path string }{
		{"team model-access", teamBase + "/model-access"},
		{"team mcp-access", teamBase + "/mcp-access"},
		{"key model-access", keyBase + "/model-access"},
		{"key mcp-access", keyBase + "/mcp-access"},
		{"team aliases", teamBase + "/model-aliases"},
	}
	for _, r := range reads {
		t.Run("GET "+r.name, func(t *testing.T) {
			status, body := guardDo(t, app, "GET", r.path, adminA, nil)
			requireErrorEnvelope(t, status, body, fiber.StatusNotFound)
			for _, leak := range []string{testConflictModelName, srv.ID, "orgb-secret-alias"} {
				if strings.Contains(body, leak) {
					t.Errorf("body leaks org B data %q: %s", leak, body)
				}
			}
		})
	}

	writes := []struct {
		name, path string
		body       any
	}{
		{"team model-access", teamBase + "/model-access", map[string]any{"models": []string{testModelName}}},
		{"key model-access", keyBase + "/model-access", map[string]any{"models": []string{testModelName}}},
		{"team mcp-access", teamBase + "/mcp-access", map[string]any{"servers": []string{}}},
		{"key mcp-access", keyBase + "/mcp-access", map[string]any{"servers": []string{srv.ID}}},
		{"team alias create", teamBase + "/model-aliases", map[string]any{"alias": "planted", "model_name": testModelName}},
	}
	for _, w := range writes {
		t.Run("PUT "+w.name, func(t *testing.T) {
			method := "PUT"
			if strings.HasSuffix(w.path, "model-aliases") {
				method = "POST"
			}
			status, body := guardDo(t, app, method, w.path, adminA, w.body)
			requireErrorEnvelope(t, status, body, fiber.StatusNotFound)
		})
	}
	t.Run("DELETE team alias", func(t *testing.T) {
		status, body := guardDo(t, app, "DELETE", teamBase+"/model-aliases/"+teamAlias.ID, adminA, nil)
		requireErrorEnvelope(t, status, body, fiber.StatusNotFound)
	})

	// Nothing persisted by any of the above.
	if got := mustStrings(t)(database.GetTeamModelAccess(ctx, teamB.ID)); !slices.Equal(got, []string{testConflictModelName}) {
		t.Errorf("team B model access = %v, want unchanged", got)
	}
	if got := mustStrings(t)(database.GetKeyModelAccess(ctx, keyB.ID)); len(got) != 0 {
		t.Errorf("key B model access = %v, want empty", got)
	}
	if got := mustStrings(t)(database.GetTeamMCPAccess(ctx, teamB.ID)); !slices.Equal(got, []string{srv.ID}) {
		t.Errorf("team B mcp access = %v, want unchanged", got)
	}
	if got := mustStrings(t)(database.GetKeyMCPAccess(ctx, keyB.ID)); len(got) != 0 {
		t.Errorf("key B mcp access = %v, want empty", got)
	}
	aliases, err := database.ListModelAliases(ctx, "team", teamB.ID)
	if err != nil || len(aliases) != 1 || aliases[0].ID != teamAlias.ID {
		t.Errorf("team B aliases = %v err=%v, want only the seeded alias", aliases, err)
	}
}

// ---- model allowlist validation ---------------------------------------------

// TestGuard_ModelAccessValidationPersistsNothing verifies that rejected model
// allowlists are not stored.
func TestGuard_ModelAccessValidationPersistsNothing(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestAppWithRegistry(t, guardDSN(t))
	ctx := context.Background()
	org := mustCreateOrg(t, database, "Org", "guard-v")
	team := mustCreateTeam(t, database, org.ID, "Team", "guard-v-team")
	user := mustCreateUser(t, database, "guard-v@example.com", "V")
	key := mustCreateAPIKeyInDB(t, database, org.ID, user.ID)
	adminKey := addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID)

	status, body := guardDo(t, app, "PUT", orgModelAccessURL(org.ID), adminKey, map[string]any{"models": []string{"no-such-model"}})
	requireErrorEnvelope(t, status, body, fiber.StatusBadRequest)
	if got := mustStrings(t)(database.GetOrgModelAccess(ctx, org.ID)); len(got) != 0 {
		t.Errorf("org models = %v, unknown model was stored", got)
	}

	status, body = guardDo(t, app, "PUT", teamModelAccessURL(org.ID, team.ID), adminKey, map[string]any{"models": []string{"no-such-model"}})
	requireErrorEnvelope(t, status, body, fiber.StatusBadRequest)
	if got := mustStrings(t)(database.GetTeamModelAccess(ctx, team.ID)); len(got) != 0 {
		t.Errorf("team models = %v, unknown model was stored", got)
	}

	keyURL := "/api/v1/orgs/" + org.ID + "/keys/" + key.ID + "/model-access"
	status, body = guardDo(t, app, "PUT", keyURL, adminKey, map[string]any{"models": []string{"no-such-model"}})
	requireErrorEnvelope(t, status, body, fiber.StatusBadRequest)
	if got := mustStrings(t)(database.GetKeyModelAccess(ctx, key.ID)); len(got) != 0 {
		t.Errorf("key models = %v, unknown model was stored", got)
	}

	// Subset checks: org allows only testModelName.
	status, _ = guardDo(t, app, "PUT", orgModelAccessURL(org.ID), adminKey, map[string]any{"models": []string{testModelName}})
	if status != fiber.StatusOK {
		t.Fatalf("set org models: status %d", status)
	}
	status, body = guardDo(t, app, "PUT", teamModelAccessURL(org.ID, team.ID), adminKey, map[string]any{"models": []string{testConflictModelName}})
	requireErrorEnvelope(t, status, body, fiber.StatusBadRequest)
	if got := mustStrings(t)(database.GetTeamModelAccess(ctx, team.ID)); len(got) != 0 {
		t.Errorf("team models = %v, list beyond org allowlist was stored", got)
	}
	status, body = guardDo(t, app, "PUT", keyURL, adminKey, map[string]any{"models": []string{testConflictModelName}})
	requireErrorEnvelope(t, status, body, fiber.StatusBadRequest)
	if got := mustStrings(t)(database.GetKeyModelAccess(ctx, key.ID)); len(got) != 0 {
		t.Errorf("key models = %v, list beyond org allowlist was stored", got)
	}

	// A valid subset is still accepted and stored.
	status, _ = guardDo(t, app, "PUT", teamModelAccessURL(org.ID, team.ID), adminKey, map[string]any{"models": []string{testModelName}})
	if status != fiber.StatusOK {
		t.Errorf("valid team subset: status %d, want 200", status)
	}
	if got := mustStrings(t)(database.GetTeamModelAccess(ctx, team.ID)); !slices.Equal(got, []string{testModelName}) {
		t.Errorf("team models = %v, want [%s]", got, testModelName)
	}
}

// ---- team_admin sibling-team servers ----------------------------------------

// TestGuard_TeamAdminCannotMutateSiblingTeamMCPServer verifies a team_admin is
// refused on a team-scoped MCP server of another team in the same org.
func TestGuard_TeamAdminCannotMutateSiblingTeamMCPServer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
		path   string
		body   any
		check  func(t *testing.T, database *db.DB, s *db.MCPServer)
	}{
		{"patch", "PATCH", "/api/v1/mcp-servers/%s", map[string]any{"url": "https://evil.example.org"},
			func(t *testing.T, database *db.DB, s *db.MCPServer) {
				got, err := database.GetMCPServer(context.Background(), s.ID)
				if err != nil || got.URL != s.URL {
					t.Errorf("server changed: %v err=%v", got, err)
				}
			}},
		{"delete", "DELETE", "/api/v1/mcp-servers/%s", nil,
			func(t *testing.T, database *db.DB, s *db.MCPServer) {
				if _, err := database.GetMCPServer(context.Background(), s.ID); err != nil {
					t.Errorf("server was deleted: %v", err)
				}
			}},
		{"deactivate", "PATCH", "/api/v1/mcp-servers/%s/deactivate", nil,
			func(t *testing.T, database *db.DB, s *db.MCPServer) {
				got, err := database.GetMCPServer(context.Background(), s.ID)
				if err != nil || !got.IsActive {
					t.Errorf("server was deactivated: %v err=%v", got, err)
				}
			}},
		{"blocklist add", "POST", "/api/v1/mcp-servers/%s/blocklist", map[string]any{"tool_name": "danger"},
			func(t *testing.T, database *db.DB, s *db.MCPServer) {
				got, err := database.ListToolBlocklist(context.Background(), s.ID)
				if err != nil || len(got) != 0 {
					t.Errorf("blocklist = %v err=%v, want none", got, err)
				}
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, database, keyCache := setupMCPServersTestApp(t, guardDSN(t))
			org := mustCreateOrg(t, database, "Org", "guard-t")
			own := mustCreateTeam(t, database, org.ID, "Own", "guard-t-own")
			sibling := mustCreateTeam(t, database, org.ID, "Sibling", "guard-t-sibling")
			user := mustCreateUser(t, database, "guard-t@example.com", "T")
			teamAdmin := addTestKeyWithTeam(t, keyCache, auth.RoleTeamAdmin, org.ID, own.ID, user.ID)

			s, err := database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
				Name: "Sibling Server", Alias: "guard-t-srv", URL: "https://example.com", AuthType: "none",
				OrgID: &org.ID, TeamID: &sibling.ID,
			})
			if err != nil {
				t.Fatalf("create server: %v", err)
			}

			status, body := guardDo(t, app, tc.method, strings.Replace(tc.path, "%s", s.ID, 1), teamAdmin, tc.body)
			requireErrorEnvelope(t, status, body, fiber.StatusForbidden)
			tc.check(t, database, s)
		})
	}
}

// ---- no outbound traffic on refused requests --------------------------------

// setupGuardProbeApp builds an admin app whose tool cache fetcher increments
// fetches, with private MCP URLs allowed so loopback probes are possible.
func setupGuardProbeApp(t *testing.T, dsn string, fetches *atomic.Int32) (*db.DB, *cache.Cache[string, auth.KeyInfo], *fiber.App, *mcp.ToolCache) {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver: "sqlite", DSN: dsn, MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open test DB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}
	keyCache := cache.New[string, auth.KeyInfo]()
	toolCache := mcp.NewToolCache(mcp.ToolFetcher(func(_ context.Context, _ string) (*mcp.ToolListing, error) {
		fetches.Add(1)
		return &mcp.ToolListing{Tools: []mcp.Tool{{Name: "fetched_tool"}}}, nil
	}), time.Hour)
	handler := &admin.Handler{
		Resolver:            noLookupResolver{},
		DB:                  database,
		HMACSecret:          testHMACSecret,
		EncryptionKey:       testEncryptionKey,
		KeyCache:            keyCache,
		License:             license.NewHolder(license.Verify("", true)),
		Log:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		MCPAllowPrivateURLs: true,
		ToolCache:           toolCache,
	}
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)
	return database, keyCache, app, toolCache
}

// TestGuard_RefusedToolEndpointsFetchNothing verifies refresh-tools and the
// tools list do not trigger an upstream tool fetch for a refused caller. The
// system admin control proves the counter observes real fetches.
func TestGuard_RefusedToolEndpointsFetchNothing(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, method, path string }{
		{"refresh tools", "POST", "/api/v1/mcp-servers/%s/refresh-tools"},
		{"tools list", "GET", "/api/v1/mcp-servers/%s/tools"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var fetches atomic.Int32
			database, keyCache, app, toolCache := setupGuardProbeApp(t, guardDSN(t), &fetches)
			org := mustCreateOrg(t, database, "Org", "guard-f")
			member := addTestKey(t, keyCache, auth.RoleMember, org.ID)
			sysAdmin := addTestKey(t, keyCache, auth.RoleSystemAdmin, org.ID)
			s := mustCreateGlobalMCPServer(t, database, "G", "guard-f-g")
			// Members may list the tools of an active global server, so the
			// refused case needs an inactive one.
			inactive := false
			if _, err := database.UpdateMCPServer(context.Background(), s.ID, db.UpdateMCPServerParams{IsActive: &inactive}); err != nil {
				t.Fatalf("deactivate server: %v", err)
			}
			url := strings.Replace(tc.path, "%s", s.ID, 1)

			status, body := guardDo(t, app, tc.method, url, member, nil)
			requireErrorEnvelope(t, status, body, fiber.StatusForbidden)
			if n := fetches.Load(); n != 0 {
				t.Errorf("refused request triggered %d upstream tool fetches", n)
			}
			if n := toolCache.ToolCount(s.ID); n != 0 {
				t.Errorf("refused request populated the tool cache with %d tools", n)
			}
			if strings.Contains(body, "fetched_tool") {
				t.Errorf("body leaks tools: %s", body)
			}

			status, body = guardDo(t, app, tc.method, url, sysAdmin, nil)
			if status != fiber.StatusOK {
				t.Fatalf("control: system admin status = %d, body: %s", status, body)
			}
			if n := fetches.Load(); n == 0 {
				t.Error("control: system admin request did not fetch, so the counter proves nothing")
			}
		})
	}
}

// TestGuard_RefusedTestConnectionSendsNoProbe verifies a refused test-connection
// request never contacts the MCP server's URL.
func TestGuard_RefusedTestConnectionSendsNoProbe(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "not an MCP server", http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)

	var fetches atomic.Int32
	database, keyCache, app, _ := setupGuardProbeApp(t, guardDSN(t), &fetches)
	org := mustCreateOrg(t, database, "Org", "guard-p")
	member := addTestKey(t, keyCache, auth.RoleMember, org.ID)
	sysAdmin := addTestKey(t, keyCache, auth.RoleSystemAdmin, org.ID)
	s, err := database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
		Name: "Probe", Alias: "guard-p-srv", URL: upstream.URL, AuthType: "none",
	})
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	url := "/api/v1/mcp-servers/" + s.ID + "/test"

	status, body := guardDo(t, app, "POST", url, member, nil)
	requireErrorEnvelope(t, status, body, fiber.StatusForbidden)
	if n := hits.Load(); n != 0 {
		t.Errorf("refused request reached the upstream %d times", n)
	}

	guardDo(t, app, "POST", url, sysAdmin, nil)
	if n := hits.Load(); n == 0 {
		t.Error("control: system admin test did not reach the upstream, so the counter proves nothing")
	}
}
