package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"golang.org/x/crypto/bcrypt"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// A PATCH that fails part way leaves flag, password and sessions as they were.
func TestUpdateUserIsAllOrNothing(t *testing.T) {
	t.Parallel()
	app, database, _ := setupTestApp(t, "file:TestUpdateUserIsAllOrNothing?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Org", "all-or-nothing")
	root := hardeningUser(t, database, "root@n.example", true, org.ID, "member")
	u := hardeningUser(t, database, "user@n.example", false, org.ID, "member")
	rootToken, userToken := signIn(t, app, root.Email), signIn(t, app, u.Email)
	if _, err := database.SQL().Exec("CREATE TRIGGER fail_delete BEFORE DELETE ON api_keys " +
		"BEGIN SELECT RAISE(ABORT, 'session deletion failed'); END"); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	wantStatus(t, app, http.MethodPatch, "/api/v1/users/"+u.ID, rootToken,
		map[string]any{"is_system_admin": true, "password": "a-new-password"}, http.StatusInternalServerError)
	wantStatus(t, app, http.MethodGet, "/api/v1/users", userToken, nil, http.StatusForbidden)
	got, err := database.GetUser(context.Background(), u.ID)
	if err != nil || got.IsSystemAdmin {
		t.Errorf("user after a failed update = %+v, %v; want no system admin", got, err)
	}
}

// A sign-in that was checking the old password when the password changed gets
// no session.
func TestSignInDuringPasswordChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	app, database, _ := setupTestApp(t, "file:TestSignInDuringPasswordChange?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Org", "sign-in-race")
	u := hardeningUser(t, database, "user@race.example", false, org.ID, "member")
	// A slower hash leaves the change time to happen during the check.
	slow, err := bcrypt.GenerateFromPassword([]byte(hardeningPassword), bcrypt.DefaultCost+1)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if _, err := database.SQL().Exec("UPDATE users SET password_hash = ?", string(slow)); err != nil {
		t.Fatalf("store hash: %v", err)
	}

	// The database has one connection. Holding it stops the sign-in before it
	// reads the hash; asking for it again right after releasing it gets it back
	// as soon as the hash is read.
	held, err := database.SQL().Conn(ctx)
	if err != nil {
		t.Fatalf("hold connection: %v", err)
	}
	waiting := database.SQL().Stats().WaitCount
	type result struct {
		status int
		err    error
	}
	done := make(chan result, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
			strings.NewReader(`{"email":"`+u.Email+`","password":"`+hardeningPassword+`"}`))
		req.Header.Set("Content-Type", "application/json")
		// No time limit: the slow hash under -race on a busy machine can
		// take longer than any fixed one.
		resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
		if err != nil {
			done <- result{err: err}
			return
		}
		_ = resp.Body.Close()
		done <- result{status: resp.StatusCode}
	}()
	for database.SQL().Stats().WaitCount == waiting {
		select {
		case r := <-done:
			t.Fatalf("the sign-in ended without asking for the database: status %d, error %v", r.status, r.err)
		default:
			runtime.Gosched()
		}
	}
	if err := held.Close(); err != nil {
		t.Fatalf("release connection: %v", err)
	}
	if _, err := database.SQL().ExecContext(ctx, "UPDATE users SET password_hash = 'changed'"); err != nil {
		t.Fatalf("change password: %v", err)
	}

	got := <-done
	if got.err != nil {
		t.Fatalf("sign-in: %v", got.err)
	}
	if got.status != http.StatusUnauthorized {
		t.Fatalf("sign-in with the replaced password = %d, want 401", got.status)
	}
	var sessions int
	if err := database.SQL().QueryRow("SELECT COUNT(*) FROM api_keys").Scan(&sessions); err != nil || sessions != 0 {
		t.Errorf("sessions = %d (%v), want 0", sessions, err)
	}
}

// When the reload after a role change fails, this instance stops accepting the
// user's keys instead of serving them with the old role.
func TestRoleChangeWithFailingReload(t *testing.T) {
	t.Parallel()
	_, database, keyCache := setupTestApp(t, "file:TestRoleChangeWithFailingReload?mode=memory&cache=private")
	log := slog.New(slog.DiscardHandler)
	reloader := auth.NewReloader(database, keyCache, log)
	t.Cleanup(reloader.Stop)
	app := fiber.New()
	admin.RegisterRoutes(app, &admin.Handler{
		DB: database, HMACSecret: testHMACSecret, KeyCache: keyCache, KeyReloader: reloader, Log: log,
	}, keyCache, testHMACSecret, nil)
	org := mustCreateOrg(t, database, "Org", "failing-reload")
	root := hardeningUser(t, database, "root@f.example", true, org.ID, "member")
	admin := hardeningUser(t, database, "admin@f.example", true, org.ID, "member")
	orgAdmin := hardeningUser(t, database, "org@f.example", false, org.ID, "org_admin")
	rootToken := signIn(t, app, root.Email)
	adminToken, orgAdminToken := signIn(t, app, admin.Email), signIn(t, app, orgAdmin.Email)
	reloader.SetBeforeCommit(func(context.Context) error { return errors.New("reload failed") })

	wantStatus(t, app, http.MethodPatch, "/api/v1/users/"+admin.ID, rootToken,
		map[string]any{"is_system_admin": false}, http.StatusOK)
	wantStatus(t, app, http.MethodGet, "/api/v1/users", adminToken, nil, http.StatusUnauthorized)

	var membershipID string
	if err := database.SQL().QueryRow("SELECT id FROM org_memberships WHERE user_id = ?", orgAdmin.ID).Scan(&membershipID); err != nil {
		t.Fatalf("membership: %v", err)
	}
	wantStatus(t, app, http.MethodPatch, "/api/v1/orgs/"+org.ID+"/members/"+membershipID, rootToken,
		map[string]any{"role": "member"}, http.StatusOK)
	wantStatus(t, app, http.MethodGet, "/api/v1/orgs/"+org.ID+"/members", orgAdminToken, nil, http.StatusUnauthorized)
	// Other users keep their cached keys.
	wantStatus(t, app, http.MethodGet, "/api/v1/users", rootToken, nil, http.StatusOK)
}

// System admins cannot end up without an organization through the API.
func TestSystemAdminKeepsAnOrg(t *testing.T) {
	t.Parallel()
	app, database, _ := setupTestApp(t, "file:TestSystemAdminKeepsAnOrg?mode=memory&cache=private")
	home := mustCreateOrg(t, database, "Home", "keeps-home")
	gone := mustCreateOrg(t, database, "Gone", "keeps-gone")
	root := hardeningUser(t, database, "root@k.example", true, home.ID, "member")
	loose := hardeningUser(t, database, "loose@k.example", false, "", "")
	token := signIn(t, app, root.Email)
	wantStatus(t, app, http.MethodDelete, "/api/v1/orgs/"+gone.ID, token, nil, http.StatusNoContent)

	wantStatus(t, app, http.MethodPost, "/api/v1/users", token, map[string]any{
		"email": "second@k.example", "password": hardeningPassword, "display_name": "second",
		"org_id": gone.ID, "is_system_admin": true,
	}, http.StatusBadRequest)
	wantStatus(t, app, http.MethodPost, "/api/v1/orgs/"+gone.ID+"/invites", token,
		map[string]any{"email": "new@k.example"}, http.StatusNotFound)
	raw := wantStatus(t, app, http.MethodPatch, "/api/v1/users/"+loose.ID, token,
		map[string]any{"is_system_admin": true}, http.StatusConflict)
	if !strings.Contains(string(raw), "needs an organization") {
		t.Errorf("message = %s", raw)
	}

	var membershipID string
	if err := database.SQL().QueryRow("SELECT id FROM org_memberships WHERE user_id = ?", root.ID).Scan(&membershipID); err != nil {
		t.Fatalf("membership: %v", err)
	}
	raw = wantStatus(t, app, http.MethodDelete, "/api/v1/orgs/"+home.ID+"/members/"+membershipID, token, nil, http.StatusConflict)
	if !strings.Contains(string(raw), "belongs only to this organization") {
		t.Errorf("message = %s", raw)
	}
}

// A redemption that fails leaves no account behind and the invite usable.
func TestFailedRedemptionChangesNothing(t *testing.T) {
	t.Parallel()
	app, database, _ := setupTestApp(t, "file:TestFailedRedemption?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Org", "failed-redemption")
	root := hardeningUser(t, database, "root@r.example", true, org.ID, "member")
	raw := wantStatus(t, app, http.MethodPost, "/api/v1/orgs/"+org.ID+"/invites", signIn(t, app, root.Email),
		map[string]any{"email": "new@r.example"}, http.StatusCreated)
	var invite struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &invite); err != nil {
		t.Fatalf("decode invite: %v", err)
	}
	token := invite.Token
	redeem := func(password string, want int) {
		t.Helper()
		wantStatus(t, app, http.MethodPost, "/api/v1/invites/redeem", "",
			map[string]any{"token": token, "password": password, "display_name": "New"}, want)
	}

	redeem(strings.Repeat("x", 73), http.StatusBadRequest)
	if _, err := database.SQL().Exec("CREATE TRIGGER refuse BEFORE INSERT ON org_memberships " +
		"BEGIN SELECT RAISE(ABORT, 'no membership'); END"); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	redeem(hardeningPassword, http.StatusInternalServerError)
	if _, err := database.SQL().Exec("DROP TRIGGER refuse"); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	redeem(hardeningPassword, http.StatusCreated)
}

// A refused single sign-on leaves the sessions the user has.
func TestRefusedSSOSignInKeepsSessions(t *testing.T) {
	t.Parallel()
	database, keyCache, callback := newSSOApp(t, "TestRefusedSSOSignIn")

	first := callback()
	_ = first.Body.Close()
	var token string
	for _, cookie := range first.Cookies() {
		if cookie.Name == "voidllm_oidc_token" {
			token = cookie.Value
		}
	}
	// A system admin without an organization cannot get a session.
	for _, stmt := range []string{"UPDATE users SET is_system_admin = 1", "DELETE FROM org_memberships"} {
		if _, err := database.SQL().Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	second := callback()
	_ = second.Body.Close()
	if loc := second.Header.Get("Location"); loc != "/login?error=auth_failed" {
		t.Errorf("redirect = %q, want the failed login", loc)
	}
	if _, ok := keyCache.Get(keygen.Hash(token, testHMACSecret)); !ok {
		t.Error("the refused sign-in evicted the running session")
	}
	var sessions int
	if err := database.SQL().QueryRow("SELECT COUNT(*) FROM api_keys").Scan(&sessions); err != nil || sessions != 1 {
		t.Errorf("sessions = %d (%v), want 1", sessions, err)
	}
}

// After a failed reload only the keys whose role really changed are removed: all
// keys of the user for the system admin flag, those of the organization for an
// organization role, none when the value stays.
func TestFailedReloadRemovesOnlyChangedKeys(t *testing.T) {
	t.Parallel()
	_, database, keyCache := setupTestApp(t, "file:TestFailedReloadChangedKeys?mode=memory&cache=private")
	log := slog.New(slog.DiscardHandler)
	reloader := auth.NewReloader(database, keyCache, log)
	t.Cleanup(reloader.Stop)
	app := fiber.New()
	admin.RegisterRoutes(app, &admin.Handler{
		DB: database, HMACSecret: testHMACSecret, KeyCache: keyCache, KeyReloader: reloader, Log: log,
	}, keyCache, testHMACSecret, nil)
	orgA := mustCreateOrg(t, database, "A", "changed-a")
	orgB := mustCreateOrg(t, database, "B", "changed-b")
	root := hardeningUser(t, database, "root@c.example", true, orgA.ID, "member")
	u := hardeningUser(t, database, "user@c.example", false, orgA.ID, "member")
	mustCreateOrgMembership(t, database, orgB.ID, u.ID, "member")
	rootToken := signIn(t, app, root.Email)
	inA := addSessionKey(t, database, keyCache, u.ID, orgA.ID)
	inB := addSessionKey(t, database, keyCache, u.ID, orgB.ID)
	reloader.SetBeforeCommit(func(context.Context) error { return errors.New("reload failed") })
	var membershipID string
	if err := database.SQL().QueryRow("SELECT id FROM org_memberships WHERE user_id = ? AND org_id = ?",
		u.ID, orgA.ID).Scan(&membershipID); err != nil {
		t.Fatalf("membership: %v", err)
	}
	member := "/api/v1/orgs/" + orgA.ID + "/members/" + membershipID
	works := func(token string, want int) {
		t.Helper()
		wantStatus(t, app, http.MethodGet, "/api/v1/me", token, nil, want)
	}

	wantStatus(t, app, http.MethodPatch, "/api/v1/users/"+u.ID, rootToken,
		map[string]any{"is_system_admin": false}, http.StatusOK)
	wantStatus(t, app, http.MethodPatch, member, rootToken, map[string]any{"role": "member"}, http.StatusOK)
	works(inA, http.StatusOK)
	works(inB, http.StatusOK)

	wantStatus(t, app, http.MethodPatch, member, rootToken, map[string]any{"role": "org_admin"}, http.StatusOK)
	works(inA, http.StatusUnauthorized)
	works(inB, http.StatusOK)

	wantStatus(t, app, http.MethodPatch, "/api/v1/users/"+u.ID, rootToken,
		map[string]any{"is_system_admin": true}, http.StatusOK)
	works(inB, http.StatusUnauthorized)
}

// A first single sign-on creates the account together with its membership, or
// nothing.
func TestSSOProvisioningIsAllOrNothing(t *testing.T) {
	t.Parallel()
	database, _, callback := newSSOApp(t, "TestSSOProvisioningAtomic")
	if _, err := database.SQL().Exec("CREATE TRIGGER refuse BEFORE INSERT ON org_memberships " +
		"BEGIN SELECT RAISE(ABORT, 'no membership'); END"); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	resp := callback()
	_ = resp.Body.Close()
	if loc := resp.Header.Get("Location"); loc != "/login?error=provision_failed" {
		t.Errorf("redirect = %q, want the failed provisioning", loc)
	}
	var rows int
	if err := database.SQL().QueryRow("SELECT COUNT(*) FROM users").Scan(&rows); err != nil || rows != 0 {
		t.Errorf("user rows = %d (%v), want none, not even a deleted one", rows, err)
	}
}
