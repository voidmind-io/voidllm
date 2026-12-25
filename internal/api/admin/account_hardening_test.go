package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

const hardeningPassword = "correcthorsebatterystaple"

// hardeningUser creates a local user with hardeningPassword and, when orgID is
// not empty, a membership with role.
func hardeningUser(t *testing.T, database *db.DB, email string, sysAdmin bool, orgID, role string) *db.User {
	t.Helper()
	u := mustCreateUserWithPassword(t, database, email, email, hardeningPassword)
	if orgID != "" {
		mustCreateOrgMembership(t, database, orgID, u.ID, role)
	}
	if sysAdmin {
		// Directly, so that a test can also set up a system admin without an
		// organization, which the API refuses to create.
		if _, err := database.SQL().Exec("UPDATE users SET is_system_admin = 1 WHERE id = ?", u.ID); err != nil {
			t.Fatalf("make system admin: %v", err)
		}
	}
	return u
}

// signIn returns a session token.
func signIn(t *testing.T, app *fiber.App, email string) string {
	t.Helper()
	status, raw := doJSONBody(t, app, http.MethodPost, "/api/v1/auth/login", "",
		map[string]any{"email": email, "password": hardeningPassword})
	if status != http.StatusOK {
		t.Fatalf("login %s: %d %s", email, status, raw)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode login: %v", err)
	}
	return out.Token
}

func wantStatus(t *testing.T, app *fiber.App, method, url, key string, body any, want int) []byte {
	t.Helper()
	status, raw := doJSONBody(t, app, method, url, key, body)
	if status != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, url, status, want, raw)
	}
	return raw
}

// addSessionKey creates a further session of userID, in the database and the
// key cache.
func addSessionKey(t *testing.T, database *db.DB, keyCache *cache.Cache[string, auth.KeyInfo], userID, orgID string) string {
	t.Helper()
	token, err := keygen.Generate(keygen.KeyTypeSession)
	if err != nil {
		t.Fatalf("generate session: %v", err)
	}
	expires := db.FormatTimestamp(time.Now().Add(time.Hour))
	key, err := database.CreateAPIKey(context.Background(), db.CreateAPIKeyParams{
		KeyHash: keygen.Hash(token, testHMACSecret), KeyHint: keygen.Hint(token), KeyType: keygen.KeyTypeSession,
		Name: "second session", OrgID: orgID, UserID: &userID, ExpiresAt: &expires, CreatedBy: userID,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	keyCache.Set(key.KeyHash, auth.KeyInfo{
		ID: key.ID, KeyType: keygen.KeyTypeSession, Role: auth.RoleOrgAdmin, OrgID: orgID, UserID: userID,
	})
	return token
}

// An invite counts only while its organization exists and the person who issued
// it could still issue it.
func TestInviteFollowsItsIssuer(t *testing.T) {
	t.Parallel()

	type world struct {
		database *db.DB
		org      *db.Org
		issuer   *db.User
	}
	setFlag := func(t *testing.T, w world, v bool) {
		t.Helper()
		if _, err := w.database.UpdateUser(context.Background(), w.issuer.ID, db.UpdateUserParams{IsSystemAdmin: &v}); err != nil {
			t.Fatalf("set is_system_admin: %v", err)
		}
	}
	removeMembership := func(t *testing.T, w world) {
		t.Helper()
		if _, err := w.database.SQL().Exec("DELETE FROM org_memberships WHERE user_id = ?", w.issuer.ID); err != nil {
			t.Fatalf("remove membership: %v", err)
		}
	}

	tests := []struct {
		name       string
		sysAdmin   bool
		orgRole    string
		inviteRole string
		change     func(t *testing.T, w world)
		valid      bool
	}{
		{name: "org admin, member invite", orgRole: "org_admin", inviteRole: "member", valid: true},
		{name: "system admin without membership, org admin invite", sysAdmin: true, inviteRole: "org_admin", valid: true},
		{name: "system admin demoted to org admin, member invite", sysAdmin: true, orgRole: "org_admin", inviteRole: "member",
			change: func(t *testing.T, w world) { setFlag(t, w, false) }, valid: true},
		{name: "system admin demoted to org admin, org admin invite", sysAdmin: true, orgRole: "org_admin", inviteRole: "org_admin",
			change: func(t *testing.T, w world) { setFlag(t, w, false) }},
		{name: "system admin demoted without membership", sysAdmin: true, inviteRole: "member",
			change: func(t *testing.T, w world) { setFlag(t, w, false) }},
		{name: "stored role that can no longer be invited with", sysAdmin: true, inviteRole: "member",
			change: func(t *testing.T, w world) {
				if _, err := w.database.SQL().Exec("UPDATE invite_tokens SET role = 'team_admin'"); err != nil {
					t.Fatalf("set stored role: %v", err)
				}
			}},
		{name: "org admin lowered to member", orgRole: "org_admin", inviteRole: "member",
			change: func(t *testing.T, w world) {
				if _, err := w.database.SQL().Exec("UPDATE org_memberships SET role = 'member' WHERE user_id = ?", w.issuer.ID); err != nil {
					t.Fatalf("lower role: %v", err)
				}
			}},
		{name: "org admin removed from the org", orgRole: "org_admin", inviteRole: "member", change: removeMembership},
		{name: "issuer deleted", sysAdmin: true, orgRole: "org_admin", inviteRole: "member",
			change: func(t *testing.T, w world) {
				if _, _, err := w.database.DeleteUserAndCleanup(context.Background(), w.issuer.ID); err != nil {
					t.Fatalf("delete issuer: %v", err)
				}
			}},
		{name: "org deleted", sysAdmin: true, inviteRole: "member",
			change: func(t *testing.T, w world) {
				if _, err := w.database.DeleteOrg(context.Background(), w.org.ID); err != nil {
					t.Fatalf("delete org: %v", err)
				}
			}},
	}

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, database, _ := setupTestApp(t, "file:TestInviteIssuer"+string(rune('a'+i))+"?mode=memory&cache=private")
			org := mustCreateOrg(t, database, "Org", "issuer-org")
			// Another system admin, so that the issuer may be demoted or deleted.
			keeperOrg := mustCreateOrg(t, database, "Keeper", "keeper-home")
			hardeningUser(t, database, "keeper@inv.example", true, keeperOrg.ID, "member")
			issuer := hardeningUser(t, database, "issuer@inv.example", tc.sysAdmin, "", "")
			if tc.orgRole != "" {
				mustCreateOrgMembership(t, database, org.ID, issuer.ID, tc.orgRole)
			} else {
				home := mustCreateOrg(t, database, "Home", "issuer-home")
				mustCreateOrgMembership(t, database, home.ID, issuer.ID, "member")
			}
			tok := signIn(t, app, issuer.Email)
			raw := wantStatus(t, app, http.MethodPost, "/api/v1/orgs/"+org.ID+"/invites", tok,
				map[string]any{"email": "new@inv.example", "role": tc.inviteRole}, http.StatusCreated)
			var created struct {
				Token string `json:"token"`
			}
			if err := json.Unmarshal(raw, &created); err != nil {
				t.Fatalf("decode invite: %v", err)
			}
			if tc.change != nil {
				tc.change(t, world{database: database, org: org, issuer: issuer})
			}

			peek, peekBody := doJSONBody(t, app, http.MethodGet, "/api/v1/invites/peek?token="+created.Token, "", nil)
			redeem, redeemBody := doJSONBody(t, app, http.MethodPost, "/api/v1/invites/redeem", "",
				map[string]any{"token": created.Token, "password": hardeningPassword, "display_name": "New"})
			if tc.valid {
				if peek != http.StatusOK || redeem != http.StatusCreated {
					t.Fatalf("peek = %d, redeem = %d, want 200 and 201: %s %s", peek, redeem, peekBody, redeemBody)
				}
				return
			}
			// The same answers as for an expired invite.
			if peek != http.StatusGone || redeem != http.StatusBadRequest {
				t.Fatalf("peek = %d, redeem = %d, want 410 and 400: %s %s", peek, redeem, peekBody, redeemBody)
			}
			if !strings.Contains(string(peekBody), "invite is no longer valid") || !strings.Contains(string(redeemBody), "invite is no longer valid") {
				t.Errorf("messages: %s %s", peekBody, redeemBody)
			}
			var users int
			if err := database.SQL().QueryRow("SELECT COUNT(*) FROM users WHERE email = 'new@inv.example'").Scan(&users); err != nil || users != 0 {
				t.Errorf("accounts created = %d (%v), want 0", users, err)
			}
		})
	}
}

// Taking away system admin and setting a password reach running sessions at
// once.
func TestUpdateUserReachesRunningSessions(t *testing.T) {
	t.Parallel()
	app, database, _ := setupTestApp(t, "file:TestUpdateUserSessions?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Org", "sessions")
	root := hardeningUser(t, database, "root@s.example", true, org.ID, "member")
	second := hardeningUser(t, database, "second@s.example", true, org.ID, "member")
	rootTok := signIn(t, app, root.Email)
	secondTok := signIn(t, app, second.Email)
	wantStatus(t, app, http.MethodGet, "/api/v1/users", secondTok, nil, http.StatusOK)

	wantStatus(t, app, http.MethodPatch, "/api/v1/users/"+second.ID, rootTok,
		map[string]any{"is_system_admin": false}, http.StatusOK)
	wantStatus(t, app, http.MethodGet, "/api/v1/users", secondTok, nil, http.StatusForbidden)
	wantStatus(t, app, http.MethodGet, "/api/v1/me", secondTok, nil, http.StatusOK)

	wantStatus(t, app, http.MethodPatch, "/api/v1/users/"+second.ID, rootTok,
		map[string]any{"password": "a-new-password-123"}, http.StatusOK)
	wantStatus(t, app, http.MethodGet, "/api/v1/me", secondTok, nil, http.StatusUnauthorized)
	wantStatus(t, app, http.MethodPost, "/api/v1/auth/login", "",
		map[string]any{"email": second.Email, "password": "a-new-password-123"}, http.StatusOK)
	wantStatus(t, app, http.MethodGet, "/api/v1/me", rootTok, nil, http.StatusOK)
}

func TestChangingOwnPasswordKeepsOnlyTheCurrentSession(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, method, path string
		body               map[string]any
	}{
		{name: "through the user route", method: http.MethodPatch, path: "/api/v1/users/{id}",
			body: map[string]any{"password": "a-new-password-123"}},
		{name: "through me/password", method: http.MethodPost, path: "/api/v1/me/password",
			body: map[string]any{"current_password": hardeningPassword, "new_password": "a-new-password-123"}},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, database, keyCache := setupTestApp(t, "file:TestOwnPassword"+string(rune('a'+i))+"?mode=memory&cache=private")
			org := mustCreateOrg(t, database, "Org", "own-password")
			u := hardeningUser(t, database, "admin@own.example", false, org.ID, "org_admin")
			current := signIn(t, app, u.Email)
			// A second session of the same user, as a second device has it.
			other := addSessionKey(t, database, keyCache, u.ID, org.ID)
			wantStatus(t, app, http.MethodGet, "/api/v1/me", other, nil, http.StatusOK)

			wantStatus(t, app, tc.method, strings.Replace(tc.path, "{id}", u.ID, 1), current, tc.body, http.StatusOK)
			wantStatus(t, app, http.MethodGet, "/api/v1/me", other, nil, http.StatusUnauthorized)
			wantStatus(t, app, http.MethodGet, "/api/v1/me", current, nil, http.StatusOK)
		})
	}
}

// Other instances are told to reload after a role change and to drop the
// sessions a new password ended.
func TestUpdateUserReachesPeerInstances(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	mr := miniredis.RunT(t)
	client := func() *voidredis.Client {
		c, err := voidredis.New("redis://"+mr.Addr(), "test:")
		if err != nil {
			t.Fatalf("redis: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	_, database, _ := setupTestApp(t, "file:TestUpdateUserPeers?mode=memory&cache=private")
	keyCache := cache.New[string, auth.KeyInfo]()
	app := fiber.New()
	admin.RegisterRoutes(app, &admin.Handler{
		Resolver: noLookupResolver{}, DB: database, HMACSecret: testHMACSecret, KeyCache: keyCache,
		Redis: client(), License: license.NewHolder(license.Verify("", true)), Log: log,
	}, keyCache, testHMACSecret, nil)

	var mu sync.Mutex
	var payloads []string
	recorder := client()
	go recorder.SubscribeInvalidations(ctx, log, func(channel, payload string) {
		if channel == voidredis.ChannelKeys {
			mu.Lock()
			defer mu.Unlock()
			payloads = append(payloads, payload)
		}
	})
	received := func(payload string) bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(payloads, payload)
	}
	await := func(payload string) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); !received(payload); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("payload %q was not published", payload)
			}
		}
	}
	// The subscription is in place once a probe arrives.
	probe := client()
	for deadline := time.Now().Add(3 * time.Second); !received("probe"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("subscription not ready")
		}
		if err := probe.PublishInvalidation(ctx, voidredis.ChannelKeys, "probe"); err != nil {
			t.Fatalf("publish probe: %v", err)
		}
	}

	org := mustCreateOrg(t, database, "Org", "peers")
	rootUser := hardeningUser(t, database, "root@p.example", true, org.ID, "member")
	// A session in the database survives the reload the first change causes.
	root := signIn(t, app, rootUser.Email)
	second := hardeningUser(t, database, "second@p.example", true, org.ID, "member")
	signIn(t, app, second.Email)
	var sessionHash string
	if err := database.SQL().QueryRow("SELECT key_hash FROM api_keys WHERE user_id = ?", second.ID).Scan(&sessionHash); err != nil {
		t.Fatalf("session hash: %v", err)
	}

	wantStatus(t, app, http.MethodPatch, "/api/v1/users/"+second.ID, root, map[string]any{"is_system_admin": false}, http.StatusOK)
	await(auth.KeyInvalidationReload)
	wantStatus(t, app, http.MethodPatch, "/api/v1/users/"+second.ID, root, map[string]any{"password": "a-new-password-123"}, http.StatusOK)
	await(sessionHash)
}

func TestSystemAdminCannotBeLockedOut(t *testing.T) {
	t.Parallel()
	app, database, _ := setupTestApp(t, "file:TestAdminLockout?mode=memory&cache=private")
	home := mustCreateOrg(t, database, "Home", "lockout-home")
	other := mustCreateOrg(t, database, "Other", "lockout-other")
	root := hardeningUser(t, database, "root@l.example", true, home.ID, "org_admin")
	tok := signIn(t, app, root.Email)

	conflict := func(method, url string, body any, message string) {
		t.Helper()
		raw := wantStatus(t, app, method, url, tok, body, http.StatusConflict)
		if !strings.Contains(string(raw), message) {
			t.Errorf("%s %s: %s, want %q", method, url, raw, message)
		}
	}
	conflict(http.MethodPatch, "/api/v1/users/"+root.ID, map[string]any{"is_system_admin": false}, "last system admin")
	conflict(http.MethodDelete, "/api/v1/users/"+root.ID, nil, "last system admin")
	conflict(http.MethodDelete, "/api/v1/orgs/"+home.ID, nil, "add them to another organization first")
	wantStatus(t, app, http.MethodGet, "/api/v1/users", tok, nil, http.StatusOK)

	wantStatus(t, app, http.MethodPost, "/api/v1/orgs/"+other.ID+"/members", tok,
		map[string]any{"user_id": root.ID, "role": "org_admin"}, http.StatusCreated)
	wantStatus(t, app, http.MethodDelete, "/api/v1/orgs/"+home.ID, tok, nil, http.StatusNoContent)
	// The session belonged to the deleted org; the next sign-in works.
	tok = signIn(t, app, root.Email)
	wantStatus(t, app, http.MethodGet, "/api/v1/users", tok, nil, http.StatusOK)
}

// newFullyAuditedApp is newAuditedApp with the handlers writing their own
// events too, as the application wires it.
func newFullyAuditedApp(t *testing.T, dsn string) auditedApp {
	t.Helper()
	_, database, keyCache := setupTestApp(t, dsn)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	logger := audit.NewLogger(database, config.AuditConfig{BufferSize: 100, FlushInterval: time.Hour}, log)
	logger.Start()
	app := fiber.New()
	admin.RegisterRoutes(app, &admin.Handler{
		Resolver: noLookupResolver{}, DB: database, HMACSecret: testHMACSecret,
		EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), KeyCache: keyCache,
		License: license.NewHolder(license.Verify("", true)), Log: log, AuditLogger: logger,
	}, keyCache, testHMACSecret, logger)
	return auditedApp{app: app, database: database, keyCache: keyCache, logger: logger}
}

// An audit entry belongs to the organization that was changed, and only system
// admins see the entries that belong to none.
func TestAuditEntriesBelongToTheChangedOrg(t *testing.T) {
	t.Parallel()
	a := newFullyAuditedApp(t, "file:TestAuditChangedOrg?mode=memory&cache=private")
	home := mustCreateOrg(t, a.database, "Home", "audit-home")
	customer := mustCreateOrg(t, a.database, "Customer", "audit-customer")
	team := mustCreateTeam(t, a.database, customer.ID, "Team", "audit-team")
	root := hardeningUser(t, a.database, "root@a.example", true, home.ID, "org_admin")
	other := hardeningUser(t, a.database, "other@a.example", true, home.ID, "org_admin")
	homeAdmin := hardeningUser(t, a.database, "admin@a.example", false, home.ID, "org_admin")
	customerAdmin := hardeningUser(t, a.database, "admin@c.example", false, customer.ID, "org_admin")
	rootTok := signIn(t, a.app, root.Email)

	id := func(raw []byte) string {
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" {
			t.Fatalf("no id in %s", raw)
		}
		return out.ID
	}
	do := func(method, url string, body any, want int) []byte {
		t.Helper()
		return wantStatus(t, a.app, method, url, rootTok, body, want)
	}

	do(http.MethodPost, "/api/v1/orgs/"+customer.ID+"/invites", map[string]any{"email": "hire@c.example", "role": "member"}, http.StatusCreated)
	do(http.MethodPatch, "/api/v1/orgs/"+customer.ID+"/teams/"+team.ID, map[string]any{"name": "Renamed"}, http.StatusOK)
	newOrg := id(do(http.MethodPost, "/api/v1/orgs", map[string]any{"name": "New", "slug": "audit-new"}, http.StatusCreated))
	do(http.MethodPost, "/api/v1/users", map[string]any{
		"email": "made@c.example", "display_name": "Made", "password": hardeningPassword, "org_id": customer.ID,
	}, http.StatusCreated)
	do(http.MethodPatch, "/api/v1/users/"+other.ID, map[string]any{"is_system_admin": false}, http.StatusOK)

	server := func(url string) string {
		return id(do(http.MethodPost, url, map[string]any{"name": "s", "alias": "audit-srv", "url": "https://mcp.example.com/mcp"}, http.StatusCreated))
	}
	orgServer := server("/api/v1/orgs/" + customer.ID + "/mcp-servers")
	do(http.MethodPatch, "/api/v1/mcp-servers/"+orgServer, map[string]any{"name": "renamed"}, http.StatusOK)
	do(http.MethodPatch, "/api/v1/mcp-servers/"+orgServer+"/deactivate", nil, http.StatusOK)
	do(http.MethodPatch, "/api/v1/mcp-servers/"+orgServer+"/activate", nil, http.StatusOK)
	do(http.MethodDelete, "/api/v1/mcp-servers/"+orgServer, nil, http.StatusNoContent)
	globalServer := server("/api/v1/mcp-servers")
	do(http.MethodDelete, "/api/v1/mcp-servers/"+globalServer, nil, http.StatusNoContent)
	do(http.MethodPost, "/api/v1/me/password",
		map[string]any{"current_password": hardeningPassword, "new_password": "a-new-password-123"}, http.StatusOK)
	a.logger.Stop()

	// action + resource type (+ resource id for servers) -> organization
	want := map[string]string{
		"create invite":                      customer.ID,
		"update team " + team.ID:             customer.ID,
		"create org":                         newOrg,
		"create user":                        customer.ID,
		"user_created user":                  customer.ID,
		"update user " + other.ID:            "",
		"create mcp_server org":              customer.ID,
		"update mcp_server " + orgServer:     customer.ID,
		"deactivate mcp_server " + orgServer: customer.ID,
		"activate mcp_server " + orgServer:   customer.ID,
		"delete mcp_server " + orgServer:     customer.ID,
		"create mcp_server global":           "",
		"delete mcp_server " + globalServer:  "",
		"password_change user " + root.ID:    "",
		"login session":                      home.ID,
	}
	var demotion string
	seen := map[string]bool{}
	for _, e := range auditEntries(t, a.database) {
		key := e.action + " " + e.resourceType
		switch {
		case e.resourceType == "mcp_server" && e.action == "create":
			// Creates carry no resource id; the organization tells them apart.
			if e.orgID == "" {
				key += " global"
			} else {
				key += " org"
			}
		case e.resourceType == "session":
		case e.resourceID != "" && e.action != "user_created":
			key += " " + e.resourceID
		}
		org, ok := want[key]
		if !ok {
			t.Errorf("unexpected entry %q: %+v", key, e)
			continue
		}
		seen[key] = true
		if e.orgID != org {
			t.Errorf("%q: org = %q, want %q", key, e.orgID, org)
		}
		if e.resourceType == "user" && e.action == "update" {
			demotion = e.description
		}
	}
	for key := range want {
		if !seen[key] {
			t.Errorf("no entry %q", key)
		}
	}
	if demotion != `{"is_system_admin":false}` {
		t.Errorf("demotion description = %q", demotion)
	}

	list := func(email, query string) string {
		tok := signIn(t, a.app, email)
		return string(wantStatus(t, a.app, http.MethodGet, "/api/v1/audit-logs?limit=200"+query, tok, nil, http.StatusOK))
	}
	homeView := list(homeAdmin.Email, "")
	if strings.Contains(homeView, "hire@c.example") || strings.Contains(homeView, "is_system_admin") {
		t.Errorf("home org admin sees entries of others: %s", homeView)
	}
	customerView := list(customerAdmin.Email, "&org_id="+home.ID)
	if !strings.Contains(customerView, "hire@c.example") {
		t.Errorf("customer org admin misses its invite: %s", customerView)
	}
	if strings.Contains(customerView, "is_system_admin\\\":false}") || strings.Contains(customerView, "password_change") {
		t.Errorf("customer org admin sees entries without an org: %s", customerView)
	}
	rootView := string(wantStatus(t, a.app, http.MethodGet, "/api/v1/audit-logs?limit=200",
		addTestKey(t, a.keyCache, auth.RoleSystemAdmin, home.ID), nil, http.StatusOK))
	if !strings.Contains(rootView, "password_change") || !strings.Contains(rootView, "is_system_admin") {
		t.Errorf("system admin misses entries without an org: %s", rootView)
	}
}

// A personal MCP server belongs to the organization it was created in.
func TestAuditPersonalServerOrg(t *testing.T) {
	t.Parallel()
	a := newAuditedApp(t, "file:TestAuditPersonalOrg?mode=memory&cache=private")
	org := mustCreateOrg(t, a.database, "Org", "audit-personal")
	enabled := true
	if _, err := a.database.UpdateOrg(context.Background(), org.ID, db.UpdateOrgParams{MCPPersonalServersEnabled: &enabled}); err != nil {
		t.Fatalf("enable personal servers: %v", err)
	}
	u := hardeningUser(t, a.database, "m@personal.example", false, org.ID, "member")
	tok := signIn(t, a.app, u.Email)
	wantStatus(t, a.app, http.MethodPost, "/api/v1/me/mcp-servers", tok,
		map[string]any{"name": "mine", "alias": "mine", "url": "https://mcp.example.com/mcp"}, http.StatusCreated)
	a.logger.Stop()

	found := false
	for _, e := range auditEntries(t, a.database) {
		if e.resourceType != "mcp_server" {
			continue
		}
		found = true
		if e.orgID != org.ID {
			t.Errorf("org = %q, want %q", e.orgID, org.ID)
		}
	}
	if !found {
		t.Error("no mcp_server entry")
	}
}
