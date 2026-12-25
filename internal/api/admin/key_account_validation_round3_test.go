package admin_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// directAccessApp mounts the key allowlist handlers behind authentication only,
// without the route-level role guard, to check the handlers' own rules.
func directAccessApp(t *testing.T, w *kavWorld) *fiber.App {
	t.Helper()
	registry, err := proxy.NewRegistry([]config.ModelConfig{
		{Name: testModelName, Provider: "openai", BaseURL: "https://api.openai.com/v1"},
		{Name: testConflictModelName, Provider: "anthropic", BaseURL: "https://api.anthropic.com"},
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	h := &admin.Handler{
		Resolver: noLookupResolver{}, DB: w.database, HMACSecret: testHMACSecret, KeyCache: w.keyCache, Registry: registry,
		License: license.NewHolder(license.Verify("", true)), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	app := fiber.New()
	g := app.Group("/api/v1", auth.Middleware(w.keyCache, testHMACSecret))
	g.Put("/orgs/:org_id/keys/:key_id/model-access", h.SetKeyModelAccess)
	g.Put("/orgs/:org_id/keys/:key_id/mcp-access", h.SetKeyMCPAccess)
	return app
}

func doApp(t *testing.T, app *fiber.App, method, url, key string, body any) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, url, bodyJSON(t, body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// Items 1, 2b and 3: allowlist changes below org_admin are scoped and narrowing only.
func TestSetKeyAccess_ScopeNarrowingAndMachineRules(t *testing.T) {
	t.Parallel()
	w := newKAVWorld(t, "access_scope")
	ctx := context.Background()
	app := directAccessApp(t, w)

	other := mustCreateUser(t, w.database, "kav-other@example.com", "Other")
	mustCreateMembership(t, w.database, w.org.ID, other.ID, auth.RoleMember)
	ownKey := mustCreateAPIKeyDirect(t, w.database, w.org.ID, nil, &w.userA.ID, w.userA.ID, 0)
	otherKey := mustCreateAPIKeyDirect(t, w.database, w.org.ID, nil, &other.ID, other.ID, 0)
	teamKey := mustCreateTeamKeyDirect(t, w.database, w.org.ID, w.team.ID, w.userA.ID, 0)
	otherTeamKey := mustCreateTeamKeyDirect(t, w.database, w.org.ID, w.otherTeam.ID, w.userA.ID, 0)
	url := func(k *db.APIKey, kind string) string { return keyItemURL(w.org.ID, k.ID) + "/" + kind }
	models := func(m ...string) map[string]any { return map[string]any{"models": m} }

	// Item 1: visibility.
	for name, k := range map[string]*db.APIKey{"another member's key": otherKey, "team key of a foreign team": otherTeamKey} {
		if status, body := doApp(t, app, "PUT", url(k, "model-access"), w.memberKey, models(testModelName)); status != http.StatusNotFound {
			t.Errorf("member on %s: status = %d, want 404; body: %s", name, status, body)
		}
		if status, body := doApp(t, app, "PUT", url(k, "mcp-access"), w.memberKey, map[string]any{"servers": []string{}}); status != http.StatusNotFound {
			t.Errorf("member mcp on %s: status = %d, want 404; body: %s", name, status, body)
		}
	}
	if got, _ := w.database.GetKeyModelAccess(ctx, otherKey.ID); len(got) != 0 {
		t.Errorf("another member's allowlist was changed: %v", got)
	}
	if status, body := doApp(t, app, "PUT", url(teamKey, "model-access"), w.tAdminKey, models(testModelName)); status != http.StatusOK {
		t.Errorf("team admin on own team key: status = %d, want 200; body: %s", status, body)
	}

	// Item 2b: narrow only.
	if status, body := doApp(t, app, "PUT", url(ownKey, "model-access"), w.memberKey, models(testModelName, testConflictModelName)); status != http.StatusOK {
		t.Fatalf("unrestricted -> two models: status = %d, want 200; body: %s", status, body)
	}
	if status, body := doApp(t, app, "PUT", url(ownKey, "model-access"), w.memberKey, models(testModelName)); status != http.StatusOK {
		t.Errorf("narrower set: status = %d, want 200; body: %s", status, body)
	}
	if status, body := doApp(t, app, "PUT", url(ownKey, "model-access"), w.memberKey, models()); status != http.StatusForbidden {
		t.Errorf("clearing: status = %d, want 403; body: %s", status, body)
	}
	if status, body := doApp(t, app, "PUT", url(ownKey, "model-access"), w.memberKey, models(testModelName, testConflictModelName)); status != http.StatusForbidden {
		t.Errorf("widening: status = %d, want 403; body: %s", status, body)
	}
	if got, _ := w.database.GetKeyModelAccess(ctx, ownKey.ID); len(got) != 1 || got[0] != testModelName {
		t.Errorf("allowlist = %v, want [%s]", got, testModelName)
	}
	if status, body := doApp(t, app, "PUT", url(ownKey, "model-access"), w.adminKey, models()); status != http.StatusOK {
		t.Errorf("org admin clearing: status = %d, want 200; body: %s", status, body)
	}

	// MCP allowlist: server IDs need a real server.
	srv := mustCreateGlobalMCPServer(t, w.database, "kav-srv", "kav-srv")
	if err := w.database.SetOrgMCPAccess(ctx, w.org.ID, []string{srv.ID}); err != nil {
		t.Fatalf("SetOrgMCPAccess: %v", err)
	}
	if status, body := doApp(t, app, "PUT", url(ownKey, "mcp-access"), w.adminKey, map[string]any{"servers": []string{srv.ID}}); status != http.StatusOK {
		t.Fatalf("admin set mcp: status = %d; body: %s", status, body)
	}
	if status, body := doApp(t, app, "PUT", url(ownKey, "mcp-access"), w.memberKey, map[string]any{"servers": []string{}}); status != http.StatusForbidden {
		t.Errorf("mcp clearing: status = %d, want 403; body: %s", status, body)
	}
	if status, body := doApp(t, app, "PUT", url(ownKey, "mcp-access"), w.memberKey, map[string]any{"servers": []string{srv.ID}}); status != http.StatusOK {
		t.Errorf("mcp same set: status = %d, want 200; body: %s", status, body)
	}

	// Item 3: an org-level service-account key never touches a person's key.
	sa := mustCreateServiceAccountHTTP(t, w.database, w.org.ID, w.userA.ID, "org-sa", nil)
	machine := addTestKeyInfo(t, w.keyCache, auth.KeyInfo{
		KeyType: keygen.KeyTypeSA, Role: auth.RoleOrgAdmin, OrgID: w.org.ID, ServiceAccountID: sa.ID,
	})
	if status, body := doApp(t, app, "PUT", url(otherKey, "model-access"), machine, models(testModelName)); status != http.StatusForbidden {
		t.Errorf("machine on person key: status = %d, want 403; body: %s", status, body)
	}
	if status, body := doApp(t, app, "PUT", url(otherKey, "mcp-access"), machine, map[string]any{"servers": []string{}}); status != http.StatusForbidden {
		t.Errorf("machine mcp on person key: status = %d, want 403; body: %s", status, body)
	}
	if status, body := doApp(t, app, "PUT", url(teamKey, "model-access"), machine, models(testModelName)); status != http.StatusOK {
		t.Errorf("machine on team key: status = %d, want 200; body: %s", status, body)
	}
}

// Item 2a: expiry may be shortened or kept, never extended, below org_admin.
func TestUpdateAPIKey_NonAdminCannotExtendExpiry(t *testing.T) {
	t.Parallel()
	w := newKAVWorld(t, "expiry_extend")
	ctx := context.Background()
	key := mustCreateAPIKeyDirect(t, w.database, w.org.ID, nil, &w.userA.ID, w.userA.ID, 0)
	exp := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	expStr := db.FormatTimestamp(exp)
	if _, err := w.database.UpdateAPIKey(ctx, key.ID, db.UpdateAPIKeyParams{ExpiresAt: &expStr}); err != nil {
		t.Fatalf("set expiry: %v", err)
	}
	// An update reloads the key cache from the DB, which drops the test-only
	// caller keys, so each request registers its caller again.
	callers := map[string]auth.KeyInfo{}
	for _, caller := range []string{w.memberKey, w.adminKey} {
		info, ok := w.keyCache.Get(keygen.Hash(caller, testHMACSecret))
		if !ok {
			t.Fatal("caller key not cached")
		}
		callers[caller] = info
	}
	patch := func(caller string, at time.Time) int {
		w.keyCache.Set(keygen.Hash(caller, testHMACSecret), callers[caller])
		status, _ := w.do(t, "PATCH", keyItemURL(w.org.ID, key.ID), caller, map[string]any{"expires_at": at.Format(time.RFC3339)})
		return status
	}
	if got := patch(w.memberKey, exp.Add(time.Hour)); got != http.StatusForbidden {
		t.Errorf("extend: status = %d, want 403", got)
	}
	if got := patch(w.memberKey, exp); got != http.StatusOK {
		t.Errorf("keep: status = %d, want 200", got)
	}
	if got := patch(w.memberKey, exp.Add(-time.Hour)); got != http.StatusOK {
		t.Errorf("shorten: status = %d, want 200", got)
	}
	if got := patch(w.adminKey, exp.Add(24*time.Hour)); got != http.StatusOK {
		t.Errorf("admin extend: status = %d, want 200", got)
	}
}

// Items 5 and 6: system admins are exempt from issuer inheritance; an expired issuer is refused.
func TestCreateAPIKey_SelfIssuedSystemAdminAndExpiredIssuer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newKAVWorld(t, "self_sys_expired")
	otherOrg := mustCreateOrg(t, w.database, "Elsewhere", "kav-elsewhere")
	sys := mustCreateUser(t, w.database, "kav-sys@example.com", "Sys")
	if _, err := w.database.SQL().ExecContext(ctx, "UPDATE users SET is_system_admin = 1 WHERE id = ?", sys.ID); err != nil {
		t.Fatalf("promote: %v", err)
	}
	sysParent := mustCreateAPIKeyDirect(t, w.database, w.org.ID, nil, &sys.ID, sys.ID, 0)
	sysKey := addTestKeyInfo(t, w.keyCache, auth.KeyInfo{
		ID: sysParent.ID, KeyType: keygen.KeyTypeUser, Role: auth.RoleSystemAdmin, OrgID: w.org.ID, UserID: sys.ID,
	})
	status, body := w.do(t, "POST", keysURL(otherOrg.ID), sysKey, map[string]any{"name": "sys-self", "key_type": keygen.KeyTypeUser, "user_id": sys.ID})
	if status != http.StatusCreated {
		t.Errorf("system admin self-issue in another org: status = %d, want 201; body: %s", status, body)
	}

	parent := mustCreateAPIKeyDirect(t, w.database, w.org.ID, nil, &w.userA.ID, w.userA.ID, 0)
	past := db.FormatTimestamp(time.Now().UTC().Add(-time.Minute))
	if _, err := w.database.UpdateAPIKey(ctx, parent.ID, db.UpdateAPIKeyParams{ExpiresAt: &past}); err != nil {
		t.Fatalf("set expiry: %v", err)
	}
	expired := addTestKeyInfo(t, w.keyCache, auth.KeyInfo{
		ID: parent.ID, KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: w.org.ID, UserID: w.userA.ID,
	})
	before := countKeys(t, w.database, w.org.ID)
	status, body = w.do(t, "POST", keysURL(w.org.ID), expired, map[string]any{"name": "late", "key_type": keygen.KeyTypeUser})
	if status != http.StatusForbidden || !strings.Contains(body, "expired") {
		t.Errorf("expired issuer: status = %d, want 403 expired; body: %s", status, body)
	}
	if after := countKeys(t, w.database, w.org.ID); after != before {
		t.Errorf("key rows = %d, want %d", after, before)
	}
}
