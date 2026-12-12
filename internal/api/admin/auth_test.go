package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"golang.org/x/crypto/bcrypt"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// mustCreateUserWithPassword creates a user with a known bcrypt password hash
// and fatals the test on error. Returns the created user.
func mustCreateUserWithPassword(t *testing.T, database *db.DB, email, displayName, password string) *db.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt.GenerateFromPassword: %v", err)
	}
	h := string(hash)
	user, err := database.CreateUser(context.Background(), db.CreateUserParams{
		Email:        email,
		DisplayName:  displayName,
		PasswordHash: &h,
	})
	if err != nil {
		t.Fatalf("mustCreateUserWithPassword(%q): %v", email, err)
	}
	return user
}

// mustCreateOrgMembership creates an org membership for the given user/org/role,
// fataling the test on error.
func mustCreateOrgMembership(t *testing.T, database *db.DB, orgID, userID, role string) {
	t.Helper()
	_, err := database.CreateOrgMembership(context.Background(), db.CreateOrgMembershipParams{
		OrgID:  orgID,
		UserID: userID,
		Role:   role,
	})
	if err != nil {
		t.Fatalf("mustCreateOrgMembership(org=%q, user=%q, role=%q): %v", orgID, userID, role, err)
	}
}

// ---- POST /api/v1/auth/login -------------------------------------------------

func TestLogin(t *testing.T) {
	t.Parallel()

	const testPassword = "correcthorsebatterystaple"

	tests := []struct {
		name       string
		body       any
		setup      func(t *testing.T, database *db.DB) // optional additional setup
		wantStatus int
		checkBody  func(t *testing.T, body map[string]any)
	}{
		{
			name:       "correct credentials returns 200 with token",
			body:       map[string]any{"email": "login-ok@example.com", "password": testPassword},
			wantStatus: fiber.StatusOK,
			checkBody: func(t *testing.T, body map[string]any) {
				t.Helper()
				token, ok := body["token"].(string)
				if !ok || token == "" {
					t.Errorf("token field missing or empty: %v", body)
					return
				}
				if !strings.HasPrefix(token, "vl_sk_") {
					t.Errorf("token = %q, want prefix %q", token, "vl_sk_")
				}
			},
		},
		{
			name:       "correct credentials response has expires_at field",
			body:       map[string]any{"email": "login-exp@example.com", "password": testPassword},
			wantStatus: fiber.StatusOK,
			checkBody: func(t *testing.T, body map[string]any) {
				t.Helper()
				expiresAt, ok := body["expires_at"].(string)
				if !ok || expiresAt == "" {
					t.Errorf("expires_at field missing or empty: %v", body)
				}
			},
		},
		{
			name:       "wrong password returns 401",
			body:       map[string]any{"email": "login-wp@example.com", "password": "wrongpassword"},
			wantStatus: fiber.StatusUnauthorized,
			checkBody: func(t *testing.T, body map[string]any) {
				t.Helper()
				if errMsg(body) != "invalid email or password" {
					t.Errorf("error.message = %q, want %q", errMsg(body), "invalid email or password")
				}
			},
		},
		{
			name:       "unknown email returns 401",
			body:       map[string]any{"email": "nobody@example.com", "password": testPassword},
			wantStatus: fiber.StatusUnauthorized,
			checkBody: func(t *testing.T, body map[string]any) {
				t.Helper()
				// Same message as wrong password — no user enumeration.
				if errMsg(body) != "invalid email or password" {
					t.Errorf("error.message = %q, want %q", errMsg(body), "invalid email or password")
				}
			},
		},
		{
			name:       "missing email field returns 400",
			body:       map[string]any{"password": testPassword},
			wantStatus: fiber.StatusBadRequest,
		},
		{
			name:       "missing password field returns 400",
			body:       map[string]any{"email": "login-mp@example.com"},
			wantStatus: fiber.StatusBadRequest,
		},
		{
			name:       "empty email returns 400",
			body:       map[string]any{"email": "", "password": testPassword},
			wantStatus: fiber.StatusBadRequest,
		},
		{
			name:       "empty password returns 400",
			body:       map[string]any{"email": "login-ep@example.com", "password": ""},
			wantStatus: fiber.StatusBadRequest,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dsn := fmt.Sprintf("file:TestLogin_%s?mode=memory&cache=private", strings.ReplaceAll(tc.name, " ", "_"))
			app, database, _ := setupTestApp(t, dsn)

			// For every case that sends a valid/existing email we need to set up
			// a real user + org + membership so resolveSessionRole succeeds.
			if bodyMap, ok := tc.body.(map[string]any); ok {
				email, _ := bodyMap["email"].(string)
				pwd, _ := bodyMap["password"].(string)

				switch email {
				case "login-ok@example.com", "login-exp@example.com":
					org := mustCreateOrg(t, database, "Login Test Org", slugFor(tc.name))
					user := mustCreateUserWithPassword(t, database, email, "Login User", testPassword)
					mustCreateOrgMembership(t, database, org.ID, user.ID, auth.RoleOrgAdmin)
				case "login-wp@example.com":
					// User exists but test sends wrong password.
					org := mustCreateOrg(t, database, "Login Test Org", slugFor(tc.name))
					user := mustCreateUserWithPassword(t, database, email, "Login User WP", testPassword)
					mustCreateOrgMembership(t, database, org.ID, user.ID, auth.RoleMember)
					_ = pwd // unused — test sends a different password in the body
				case "login-ep@example.com", "login-mp@example.com":
					// User exists but request is invalid before DB is reached; still
					// create the row so we don't accidentally get 401 instead of 400.
					org := mustCreateOrg(t, database, "Login Test Org", slugFor(tc.name))
					user := mustCreateUserWithPassword(t, database, email, "Login User EP", testPassword)
					mustCreateOrgMembership(t, database, org.ID, user.ID, auth.RoleMember)
				}
			}

			if tc.setup != nil {
				tc.setup(t, database)
			}

			req := httptest.NewRequest("POST", "/api/v1/auth/login", bodyJSON(t, tc.body))
			req.Header.Set("Content-Type", "application/json")
			// Deliberately no Authorization header — login is a public endpoint.

			resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
			if err != nil {
				t.Fatalf("app.Test: %v", err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != tc.wantStatus {
				raw, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d, want %d; body: %s", resp.StatusCode, tc.wantStatus, raw)
			}

			if tc.checkBody != nil {
				var got map[string]any
				decodeBody(t, resp.Body, &got)
				tc.checkBody(t, got)
			}
		})
	}
}

// TestLogin_PublicEndpoint verifies the login route does not require an
// Authorization header, unlike every other admin endpoint.
func TestLogin_PublicEndpoint(t *testing.T) {
	t.Parallel()

	app, database, _ := setupTestApp(t, "file:TestLogin_Public?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Public Login Org", "public-login-org")
	user := mustCreateUserWithPassword(t, database, "public@example.com", "Public User", "secret123")
	mustCreateOrgMembership(t, database, org.ID, user.ID, auth.RoleOrgAdmin)

	req := httptest.NewRequest("POST", "/api/v1/auth/login",
		bodyJSON(t, map[string]any{"email": "public@example.com", "password": "secret123"}))
	req.Header.Set("Content-Type", "application/json")
	// No Authorization header.

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Errorf("status = %d, want 200 (login is public); body: %s", resp.StatusCode, raw)
	}
}

// TestLogin_TokenWorks verifies that the session token returned by a successful
// login is accepted by the auth middleware for a subsequent authenticated request.
func TestLogin_TokenWorks(t *testing.T) {
	t.Parallel()

	app, database, _ := setupTestApp(t, "file:TestLogin_TokenWorks?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Token Works Org", "token-works-org")
	user := mustCreateUserWithPassword(t, database, "tokenworks@example.com", "Token Works User", "mypassword99")
	mustCreateOrgMembership(t, database, org.ID, user.ID, auth.RoleOrgAdmin)

	// Step 1: log in to obtain a session token.
	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login",
		bodyJSON(t, map[string]any{"email": "tokenworks@example.com", "password": "mypassword99"}))
	loginReq.Header.Set("Content-Type", "application/json")

	loginResp, err := app.Test(loginReq, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("login app.Test: %v", err)
	}
	defer loginResp.Body.Close()

	if loginResp.StatusCode != fiber.StatusOK {
		raw, _ := io.ReadAll(loginResp.Body)
		t.Fatalf("login status = %d, want 200; body: %s", loginResp.StatusCode, raw)
	}

	var loginBody map[string]any
	decodeBody(t, loginResp.Body, &loginBody)

	token, _ := loginBody["token"].(string)
	if token == "" {
		t.Fatal("login response token is empty")
	}
	if !strings.HasPrefix(token, "vl_sk_") {
		t.Fatalf("token = %q, want prefix vl_sk_", token)
	}

	// Step 2: use the token to call an authenticated endpoint.
	getReq := httptest.NewRequest("GET", "/api/v1/orgs/"+org.ID, nil)
	getReq.Header.Set("Authorization", "Bearer "+token)

	getResp, err := app.Test(getReq, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("get org app.Test: %v", err)
	}
	defer getResp.Body.Close()

	if getResp.StatusCode != fiber.StatusOK {
		raw, _ := io.ReadAll(getResp.Body)
		t.Errorf("GET /orgs/:id with session token status = %d, want 200; body: %s", getResp.StatusCode, raw)
	}
}

// TestLogin_SSOUserCannotLoginWithPassword verifies that an SSO-only account
// (no password_hash) receives the same generic 401 message as an unknown email,
// preventing user enumeration via differing error messages.
func TestLogin_SSOUserCannotLoginWithPassword(t *testing.T) {
	t.Parallel()

	app, database, _ := setupTestApp(t, "file:TestLogin_SSO?mode=memory&cache=private")

	extID := "oidc-sub-sso999"
	_, err := database.CreateUser(context.Background(), db.CreateUserParams{
		Email:        "sso-user@example.com",
		DisplayName:  "SSO User",
		AuthProvider: "oidc",
		ExternalID:   &extID,
		// PasswordHash deliberately nil — SSO-only account.
	})
	if err != nil {
		t.Fatalf("CreateUser SSO: %v", err)
	}

	req := httptest.NewRequest("POST", "/api/v1/auth/login",
		bodyJSON(t, map[string]any{"email": "sso-user@example.com", "password": "anypassword"}))
	req.Header.Set("Content-Type", "application/json")

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != fiber.StatusUnauthorized {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 401; body: %s", resp.StatusCode, raw)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)

	// SSO accounts return the same message as an unknown email to prevent enumeration.
	if errMsg(got) != "invalid email or password" {
		t.Errorf("error.message = %q, want %q", errMsg(got), "invalid email or password")
	}
}

// errMsg extracts the message string from a JSON error envelope of the form
// {"error": {"code": "...", "message": "..."}}.
// Returns "" if the structure does not match.
func errMsg(body map[string]any) string {
	errObj, _ := body["error"].(map[string]any)
	msg, _ := errObj["message"].(string)
	return msg
}

// slugFor derives a short, URL-safe slug from a test case name.
func slugFor(name string) string {
	r := strings.NewReplacer(" ", "-", "/", "-", "_", "-", "#", "-")
	s := strings.ToLower(r.Replace(name))
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

// TestLogin_CacheHasFullLimitsImmediately verifies that the session key cache
// entry written on a successful login already carries the org, team, and
// per-user limit hierarchy — populated via db.LoadActiveKey +
// auth.KeyInfoFromRecord — rather than a stale or partial entry that would
// only pick up limits on the next periodic cache reload (up to 30s later).
func TestLogin_CacheHasFullLimitsImmediately(t *testing.T) {
	t.Parallel()

	const testPassword = "correcthorsebatterystaple"
	app, database, keyCache := setupTestApp(t, "file:TestLogin_CacheFullLimits?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Login Limits Org", "login-limits-org")
	// Give the org non-zero limits so we can distinguish "populated" from the zero value.
	_, err := database.SQL().ExecContext(context.Background(),
		"UPDATE organizations SET daily_token_limit = 50000, requests_per_minute = 40 WHERE id = ?", org.ID)
	if err != nil {
		t.Fatalf("set org limits: %v", err)
	}

	user := mustCreateUserWithPassword(t, database, "login-limits@example.com", "Login Limits User", testPassword)
	mustCreateOrgMembership(t, database, org.ID, user.ID, auth.RoleMember)

	// Set the per-user limit on the membership so the login path must resolve
	// it via the JOIN, not just org/team limits.
	memberships, err := database.ListOrgMemberships(context.Background(), org.ID, "", 100)
	if err != nil {
		t.Fatalf("ListOrgMemberships: %v", err)
	}
	var membershipID string
	for _, m := range memberships {
		if m.UserID == user.ID {
			membershipID = m.ID
		}
	}
	if membershipID == "" {
		t.Fatal("membership not found")
	}
	rpm := 12
	if _, err := database.UpdateOrgMembership(context.Background(), membershipID, db.UpdateOrgMembershipParams{
		RequestsPerMinute: &rpm,
	}); err != nil {
		t.Fatalf("UpdateOrgMembership: %v", err)
	}

	req := httptest.NewRequest("POST", "/api/v1/auth/login",
		bodyJSON(t, map[string]any{"email": "login-limits@example.com", "password": testPassword}))
	req.Header.Set("Content-Type", "application/json")

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != fiber.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, raw)
	}

	var got map[string]any
	decodeBody(t, resp.Body, &got)
	token, _ := got["token"].(string)
	if token == "" {
		t.Fatal("login response missing token")
	}

	hash := keygen.Hash(token, testHMACSecret)
	ki, ok := keyCache.Get(hash)
	if !ok {
		t.Fatal("session key not found in cache after login")
	}
	if ki.OrgDailyTokenLimit != 50_000 {
		t.Errorf("OrgDailyTokenLimit = %d, want 50000 (must be populated immediately, not after reload)", ki.OrgDailyTokenLimit)
	}
	if ki.OrgRequestsPerMinute != 40 {
		t.Errorf("OrgRequestsPerMinute = %d, want 40", ki.OrgRequestsPerMinute)
	}
	if ki.UserRequestsPerMinute != 12 {
		t.Errorf("UserRequestsPerMinute = %d, want 12 (per-user membership limit must be populated immediately)", ki.UserRequestsPerMinute)
	}
}

// TestLogin_MCPPersonalServersEnabled verifies the login response carries the
// org's personal-MCP flag, matching GET /me.
func TestLogin_MCPPersonalServersEnabled(t *testing.T) {
	t.Parallel()

	app, database, _ := setupTestApp(t, "file:TestLogin_MCPPersonal?mode=memory&cache=private")
	ctx := context.Background()

	org := mustCreateOrg(t, database, "Login MCP Org", "login-mcp-org")
	user := mustCreateUserWithPassword(t, database, "loginmcp@example.com", "Login MCP", "secret123")
	mustCreateOrgMembership(t, database, org.ID, user.ID, auth.RoleMember)

	login := func() bool {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1/auth/login",
			bodyJSON(t, map[string]any{"email": "loginmcp@example.com", "password": "secret123"}))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		var body struct {
			User map[string]any `json:"user"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || resp.StatusCode != fiber.StatusOK {
			t.Fatalf("login status = %d, decode err = %v", resp.StatusCode, err)
		}
		v, ok := body.User["mcp_personal_servers_enabled"].(bool)
		if !ok {
			t.Fatalf("mcp_personal_servers_enabled missing: %v", body.User)
		}
		return v
	}

	for _, enabled := range []bool{true, false} {
		if _, err := database.UpdateOrg(ctx, org.ID, db.UpdateOrgParams{MCPPersonalServersEnabled: &enabled}); err != nil {
			t.Fatalf("update org: %v", err)
		}
		if got := login(); got != enabled {
			t.Errorf("login mcp_personal_servers_enabled = %v, want %v", got, enabled)
		}
	}
}

// TestLogin_OrgLookupErrorStillSucceeds verifies a failing org lookup for the
// personal-MCP flag does not fail the login.
func TestLogin_OrgLookupErrorStillSucceeds(t *testing.T) {
	t.Parallel()

	app, database, _ := setupTestApp(t, "file:TestLogin_OrgLookupError?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "Login Err Org", "login-err-org")
	user := mustCreateUserWithPassword(t, database, "loginerr@example.com", "Login Err", "secret123")
	mustCreateOrgMembership(t, database, org.ID, user.ID, auth.RoleMember)

	if _, err := database.SQL().ExecContext(context.Background(),
		"UPDATE organizations SET mcp_personal_servers_enabled = 'not-a-number' WHERE id = ?", org.ID); err != nil {
		t.Fatalf("corrupt org row: %v", err)
	}
	if _, err := database.GetOrg(context.Background(), org.ID); err == nil {
		t.Fatal("expected GetOrg to fail on the corrupted row")
	}

	req := httptest.NewRequest("POST", "/api/v1/auth/login",
		bodyJSON(t, map[string]any{"email": "loginerr@example.com", "password": "secret123"}))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Token string         `json:"token"`
		User  map[string]any `json:"user"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || resp.StatusCode != fiber.StatusOK {
		t.Fatalf("login status = %d, decode err = %v, want 200", resp.StatusCode, err)
	}
	if body.Token == "" {
		t.Error("token is empty")
	}
	if body.User["mcp_personal_servers_enabled"] != false {
		t.Errorf("mcp_personal_servers_enabled = %v, want false", body.User["mcp_personal_servers_enabled"])
	}
}
