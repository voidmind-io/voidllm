package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// themeTestApp is one migrated SQLite app with a valid org, a local user, and
// an active bearer session for that user.
type themeTestApp struct {
	app      *fiber.App
	database *db.DB
	keys     *cache.Cache[string, auth.KeyInfo]
	org      *db.Org
	user     *db.User
	token    string
}

func newThemeTestApp(t *testing.T) *themeTestApp {
	t.Helper()
	slug := strings.ToLower(strings.NewReplacer("/", "-", " ", "-", ":", "-").Replace(t.Name()))
	app, database, keys := setupTestApp(t, "file:"+t.Name()+"?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Theme Org", slug)
	user := mustCreateUserWithPassword(t, database, slug+"@example.com", "Theme User", "secret123")
	mustCreateOrgMembership(t, database, org.ID, user.ID, auth.RoleMember)
	token := injectSession(t, database, keys, user, "theme session")
	return &themeTestApp{app: app, database: database, keys: keys, org: org, user: user, token: token}
}

func doThemeRequest(t *testing.T, app *fiber.App, method, path, token, rawBody string) (int, []byte) {
	t.Helper()
	var body io.Reader
	if rawBody != "" {
		body = strings.NewReader(rawBody)
	}
	req := httptest.NewRequest(method, path, body)
	if rawBody != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s body: %v", method, path, err)
	}
	return resp.StatusCode, raw
}

func decodeThemeMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return got
}

func (f *themeTestApp) patch(t *testing.T, token, body string) (int, map[string]any) {
	t.Helper()
	status, raw := doThemeRequest(t, f.app, http.MethodPatch, "/api/v1/me/preferences", token, body)
	return status, decodeThemeMap(t, raw)
}

func TestMe_ThemeIsNullUntilSetAndExposed(t *testing.T) {
	t.Parallel()
	f := newThemeTestApp(t)

	status, raw := doThemeRequest(t, f.app, http.MethodGet, "/api/v1/me", f.token, "")
	if status != http.StatusOK {
		t.Fatalf("GET /me status = %d, want 200: %s", status, raw)
	}
	me := decodeThemeMap(t, raw)
	theme, present := me["theme"]
	if !present {
		t.Fatalf("GET /me missing theme field: %s", raw)
	}
	if theme != nil {
		t.Fatalf("GET /me theme = %v, want null", theme)
	}

	for _, want := range []string{"light", "system", "dark"} {
		status, body := f.patch(t, f.token, `{"theme":"`+want+`"}`)
		if status != http.StatusOK {
			t.Fatalf("PATCH theme=%s status = %d, want 200: %v", want, status, body)
		}
		if body["theme"] != want {
			t.Fatalf("PATCH response theme = %v, want %q", body["theme"], want)
		}

		status, raw = doThemeRequest(t, f.app, http.MethodGet, "/api/v1/me", f.token, "")
		if status != http.StatusOK {
			t.Fatalf("GET /me after theme=%s status = %d, want 200", want, status)
		}
		me = decodeThemeMap(t, raw)
		if me["theme"] != want {
			t.Fatalf("GET /me theme = %v, want %q", me["theme"], want)
		}
	}
}

func TestLogin_IncludesTheme(t *testing.T) {
	t.Parallel()
	f := newThemeTestApp(t)

	theme := "light"
	if err := f.database.UpdateUserTheme(context.Background(), f.user.ID, &theme); err != nil {
		t.Fatalf("UpdateUserTheme: %v", err)
	}
	status, raw := doThemeRequest(t, f.app, http.MethodPost, "/api/v1/auth/login", "",
		`{"email":"`+f.user.Email+`","password":"secret123"}`)
	if status != http.StatusOK {
		t.Fatalf("login status = %d, want 200: %s", status, raw)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode login: %v", err)
	}
	userField, ok := body["user"].(map[string]any)
	if !ok {
		t.Fatalf("login user missing: %v", body)
	}
	got, present := userField["theme"]
	if !present || got != "light" {
		t.Fatalf("login user.theme = %v (present=%v), want %q", got, present, "light")
	}
}

func TestUpdatePreferences_RejectsInvalidValues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
	}{
		{name: "unknown value", body: `{"theme":"sepia"}`},
		{name: "empty string", body: `{"theme":""}`},
		{name: "missing theme", body: `{}`},
		{name: "null theme", body: `{"theme":null}`},
		{name: "wrong type", body: `{"theme":42}`},
		{name: "malformed JSON", body: `{`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newThemeTestApp(t)
			status, body := f.patch(t, f.token, tc.body)
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %v", status, body)
			}
			errObj, _ := body["error"].(map[string]any)
			code, _ := errObj["code"].(string)
			message, _ := errObj["message"].(string)
			if code != "bad_request" {
				t.Fatalf("error.code = %q, want bad_request", code)
			}
			for _, allowed := range []string{"dark", "light", "system"} {
				if !strings.Contains(message, allowed) {
					t.Fatalf("error.message %q does not list %q", message, allowed)
				}
			}
			got, err := f.database.GetUser(context.Background(), f.user.ID)
			if err != nil {
				t.Fatalf("GetUser: %v", err)
			}
			if got.Theme != nil {
				t.Fatalf("theme after rejected PATCH = %q, want NULL", *got.Theme)
			}
		})
	}
}

func TestUpdatePreferences_RequiresAuthentication(t *testing.T) {
	t.Parallel()
	f := newThemeTestApp(t)
	status, raw := doThemeRequest(t, f.app, http.MethodPatch, "/api/v1/me/preferences", "", `{"theme":"dark"}`)
	if status != http.StatusUnauthorized {
		t.Fatalf("missing auth status = %d, want 401: %s", status, raw)
	}
	got, err := f.database.GetUser(context.Background(), f.user.ID)
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if got.Theme != nil {
		t.Fatalf("theme after unauthorized PATCH = %q, want NULL", *got.Theme)
	}
}

func TestUpdatePreferences_RejectsNonUserKey(t *testing.T) {
	t.Parallel()
	f := newThemeTestApp(t)

	// A team key resolves through the auth middleware to a KeyInfo without UserID.
	teamKey, err := keygen.Generate(keygen.KeyTypeTeam)
	if err != nil {
		t.Fatalf("generate team key: %v", err)
	}
	f.keys.Set(keygen.Hash(teamKey, testHMACSecret), auth.KeyInfo{
		ID: "theme-team-key", KeyType: keygen.KeyTypeTeam, Role: auth.RoleMember,
		OrgID: f.org.ID, TeamID: "theme-team", Name: "team theme key",
	})
	status, raw := doThemeRequest(t, f.app, http.MethodPatch, "/api/v1/me/preferences", teamKey,
		`{"theme":"dark"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("team key status = %d, want 400: %s", status, raw)
	}
	got, err := f.database.GetUser(context.Background(), f.user.ID)
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if got.Theme != nil {
		t.Fatalf("theme after team key PATCH = %q, want NULL", *got.Theme)
	}
}

func TestUpdatePreferences_ReturnsNotFoundForDeletedUser(t *testing.T) {
	t.Parallel()
	f := newThemeTestApp(t)
	if err := f.database.DeleteUser(context.Background(), f.user.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}

	// The cached user key passes auth middleware (deletion does not evict
	// test-injected sessions); the handler's update must map ErrNotFound to 404.
	status, raw := doThemeRequest(t, f.app, http.MethodPatch, "/api/v1/me/preferences", f.token, `{"theme":"dark"}`)
	if status != http.StatusNotFound {
		t.Fatalf("deleted user PATCH status = %d, want 404: %s", status, raw)
	}
}

func TestUpdatePreferences_DoesNotAuditTheme(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := "file:TestPreferencesAuditDoesNotAuditTheme?mode=memory&cache=private"
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver: "sqlite", DSN: dsn, MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	auditLogger := audit.NewLogger(database, config.AuditConfig{BufferSize: 100, FlushInterval: 24 * time.Hour}, discard)
	auditLogger.Start()
	keys := cache.New[string, auth.KeyInfo]()
	h := &admin.Handler{
		DB: database, HMACSecret: testHMACSecret, KeyCache: keys,
		License: license.NewHolder(license.Verify("", true)), AuditLogger: auditLogger,
		Log: discard,
	}
	app := fiber.New()
	admin.RegisterRoutes(app, h, keys, testHMACSecret, auditLogger)

	org := mustCreateOrg(t, database, "Audit Org", "audit-theme-org")
	user := mustCreateUserWithPassword(t, database, "audit-theme@example.com", "Audit Theme", "secret123")
	mustCreateOrgMembership(t, database, org.ID, user.ID, auth.RoleMember)
	token := injectSession(t, database, keys, user, "audit session")

	status, raw := doThemeRequest(t, app, http.MethodPatch, "/api/v1/me/preferences", token, `{"theme":"dark"}`)
	if status != http.StatusOK {
		t.Fatalf("PATCH status = %d, want 200: %s", status, raw)
	}
	auditLogger.Stop()

	result, err := audit.Query(ctx, database, audit.QueryParams{})
	if err != nil {
		t.Fatalf("audit.Query: %v", err)
	}
	for _, e := range result.Events {
		if e.ResourceType == "preference" || strings.Contains(e.Description, "theme") {
			t.Fatalf("theme preference caused an audit entry: %+v", e)
		}
	}
}
