package admin_test

// Isolation tests for personal (user-scoped) MCP servers: REST management,
// the MCP proxy, CallMCPTool, alias shadowing, scope-change notifications and
// the per-org switch. Real SQLite throughout.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/metrics"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/internal/usage"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

type scopeNotification struct {
	before   *mcp.NotifiedServerScope
	serverID string
}

type personalFixture struct {
	app      *fiber.App
	handler  *admin.Handler
	database *db.DB
	org1     *db.Org
	org2     *db.Org

	owner, other, orgAdmin, sysAdmin, outsider *db.User

	ownerKey, otherKey, orgAdminKey, sysAdminKey, outsiderKey, outsiderAdminKey, saKey, teamKey string

	keyCache *cache.Cache[string, auth.KeyInfo]
	keyInfos map[string]auth.KeyInfo // key hash -> entry, to restore after a reload

	mu            sync.Mutex
	notifications []scopeNotification
}

func (f *personalFixture) notified() []scopeNotification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]scopeNotification(nil), f.notifications...)
}

func newPersonalFixture(t *testing.T, name string, withCache bool) *personalFixture {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver:          "sqlite",
		DSN:             "file:" + name + "?mode=memory&cache=private",
		MaxOpenConns:    1,
		MaxIdleConns:    1,
		ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open test DB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	f := &personalFixture{database: database}
	f.org1 = mustCreateOrg(t, database, "Personal 1", "personal-1-"+name)
	f.org2 = mustCreateOrg(t, database, "Personal 2", "personal-2-"+name)
	mk := func(email, orgID, role string) *db.User {
		u := mustCreateUser(t, database, email, email)
		if _, merr := database.CreateOrgMembership(ctx, db.CreateOrgMembershipParams{OrgID: orgID, UserID: u.ID, Role: role}); merr != nil {
			t.Fatalf("CreateOrgMembership %s: %v", email, merr)
		}
		return u
	}
	f.owner = mk("owner@"+name+".test", f.org1.ID, auth.RoleMember)
	f.other = mk("other@"+name+".test", f.org1.ID, auth.RoleMember)
	f.orgAdmin = mk("orgadmin@"+name+".test", f.org1.ID, auth.RoleOrgAdmin)
	f.sysAdmin = mk("sysadmin@"+name+".test", f.org1.ID, auth.RoleOrgAdmin)
	f.outsider = mk("outsider@"+name+".test", f.org2.ID, auth.RoleMember)

	keyCache := cache.New[string, auth.KeyInfo]()
	f.keyCache = keyCache
	f.keyInfos = make(map[string]auth.KeyInfo)
	key := func(id, keyType, role, orgID, userID string) string {
		ki := auth.KeyInfo{ID: id, KeyType: keyType, Role: role, OrgID: orgID, UserID: userID, Name: "test " + id}
		plaintext := addTestKeyInfo(t, keyCache, ki)
		f.keyInfos[keygen.Hash(plaintext, testHMACSecret)] = ki
		return plaintext
	}
	f.ownerKey = key("k-owner", keygen.KeyTypeUser, auth.RoleMember, f.org1.ID, f.owner.ID)
	f.otherKey = key("k-other", keygen.KeyTypeUser, auth.RoleMember, f.org1.ID, f.other.ID)
	f.orgAdminKey = key("k-orgadmin", keygen.KeyTypeUser, auth.RoleOrgAdmin, f.org1.ID, f.orgAdmin.ID)
	f.sysAdminKey = key("k-sysadmin", keygen.KeyTypeUser, auth.RoleSystemAdmin, f.org1.ID, f.sysAdmin.ID)
	f.outsiderKey = key("k-outsider", keygen.KeyTypeUser, auth.RoleMember, f.org2.ID, f.outsider.ID)
	f.outsiderAdminKey = key("k-outsider-admin", keygen.KeyTypeUser, auth.RoleOrgAdmin, f.org2.ID, f.outsider.ID)
	f.saKey = key("k-sa", keygen.KeyTypeSA, auth.RoleMember, f.org1.ID, "")
	f.teamKey = key("k-team", keygen.KeyTypeTeam, auth.RoleMember, f.org1.ID, "")

	mcpServer := mcp.NewServer("voidllm", "test")
	if err := mcp.RegisterVoidLLMTools(mcpServer, mcpTestDeps()); err != nil {
		t.Fatalf("RegisterVoidLLMTools: %v", err)
	}
	h := &admin.Handler{
		Resolver:            noLookupResolver{},
		DB:                  database,
		HMACSecret:          testHMACSecret,
		EncryptionKey:       testEncryptionKey,
		KeyCache:            keyCache,
		License:             license.NewHolder(license.Verify("", true)),
		Log:                 noopLogger(t),
		MCPServer:           mcpServer,
		MCPCallTimeout:      5 * time.Second,
		MCPAllowPrivateURLs: true,
		NotifyMCPServerScopeChange: func(before *mcp.NotifiedServerScope, serverID string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.notifications = append(f.notifications, scopeNotification{before: before, serverID: serverID})
		},
	}
	if withCache {
		h.MCPServerCache = proxy.NewMCPServerCache()
	}
	f.handler = h
	f.app = fiber.New()
	admin.RegisterRoutes(f.app, h, keyCache, testHMACSecret, nil)
	return f
}

// restoreKeys re-seeds the cache-only test keys. Org mutations reload the key
// cache from the database, which does not hold these synthetic keys.
func (f *personalFixture) restoreKeys() {
	for hash, ki := range f.keyInfos {
		f.keyCache.Set(hash, ki)
	}
}

// reloadCache refreshes the handler's server cache from the database, as the
// periodic refresh and every admin mutation do.
func (f *personalFixture) reloadCache(t *testing.T) {
	t.Helper()
	if f.handler.MCPServerCache == nil {
		return
	}
	all, err := f.database.LoadAllActiveMCPServers(context.Background())
	if err != nil {
		t.Fatalf("LoadAllActiveMCPServers: %v", err)
	}
	f.handler.MCPServerCache.LoadAll(all)
}

func (f *personalFixture) status(t *testing.T, method, path, key string, body any) int {
	t.Helper()
	resp := mcpServerRequest(t, f.app, method, path, key, body)
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func (f *personalFixture) createPersonal(t *testing.T, key, alias, upstream string) map[string]any {
	t.Helper()
	resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", key, map[string]any{
		"name": alias, "alias": alias, "url": upstream, "auth_type": "bearer", "auth_token": "secret-token",
		"protocol_version": "2026-07-28",
	})
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != fiber.StatusCreated {
		t.Fatalf("create personal %s: status %d: %s", alias, resp.StatusCode, raw)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return m
}

func upstreamCounting(t *testing.T, tag string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":%q}]}}`, tag)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func proxyBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return string(raw)
}

const toolsCallBody = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"t","arguments":{}}}`

func TestPersonalMCP_RESTIsolationMatrix(t *testing.T) {
	t.Parallel()
	f := newPersonalFixture(t, "TestPersonalMCP_RESTIsolationMatrix", true)
	var hits atomic.Int32
	up := upstreamCounting(t, "up", &hits)

	created := f.createPersonal(t, f.ownerKey, "mine", up.URL)
	id := created["id"].(string)
	if created["scope"] != "user" || created["owner_user_id"] != f.owner.ID || created["org_id"] != f.org1.ID {
		t.Fatalf("created = %v, want scope user owned by the caller in the caller org", created)
	}
	if _, leaked := created["auth_token"]; leaked || created["has_auth_token"] != true {
		t.Errorf("response must report has_auth_token without the token: %v", created)
	}

	callers := []struct {
		name, key                                       string
		get, patch, test, blocklist, deactivate, delete int
	}{
		{"owner", f.ownerKey, 200, 200, 200, 200, 200, -1},
		{"org admin", f.orgAdminKey, 200, 404, 404, 404, 404, -1},
		{"system admin", f.sysAdminKey, 200, 404, 404, 404, 404, -1},
		{"other member", f.otherKey, 404, 404, 404, 404, 404, 404},
		{"other org member", f.outsiderKey, 404, 404, 404, 404, 404, 404},
		{"other org admin", f.outsiderAdminKey, 404, 404, 404, 404, 404, 404},
		{"service account key", f.saKey, 404, 404, 404, 404, 404, 404},
		{"team key", f.teamKey, 404, 404, 404, 404, 404, 404},
	}
	base := "/api/v1/mcp-servers/" + id
	for _, c := range callers {
		checks := []struct {
			what, method, path string
			body               any
			want               int
		}{
			{"get", http.MethodGet, base, nil, c.get},
			{"patch", http.MethodPatch, base, map[string]any{"name": "renamed"}, c.patch},
			{"test", http.MethodPost, base + "/test", nil, c.test},
			{"blocklist", http.MethodGet, base + "/blocklist", nil, c.blocklist},
			{"deactivate", http.MethodPatch, base + "/deactivate", nil, c.deactivate},
		}
		for _, ck := range checks {
			if got := f.status(t, ck.method, ck.path, c.key, ck.body); got != ck.want {
				t.Errorf("%s %s %s = %d, want %d", c.name, ck.method, ck.what, got, ck.want)
			}
			if c.name == "owner" && ck.what == "deactivate" {
				f.status(t, http.MethodPatch, base+"/activate", c.key, nil)
			}
		}
		if c.delete != -1 {
			if got := f.status(t, http.MethodDelete, base, c.key, nil); got != c.delete {
				t.Errorf("%s delete = %d, want %d", c.name, got, c.delete)
			}
		}
	}
	if s, err := f.database.GetMCPServer(context.Background(), id); err != nil || s.Name != "renamed" {
		t.Fatalf("server must survive forbidden deletes and carry the owner's rename: %v %+v", err, s)
	}

	// Listings: own list, org list, personal-server offboarding list.
	listAliases := func(path, key string) []string {
		resp := mcpServerRequest(t, f.app, http.MethodGet, path, key, nil)
		if resp.StatusCode != fiber.StatusOK {
			_ = resp.Body.Close()
			t.Fatalf("GET %s = %d", path, resp.StatusCode)
		}
		var out []string
		for _, e := range decodeMCPServerList(t, resp.Body) {
			out = append(out, e["alias"].(string))
		}
		return out
	}
	if got := listAliases("/api/v1/me/mcp-servers", f.ownerKey); len(got) != 1 || got[0] != "mine" {
		t.Errorf("owner /me list = %v", got)
	}
	if got := listAliases("/api/v1/me/mcp-servers", f.otherKey); len(got) != 0 {
		t.Errorf("other /me list = %v, want empty", got)
	}
	orgList := "/api/v1/orgs/" + f.org1.ID + "/mcp-servers"
	if got := listAliases(orgList, f.ownerKey); len(got) != 1 {
		t.Errorf("owner org list = %v, want the personal server", got)
	}
	for name, key := range map[string]string{"other": f.otherKey, "org admin": f.orgAdminKey, "system admin": f.sysAdminKey} {
		if got := listAliases(orgList, key); len(got) != 0 {
			t.Errorf("%s org list = %v, want no personal server", name, got)
		}
	}
	personalList := orgList + "/personal"
	if got := listAliases(personalList, f.orgAdminKey); len(got) != 1 || got[0] != "mine" {
		t.Errorf("org admin personal list = %v", got)
	}
	for key, want := range map[string]int{f.otherKey: 403, f.outsiderAdminKey: 403, f.saKey: 403} {
		if got := f.status(t, http.MethodGet, personalList, key, nil); got != want {
			t.Errorf("personal list for non-admin key = %d, want %d", got, want)
		}
	}

	// Keys without a user neither list nor create personal servers.
	for _, key := range []string{f.saKey, f.teamKey} {
		if got := f.status(t, http.MethodGet, "/api/v1/me/mcp-servers", key, nil); got != 403 {
			t.Errorf("/me list for key without user = %d, want 403", got)
		}
		body := map[string]any{"name": "x", "alias": "sa-srv", "url": up.URL}
		if got := f.status(t, http.MethodPost, "/api/v1/me/mcp-servers", key, body); got != 403 {
			t.Errorf("/me create for key without user = %d, want 403", got)
		}
	}

	// Org admin offboarding: delete works and notifies with the owner in the snapshot.
	f.mu.Lock()
	f.notifications = nil
	f.mu.Unlock()
	if got := f.status(t, http.MethodDelete, base, f.orgAdminKey, nil); got != 204 {
		t.Fatalf("org admin delete = %d, want 204", got)
	}
	ns := f.notified()
	if len(ns) != 1 || ns[0].before == nil || ns[0].before.OwnerUserID == nil || *ns[0].before.OwnerUserID != f.owner.ID {
		t.Errorf("delete notification = %+v, want a snapshot carrying the owner", ns)
	}
}

func TestPersonalMCP_CreateRulesAndOrgSwitch(t *testing.T) {
	t.Parallel()
	f := newPersonalFixture(t, "TestPersonalMCP_CreateRulesAndOrgSwitch", true)
	var hits atomic.Int32
	up := upstreamCounting(t, "up", &hits)
	create := func(key string, body map[string]any) int {
		return f.status(t, http.MethodPost, "/api/v1/me/mcp-servers", key, body)
	}
	valid := func(alias string) map[string]any {
		return map[string]any{"name": alias, "alias": alias, "url": up.URL, "protocol_version": "2026-07-28"}
	}

	mine := f.createPersonal(t, f.ownerKey, "mine", up.URL)
	if n := f.notified(); len(n) != 1 || n[0].before != nil || n[0].serverID != mine["id"] {
		t.Errorf("create notification = %+v, want (nil, new id)", n)
	}
	if got := create(f.ownerKey, valid("mine")); got != 409 {
		t.Errorf("duplicate alias for same owner = %d, want 409", got)
	}
	if got := create(f.otherKey, valid("mine")); got != 201 {
		t.Errorf("same alias for another user = %d, want 201", got)
	}
	for name, body := range map[string]map[string]any{
		"oauth auth type": {"name": "a", "alias": "oa", "url": up.URL, "auth_type": "oauth", "oauth_client_id": "c", "oauth_client_secret": "s"},
		"oauth fields":    {"name": "a", "alias": "ob", "url": up.URL, "oauth_client_id": "c"},
		"unknown type":    {"name": "a", "alias": "oc", "url": up.URL, "auth_type": "oauth_user"},
		"reserved alias":  {"name": "a", "alias": "voidllm", "url": up.URL},
		"no url":          {"name": "a", "alias": "od"},
	} {
		if got := create(f.ownerKey, body); got != 400 {
			t.Errorf("create with %s = %d, want 400", name, got)
		}
	}
	// PATCH may not move a personal server to a shared-credential auth type.
	if got := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+mine["id"].(string), f.ownerKey, map[string]any{"auth_type": "oauth"}); got != 400 {
		t.Errorf("patch to oauth = %d, want 400", got)
	}

	// Org switch: members cannot flip it, the org admin can; off blocks creation only.
	orgURL := "/api/v1/orgs/" + f.org1.ID
	if got := f.status(t, http.MethodPatch, orgURL, f.ownerKey, map[string]any{"mcp_personal_servers_enabled": false}); got != 403 {
		t.Errorf("member patch org = %d, want 403", got)
	}
	if got := f.status(t, http.MethodPatch, orgURL, f.orgAdminKey, map[string]any{"mcp_personal_servers_enabled": false}); got != 200 {
		t.Fatalf("org admin patch org = %d, want 200", got)
	}
	f.restoreKeys()
	resp := mcpServerRequest(t, f.app, http.MethodGet, orgURL, f.orgAdminKey, nil)
	if org := decodeMCPServerResponse(t, resp.Body); org["mcp_personal_servers_enabled"] != false {
		t.Errorf("org response = %v, want mcp_personal_servers_enabled=false", org["mcp_personal_servers_enabled"])
	}
	resp = mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey, valid("late"))
	raw := proxyBody(t, resp)
	if resp.StatusCode != 403 || !strings.Contains(raw, "feature_disabled") {
		t.Errorf("create with switch off = %d %s, want 403 feature_disabled", resp.StatusCode, raw)
	}
	// Other orgs are unaffected.
	if got := f.status(t, http.MethodPost, "/api/v1/me/mcp-servers", f.outsiderKey, valid("elsewhere")); got != 201 {
		t.Errorf("create in an org with the switch on = %d, want 201", got)
	}
	// Existing personal servers stay usable and manageable while the switch is off.
	f.reloadCache(t)
	if got := proxyStatus(t, f, "mine", f.ownerKey); got != 200 {
		t.Errorf("existing personal server with switch off: proxy status %d, want 200", got)
	}
	if got := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+mine["id"].(string), f.ownerKey, map[string]any{"name": "still-mine"}); got != 200 {
		t.Errorf("existing personal server patch with switch off = %d, want 200", got)
	}
	if got := f.status(t, http.MethodPatch, orgURL, f.orgAdminKey, map[string]any{"mcp_personal_servers_enabled": true}); got != 200 {
		t.Fatalf("re-enable = %d", got)
	}
	f.restoreKeys()
	if got := create(f.ownerKey, valid("late")); got != 201 {
		t.Errorf("create after re-enable = %d, want 201", got)
	}
}

func proxyStatus(t *testing.T, f *personalFixture, alias, key string) int {
	t.Helper()
	resp := proxyPost(t, f.app, alias, key, toolsCallBody)
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestPersonalMCP_ProxyIsolationAndShadowing(t *testing.T) {
	t.Parallel()
	for _, withCache := range []bool{true, false} {
		name := fmt.Sprintf("TestPersonalMCP_ProxyIsolation_cache_%v", withCache)
		t.Run(fmt.Sprintf("cache=%v", withCache), func(t *testing.T) {
			t.Parallel()
			f := newPersonalFixture(t, name, withCache)
			var personalHits, orgHits, otherHits atomic.Int32
			personalUp := upstreamCounting(t, "personal", &personalHits)
			orgUp := upstreamCounting(t, "org", &orgHits)
			otherUp := upstreamCounting(t, "theirs", &otherHits)

			mine := f.createPersonal(t, f.ownerKey, "mine", personalUp.URL)
			f.createPersonal(t, f.ownerKey, "shared", personalUp.URL)
			f.createPersonal(t, f.otherKey, "theirs", otherUp.URL)
			orgSrv, err := f.database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
				Name: "org shared", Alias: "shared", URL: orgUp.URL, AuthType: "none", OrgID: &f.org1.ID, ProtocolVersion: "2026-07-28",
			})
			if err != nil {
				t.Fatalf("create org server: %v", err)
			}
			// Access tables must never grant a personal server to anyone else.
			if err := f.database.SetOrgMCPAccess(context.Background(), f.org1.ID, []string{mine["id"].(string), orgSrv.ID}); err != nil {
				t.Fatalf("SetOrgMCPAccess: %v", err)
			}
			f.reloadCache(t)

			for _, c := range []struct {
				name, key string
				want      int
			}{
				{"owner", f.ownerKey, 200},
				{"other member", f.otherKey, 404},
				{"org admin", f.orgAdminKey, 404},
				{"system admin", f.sysAdminKey, 404},
				{"other org", f.outsiderKey, 404},
				{"service account", f.saKey, 404},
				{"team key", f.teamKey, 404},
			} {
				if got := proxyStatus(t, f, "mine", c.key); got != c.want {
					t.Errorf("%s -> mine: status %d, want %d", c.name, got, c.want)
				}
			}
			if got := personalHits.Load(); got != 1 {
				t.Errorf("personal upstream hits = %d, want 1 (owner only)", got)
			}

			// Alias shadowing: the personal "shared" wins for its owner only.
			personalHits.Store(0)
			orgHits.Store(0)
			resp := proxyPost(t, f.app, "shared", f.ownerKey, toolsCallBody)
			if body := proxyBody(t, resp); !strings.Contains(body, "personal") {
				t.Errorf("owner -> shared = %s, want the personal server", body)
			}
			for name, key := range map[string]string{"other": f.otherKey, "org admin": f.orgAdminKey, "service account": f.saKey} {
				resp := proxyPost(t, f.app, "shared", key, toolsCallBody)
				if body := proxyBody(t, resp); !strings.Contains(body, `"org"`) {
					t.Errorf("%s -> shared = %s, want the org server", name, body)
				}
			}
			if personalHits.Load() != 1 {
				t.Errorf("personal hits after shadowing = %d, want 1", personalHits.Load())
			}
			// Another user's personal alias is unknown to everyone else.
			if got := proxyStatus(t, f, "theirs", f.ownerKey); got != 404 {
				t.Errorf("owner -> theirs = %d, want 404", got)
			}
			if got := proxyStatus(t, f, "theirs", f.otherKey); got != 200 {
				t.Errorf("other -> theirs = %d, want 200", got)
			}
		})
	}
}

func TestPersonalMCP_CallMCPToolIsolation(t *testing.T) {
	t.Parallel()
	f := newPersonalFixture(t, "TestPersonalMCP_CallMCPToolIsolation", true)
	var personalHits, orgHits atomic.Int32
	personalUp := upstreamCounting(t, "personal", &personalHits)
	orgUp := upstreamCounting(t, "org", &orgHits)
	f.createPersonal(t, f.ownerKey, "mine", personalUp.URL)
	f.createPersonal(t, f.ownerKey, "shared", personalUp.URL)
	if _, err := f.database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
		Name: "org shared", Alias: "shared", URL: orgUp.URL, AuthType: "none", OrgID: &f.org1.ID, ProtocolVersion: "2026-07-28",
	}); err != nil {
		t.Fatalf("create org server: %v", err)
	}
	f.reloadCache(t)

	ki := func(userID, role, org string) *auth.KeyInfo {
		return &auth.KeyInfo{ID: "ki-" + userID, KeyType: keygen.KeyTypeUser, Role: role, OrgID: org, UserID: userID}
	}
	call := func(k *auth.KeyInfo, alias string) (string, error) {
		out, err := f.handler.CallMCPTool(context.Background(), k, alias, "t", json.RawMessage(`{}`), true, "")
		return string(out), err
	}

	if out, err := call(ki(f.owner.ID, auth.RoleMember, f.org1.ID), "mine"); err != nil || !strings.Contains(out, "personal") {
		t.Errorf("owner -> mine = %q, %v", out, err)
	}
	for name, k := range map[string]*auth.KeyInfo{
		"other member":     ki(f.other.ID, auth.RoleMember, f.org1.ID),
		"org admin":        ki(f.orgAdmin.ID, auth.RoleOrgAdmin, f.org1.ID),
		"system admin":     ki(f.sysAdmin.ID, auth.RoleSystemAdmin, f.org1.ID),
		"other org":        ki(f.outsider.ID, auth.RoleMember, f.org2.ID),
		"key without user": ki("", auth.RoleMember, f.org1.ID),
	} {
		if _, err := call(k, "mine"); err == nil {
			t.Errorf("%s -> mine: want an error", name)
		}
		if out, err := call(k, "shared"); name == "other member" || name == "org admin" || name == "key without user" {
			if err == nil && strings.Contains(out, "personal") {
				t.Errorf("%s -> shared reached the personal server", name)
			}
		}
	}
	if got := personalHits.Load(); got != 1 {
		t.Errorf("personal upstream hits = %d, want exactly the owner's call", got)
	}
	if out, err := call(ki(f.owner.ID, auth.RoleMember, f.org1.ID), "shared"); err != nil || !strings.Contains(out, "personal") {
		t.Errorf("owner -> shared = %q, %v; want the personal server", out, err)
	}
}

func TestPersonalMCP_HealthIsolation(t *testing.T) {
	t.Parallel()
	database, keyCache := openMCPHealthScopeDB(t, "file:TestPersonalMCP_HealthIsolation?mode=memory&cache=private")
	ctx := context.Background()
	org := mustCreateOrg(t, database, "Health Personal", "health-personal")
	mk := func(email, role string) *db.User {
		u := mustCreateUser(t, database, email, email)
		if _, err := database.CreateOrgMembership(ctx, db.CreateOrgMembershipParams{OrgID: org.ID, UserID: u.ID, Role: role}); err != nil {
			t.Fatalf("membership: %v", err)
		}
		return u
	}
	owner := mk("h-owner@example.com", auth.RoleMember)
	other := mk("h-other@example.com", auth.RoleMember)
	sys := mk("h-sys@example.com", auth.RoleOrgAdmin)
	shared := mustCreateOrgScopedMCPServer(t, database, org.ID, "Shared", "health-shared")
	mine, err := database.CreateMCPServer(ctx, db.CreateMCPServerParams{
		Name: "Mine", Alias: "health-mine", URL: "https://example.com", AuthType: "none", OrgID: &org.ID, OwnerUserID: &owner.ID,
	})
	if err != nil {
		t.Fatalf("create personal: %v", err)
	}
	app := buildMCPHealthApp(t, database, keyCache, []string{shared.ID, mine.ID})
	key := func(id, role, userID string) string {
		return addTestKeyInfo(t, keyCache, auth.KeyInfo{ID: id, KeyType: keygen.KeyTypeUser, Role: role, OrgID: org.ID, UserID: userID})
	}
	for name, c := range map[string]struct {
		key  string
		want bool
	}{
		"owner":        {key("hk-owner", auth.RoleMember, owner.ID), true},
		"other":        {key("hk-other", auth.RoleMember, other.ID), false},
		"system admin": {key("hk-sys", auth.RoleSystemAdmin, sys.ID), false},
	} {
		resp := mcpServerRequest(t, app, http.MethodGet, "/api/v1/mcp-servers/health", c.key, nil)
		ids := mcpHealthServerIDs(t, resp.Body)
		if !ids[shared.ID] {
			t.Errorf("%s: shared server missing from health", name)
		}
		if ids[mine.ID] != c.want {
			t.Errorf("%s: personal server in health = %v, want %v", name, ids[mine.ID], c.want)
		}
	}
}

type capturingMCPLogger struct {
	mu     sync.Mutex
	events []usage.MCPToolCallEvent
}

func (l *capturingMCPLogger) Log(e usage.MCPToolCallEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *capturingMCPLogger) byAlias(alias string) []usage.MCPToolCallEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []usage.MCPToolCallEvent
	for _, e := range l.events {
		if e.ServerAlias == alias {
			out = append(out, e)
		}
	}
	return out
}

func TestPersonalMCP_MetricsAndUsageEventsHidePersonalAlias(t *testing.T) {
	t.Parallel()
	f := newPersonalFixture(t, "TestPersonalMCP_MetricsAndUsageEvents", true)
	logger := &capturingMCPLogger{}
	f.handler.MCPLogger = logger
	var hits atomic.Int32
	up := upstreamCounting(t, "up", &hits)

	f.createPersonal(t, f.ownerKey, "metrics-secret-alias", up.URL)
	if _, err := f.database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
		Name: "shared", Alias: "metrics-shared-alias", URL: up.URL, AuthType: "none", OrgID: &f.org1.ID, ProtocolVersion: "2026-07-28",
	}); err != nil {
		t.Fatalf("create shared: %v", err)
	}
	f.reloadCache(t)

	if got := proxyStatus(t, f, "metrics-secret-alias", f.ownerKey); got != 200 {
		t.Fatalf("personal proxy status = %d", got)
	}
	if got := proxyStatus(t, f, "metrics-shared-alias", f.ownerKey); got != 200 {
		t.Fatalf("shared proxy status = %d", got)
	}
	ki := &auth.KeyInfo{ID: "ki", KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: f.org1.ID, UserID: f.owner.ID}
	if _, err := f.handler.CallMCPTool(context.Background(), ki, "metrics-secret-alias", "t", json.RawMessage(`{}`), true, ""); err != nil {
		t.Fatalf("CallMCPTool: %v", err)
	}

	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var labels []string
	for _, fam := range families {
		if strings.HasPrefix(fam.GetName(), "voidllm_mcp_") {
			for _, m := range fam.GetMetric() {
				for _, l := range m.GetLabel() {
					labels = append(labels, l.GetValue())
				}
			}
		}
	}
	joined := strings.Join(labels, "|")
	if strings.Contains(joined, "metrics-secret-alias") {
		t.Errorf("personal alias leaked into /metrics labels: %s", joined)
	}
	if !strings.Contains(joined, "metrics-shared-alias") || !strings.Contains(joined, metrics.PersonalMCPLabel) {
		t.Errorf("want shared alias and %q series, got %s", metrics.PersonalMCPLabel, joined)
	}

	// Usage events keep the real alias for the owner but carry the personal marker.
	for _, e := range logger.byAlias("metrics-secret-alias") {
		if !e.ServerPersonal {
			t.Errorf("usage event for a personal server lacks the personal marker: %+v", e)
		}
	}
	if len(logger.byAlias("metrics-secret-alias")) != 2 {
		t.Errorf("personal events = %d, want 2 (proxy + CallMCPTool)", len(logger.byAlias("metrics-secret-alias")))
	}
	for _, e := range logger.byAlias("metrics-shared-alias") {
		if e.ServerPersonal {
			t.Errorf("shared server event flagged personal")
		}
	}
}

func TestPersonalMCP_PinnedDispatchFailsWhenServerChanged(t *testing.T) {
	t.Parallel()
	f := newPersonalFixture(t, "TestPersonalMCP_PinnedDispatch", true)
	var personalHits, orgHits atomic.Int32
	personalUp := upstreamCounting(t, "personal", &personalHits)
	orgUp := upstreamCounting(t, "org", &orgHits)
	orgSrv, err := f.database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
		Name: "org", Alias: "dup", URL: orgUp.URL, AuthType: "none", OrgID: &f.org1.ID, ProtocolVersion: "2026-07-28",
	})
	if err != nil {
		t.Fatalf("create org server: %v", err)
	}
	f.reloadCache(t)
	ki := &auth.KeyInfo{ID: "ki", KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: f.org1.ID, UserID: f.owner.ID}
	call := func(pinned string) error {
		ctx := mcp.WithPinnedServerID(context.Background(), pinned)
		_, err := f.handler.CallMCPTool(ctx, ki, "dup", "t", json.RawMessage(`{}`), true, "")
		return err
	}

	// Discovery picked the org server; a personal "dup" appears afterwards and
	// now wins alias resolution for its owner: the call must fail, not switch.
	f.createPersonal(t, f.ownerKey, "dup", personalUp.URL)
	if err := call(orgSrv.ID); err == nil {
		t.Error("call pinned to the org server succeeded although the alias now resolves to the personal server")
	}
	if personalHits.Load() != 0 || orgHits.Load() != 0 {
		t.Errorf("a refused call reached an upstream: personal=%d org=%d", personalHits.Load(), orgHits.Load())
	}
	personal, err := f.database.ListMCPServersByOwner(context.Background(), f.owner.ID, f.org1.ID)
	if err != nil || len(personal) != 1 {
		t.Fatalf("list personal: %v %d", err, len(personal))
	}
	if err := call(personal[0].ID); err != nil {
		t.Errorf("call pinned to the resolved server failed: %v", err)
	}
	if personalHits.Load() != 1 {
		t.Errorf("personal hits = %d, want 1", personalHits.Load())
	}
}

func TestPersonalMCP_NoExistenceOracleAndListShape(t *testing.T) {
	t.Parallel()
	f := newPersonalFixture(t, "TestPersonalMCP_NoExistenceOracle", true)
	var hits atomic.Int32
	up := upstreamCounting(t, "up", &hits)
	created := f.createPersonal(t, f.ownerKey, "mine", up.URL)
	id := created["id"].(string)

	// Access allowlist: a personal ID and an unknown ID answer identically.
	put := func(serverID string) (int, string) {
		resp := mcpServerRequest(t, f.app, http.MethodPut, "/api/v1/orgs/"+f.org1.ID+"/mcp-access", f.orgAdminKey,
			map[string]any{"servers": []string{serverID}})
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	pc, pb := put(id)
	uc, ub := put("00000000-0000-0000-0000-000000000000")
	strip := func(s, id string) string { return strings.ReplaceAll(s, id, "ID") }
	if pc != uc || strip(pb, id) != strip(ub, "00000000-0000-0000-0000-000000000000") {
		t.Errorf("personal id answers %d %s, unknown id answers %d %s", pc, pb, uc, ub)
	}

	// Global list excludes personal servers end to end.
	resp := mcpServerRequest(t, f.app, http.MethodGet, "/api/v1/mcp-servers", f.sysAdminKey, nil)
	for _, e := range decodeMCPServerList(t, resp.Body) {
		if e["id"] == id {
			t.Errorf("GET /mcp-servers returned a personal server")
		}
	}

	// Offboarding list: no url, no auth or config fields.
	resp = mcpServerRequest(t, f.app, http.MethodGet, "/api/v1/orgs/"+f.org1.ID+"/mcp-servers/personal", f.orgAdminKey, nil)
	list := decodeMCPServerList(t, resp.Body)
	if len(list) != 1 {
		t.Fatalf("offboarding list = %v", list)
	}
	want := map[string]bool{"id": true, "alias": true, "name": true, "owner_user_id": true, "owner_email": true, "owner_name": true, "is_active": true, "created_at": true}
	for k := range list[0] {
		if !want[k] {
			t.Errorf("offboarding list exposes field %q", k)
		}
	}
	if list[0]["owner_user_id"] != f.owner.ID {
		t.Errorf("owner_user_id = %v", list[0]["owner_user_id"])
	}
	if list[0]["owner_email"] != f.owner.Email || list[0]["owner_name"] != f.owner.DisplayName {
		t.Errorf("owner = %v / %v, want %s / %s", list[0]["owner_email"], list[0]["owner_name"], f.owner.Email, f.owner.DisplayName)
	}

	// Admin detail view of someone else's personal server is the reduced one.
	resp = mcpServerRequest(t, f.app, http.MethodGet, "/api/v1/mcp-servers/"+id, f.orgAdminKey, nil)
	detail := decodeMCPServerResponse(t, resp.Body)
	for k := range detail {
		if !want[k] {
			t.Errorf("admin detail exposes field %q", k)
		}
	}
	resp = mcpServerRequest(t, f.app, http.MethodGet, "/api/v1/mcp-servers/"+id, f.ownerKey, nil)
	if own := decodeMCPServerResponse(t, resp.Body); own["url"] != up.URL || own["auth_type"] != "bearer" {
		t.Errorf("owner detail = %v, want the full view", own)
	}

	// oauth_user does not exist yet, on create and on patch.
	if got := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"auth_type": "oauth_user"}); got != 400 {
		t.Errorf("patch auth_type oauth_user = %d, want 400", got)
	}

	// A key without an org gets a clear 403.
	noOrg := addTestKeyInfo(t, f.keyCache, auth.KeyInfo{ID: "k-noorg", KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, UserID: f.owner.ID})
	resp = mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", noOrg, map[string]any{"name": "x", "alias": "x", "url": up.URL})
	raw := proxyBody(t, resp)
	if resp.StatusCode != 403 || !strings.Contains(raw, "org_required") {
		t.Errorf("key without org: %d %s, want 403 org_required", resp.StatusCode, raw)
	}
}

func TestPersonalMCP_RemovedMemberLosesServersAndAccess(t *testing.T) {
	t.Parallel()
	f := newPersonalFixture(t, "TestPersonalMCP_RemovedMember", true)
	var hits atomic.Int32
	up := upstreamCounting(t, "up", &hits)
	f.createPersonal(t, f.ownerKey, "mine", up.URL)
	f.reloadCache(t)
	if got := proxyStatus(t, f, "mine", f.ownerKey); got != 200 {
		t.Fatalf("before removal = %d", got)
	}

	ms, err := f.database.ListOrgMemberships(context.Background(), f.org1.ID, "", 50)
	if err != nil {
		t.Fatalf("memberships: %v", err)
	}
	var mid string
	for _, m := range ms {
		if m.UserID == f.owner.ID {
			mid = m.ID
		}
	}
	if got := f.status(t, http.MethodDelete, "/api/v1/orgs/"+f.org1.ID+"/members/"+mid, f.orgAdminKey, nil); got != 204 {
		t.Fatalf("delete membership = %d, want 204", got)
	}
	f.restoreKeys()
	// Even with the owner's (still cached) key the server is gone from the cache.
	if got := proxyStatus(t, f, "mine", f.ownerKey); got != 404 {
		t.Errorf("after removal = %d, want 404", got)
	}
	if _, ok := f.handler.MCPServerCache.Get("mine", f.org1.ID, "", f.owner.ID); ok {
		t.Error("server cache still holds the removed member's personal server")
	}
}

func TestPersonalMCP_HealthSystemAdminSeesNoStaleRecords(t *testing.T) {
	t.Parallel()
	database, keyCache := openMCPHealthScopeDB(t, "file:TestPersonalMCP_HealthStale?mode=memory&cache=private")
	ctx := context.Background()
	org := mustCreateOrg(t, database, "Stale Org", "stale-org")
	owner := mustCreateUser(t, database, "stale-owner@example.com", "o")
	sys := mustCreateUser(t, database, "stale-sys@example.com", "s")
	for _, u := range []*db.User{owner, sys} {
		if _, err := database.CreateOrgMembership(ctx, db.CreateOrgMembershipParams{OrgID: org.ID, UserID: u.ID, Role: auth.RoleMember}); err != nil {
			t.Fatalf("membership: %v", err)
		}
	}
	shared := mustCreateOrgScopedMCPServer(t, database, org.ID, "Shared", "stale-shared")
	gone, err := database.CreateMCPServer(ctx, db.CreateMCPServerParams{
		Name: "Gone", Alias: "stale-gone", URL: "https://example.com", AuthType: "none", OrgID: &org.ID, OwnerUserID: &owner.ID,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := database.DeleteMCPServer(ctx, gone.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// The checker still holds a record for the deleted personal server.
	app := buildMCPHealthApp(t, database, keyCache, []string{shared.ID, gone.ID})
	key := addTestKeyInfo(t, keyCache, auth.KeyInfo{ID: "stale-sys", KeyType: keygen.KeyTypeUser, Role: auth.RoleSystemAdmin, OrgID: org.ID, UserID: sys.ID})
	resp := mcpServerRequest(t, app, http.MethodGet, "/api/v1/mcp-servers/health", key, nil)
	ids := mcpHealthServerIDs(t, resp.Body)
	if ids[gone.ID] {
		t.Error("system admin health returned the stale record of a deleted personal server")
	}
	if !ids[shared.ID] {
		t.Error("system admin health lost the shared server")
	}
}

func TestPersonalMCP_AuditRecordsOnlyIDAndAliasForLifecycle(t *testing.T) {
	t.Parallel()
	f := newPersonalFixture(t, "TestPersonalMCP_AuditLifecycle", true)
	logger := audit.NewLogger(f.database, config.AuditConfig{BufferSize: 100, FlushInterval: time.Hour}, noopLogger(t))
	logger.Start()
	app := fiber.New()
	admin.RegisterRoutes(app, f.handler, f.keyCache, testHMACSecret, logger)
	var hits atomic.Int32
	up := upstreamCounting(t, "up", &hits)

	do := func(method, path, key string, body any) {
		resp := mcpServerRequest(t, app, method, path, key, body)
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode >= 300 {
			t.Fatalf("%s %s = %d", method, path, resp.StatusCode)
		}
	}
	resp := mcpServerRequest(t, app, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey, map[string]any{
		"name": "n", "alias": "audited", "url": up.URL + "/private-path", "protocol_version": "2026-07-28"})
	id := decodeMCPServerResponse(t, resp.Body)["id"].(string)
	do(http.MethodPatch, "/api/v1/mcp-servers/"+id+"/deactivate", f.ownerKey, nil)
	do(http.MethodPatch, "/api/v1/mcp-servers/"+id+"/activate", f.ownerKey, nil)
	do(http.MethodDelete, "/api/v1/mcp-servers/"+id, f.ownerKey, nil)
	logger.Stop()

	rows, err := f.database.SQL().QueryContext(context.Background(), "SELECT action, resource_id, description FROM audit_logs")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var action, rid, desc string
		if err := rows.Scan(&action, &rid, &desc); err != nil {
			t.Fatalf("scan: %v", err)
		}
		n++
		if rid != id {
			t.Errorf("%s: resource id %q, want %q", action, rid, id)
		}
		if strings.Contains(desc, "private-path") || strings.Contains(desc, up.URL) {
			t.Errorf("%s: description %q leaks the url", action, desc)
		}
	}
	if n != 4 {
		t.Errorf("audit rows = %d, want 4 (create, deactivate, activate, delete)", n)
	}
}
