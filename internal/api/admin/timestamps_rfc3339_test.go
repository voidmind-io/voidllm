package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/alerts"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

var rfc3339UTC = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)

// storedPGShape is how PostgreSQL renders a timestamptz in text form with a
// +02 session zone; it is the instant 2026-12-09T08:11:12Z.
const (
	storedPGShape  = "2026-12-09 10:11:12.123456+02"
	wantFromStored = "2026-12-09T08:11:12Z"
)

// tsEnv is a full admin app (system admin caller, registry, licence, alert
// sender) over a real in-memory SQLite database.
type tsEnv struct {
	t      *testing.T
	app    *fiber.App
	db     *db.DB
	sysKey string
	keys   *cache.Cache[string, auth.KeyInfo]
}

func newTSEnv(t *testing.T, name string) *tsEnv {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver: "sqlite", DSN: "file:" + name + "?mode=memory&cache=private",
		MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open test DB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}
	reg, err := proxy.NewRegistry(nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	keyCache := cache.New[string, auth.KeyInfo]()
	h := &admin.Handler{
		Resolver: noLookupResolver{},
		DB:       database, HMACSecret: testHMACSecret, EncryptionKey: alertTestKey, Registry: reg, KeyCache: keyCache,
		License:                       license.NewHolder(license.Verify("", true)),
		AlertAllowPrivateDestinations: true,
		AlertSender:                   alerts.NewSender(mcp.SSRFPolicy{AllowAll: true}),
		MCPAllowPrivateURLs:           true,
		Log:                           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h.ReloadModels = func(ctx context.Context) error {
		return proxy.LoadDBModels(ctx, database, alertTestKey, reg, h.Log, false)
	}
	app := fiber.New()
	admin.RegisterRoutes(app, h, keyCache, testHMACSecret, nil)
	org := mustCreateOrg(t, database, "Home", "home-"+name)
	key := mustCreateSystemAdminCallerKey(t, database, keyCache, org.ID)
	return &tsEnv{t: t, app: app, db: database, sysKey: key, keys: keyCache}
}

func (e *tsEnv) call(method, path, body string) (int, any) {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.sysKey)
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 20 * time.Second})
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var v any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &v); err != nil {
			e.t.Fatalf("%s %s: decode %q: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode, v
}

// timestampFields collects every JSON member whose name ends in "_at" and has
// a string value, keyed by its dotted path with list indexes removed.
func timestampFields(v any, path string, out map[string][]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			p := k
			if path != "" {
				p = path + "." + k
			}
			if s, ok := child.(string); ok && strings.HasSuffix(k, "_at") {
				out[p] = append(out[p], s)
				continue
			}
			timestampFields(child, p, out)
		}
	case []any:
		for _, child := range x {
			timestampFields(child, path, out)
		}
	}
}

// check performs a request, requires wantStatus, requires every timestamp
// member in the response to be RFC 3339 UTC and every name in must to be
// present. It returns the decoded body.
func (e *tsEnv) check(label, method, path, body string, wantStatus int, must ...string) any {
	e.t.Helper()
	status, v := e.call(method, path, body)
	if status != wantStatus {
		e.t.Fatalf("%s: %s %s status = %d, want %d, body %v", label, method, path, status, wantStatus, v)
	}
	got := map[string][]string{}
	timestampFields(v, "", got)
	for p, vals := range got {
		if trimmed := strings.TrimPrefix(p, "data."); trimmed != p {
			got[trimmed] = vals
		}
		for _, s := range vals {
			if !rfc3339UTC.MatchString(s) {
				e.t.Errorf("%s: %s = %q, want RFC 3339 UTC (2006-01-02T15:04:05Z)", label, p, s)
			}
		}
	}
	for _, name := range must {
		if _, ok := got[name]; !ok {
			keys := make([]string, 0, len(got))
			for k := range got {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			e.t.Errorf("%s: response has no timestamp member %q (found %v)", label, name, keys)
		}
	}
	return v
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// asList returns the items of a list response, which is either a bare array
// or an object with a "data" array.
func asList(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	l, _ := obj(v)["data"].([]any)
	return l
}

func str(v any, key string) string {
	s, _ := obj(v)[key].(string)
	return s
}

// rewriteTimestamps stores a PostgreSQL-shaped text value (+02 offset,
// microseconds) in every given timestamp column that exists on the table, so
// the converters are exercised with a shape other than SQLite's default.
func (e *tsEnv) rewriteTimestamps(table string, cols ...string) {
	e.t.Helper()
	for _, c := range cols {
		q := fmt.Sprintf("UPDATE %s SET %s = ? WHERE %s IS NOT NULL", table, c, c)
		if _, err := e.db.SQL().ExecContext(context.Background(), q, storedPGShape); err != nil {
			e.t.Fatalf("rewrite %s.%s: %v", table, c, err)
		}
	}
}

// TestAdminResponses_TimestampsAreRFC3339UTC walks every admin response
// converter on SQLite: first with the database's own CURRENT_TIMESTAMP text,
// then with the same rows rewritten to a PostgreSQL text shape with a +02
// offset, which must come out as the equivalent UTC instant.
func TestAdminResponses_TimestampsAreRFC3339UTC(t *testing.T) {
	t.Parallel()
	e := newTSEnv(t, "ts_rfc3339")

	org := e.check("create org", "POST", "/api/v1/orgs", `{"name":"Acme","slug":"acme-ts"}`, 201, "created_at", "updated_at")
	orgID := str(org, "id")
	orgPath := "/api/v1/orgs/" + orgID

	user := e.check("create user", "POST", "/api/v1/users",
		fmt.Sprintf(`{"email":"ts@example.com","display_name":"TS","password":"correct-horse","org_id":%q,"role":"org_admin"}`, orgID),
		201, "created_at", "updated_at")
	userID := str(user, "id")
	otherUser, err := e.db.CreateUser(context.Background(), db.CreateUserParams{Email: "ts2@example.com", DisplayName: "TS2", AuthProvider: "local"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	team := e.check("create team", "POST", orgPath+"/teams", `{"name":"Core","slug":"core-ts"}`, 201, "created_at", "updated_at")
	teamID := str(team, "id")
	teamPath := orgPath + "/teams/" + teamID

	e.check("create org member", "POST", orgPath+"/members", fmt.Sprintf(`{"user_id":%q,"role":"member"}`, otherUser.ID), 201, "created_at")
	e.check("create team member", "POST", teamPath+"/members", fmt.Sprintf(`{"user_id":%q,"role":"member"}`, userID), 201, "created_at")

	sa := e.check("create service account", "POST", orgPath+"/service-accounts", `{"name":"ci"}`, 201, "created_at", "updated_at")
	saID := str(sa, "id")

	e.check("create invite", "POST", orgPath+"/invites", `{"email":"new@example.com","role":"member"}`, 201)

	key := e.check("create key", "POST", orgPath+"/keys",
		fmt.Sprintf(`{"name":"k1","key_type":"user_key","user_id":%q,"expires_at":"2030-01-02T05:04:05+02:00"}`, userID), 201, "created_at", "updated_at", "expires_at")
	if got := str(key, "expires_at"); got != "2030-01-02T03:04:05Z" {
		t.Errorf("create key expires_at = %q, want the same instant in UTC", got)
	}
	keyID := str(key, "id")

	model := e.check("create model", "POST", "/api/v1/models",
		`{"name":"gpt-ts","provider":"openai","base_url":"https://api.openai.com/v1"}`, 201, "created_at", "updated_at")
	modelID := str(model, "id")
	e.check("create deployment", "POST", "/api/v1/models/"+modelID+"/deployments",
		`{"name":"d1","provider":"openai","base_url":"https://api.openai.com/v1"}`, 201, "created_at", "updated_at")

	// Alias creation stores the caller key id in a column that references users,
	// so the caller key id must be a user id here.
	adminKey := e.sysKey
	e.sysKey = addRegistryTestKey(t, e.keys, auth.RoleSystemAdmin, orgID, userID)
	e.check("create alias", "POST", orgPath+"/model-aliases", `{"alias":"fast","model_name":"gpt-ts"}`, 201, "created_at")
	e.sysKey = adminKey

	mcp := e.check("create mcp server", "POST", "/api/v1/mcp-servers",
		`{"name":"Tools","alias":"tools","url":"http://127.0.0.1:1/mcp","auth_type":"none"}`, 201, "created_at", "updated_at")
	mcpID := str(mcp, "id")

	ch := e.check("create budget alert", "POST", orgPath+"/budget-alerts",
		`{"name":"Ops","kind":"webhook","url":"http://hooks.example.test/x"}`, 201, "created_at", "updated_at")
	chID := str(ch, "id")
	day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	ev := &db.BudgetAlertEvent{OrgID: orgID, ChannelID: chID, Scope: "key", ScopeID: keyID, ScopeName: "k1", Metric: "cost", Window: "daily", WindowStart: day, Threshold: 80}
	if ok, err := e.db.ClaimBudgetAlertEvent(context.Background(), ev); err != nil || !ok {
		t.Fatalf("claim event: %v %v", ok, err)
	}
	if ok, err := e.db.CompleteBudgetAlertEvent(context.Background(), ev.ID, "", "sent", 1, "", time.Time{}, time.Now()); err != nil || !ok {
		t.Fatalf("complete event: %v %v", ok, err)
	}

	readAll := func(phase string) {
		e.check(phase+" get org", "GET", orgPath, "", 200, "created_at", "updated_at")
		e.check(phase+" list orgs", "GET", "/api/v1/orgs", "", 200, "created_at", "updated_at")
		e.check(phase+" get user", "GET", "/api/v1/users/"+userID, "", 200, "created_at", "updated_at")
		e.check(phase+" list users", "GET", "/api/v1/users", "", 200, "created_at", "updated_at")
		e.check(phase+" list org members", "GET", orgPath+"/members", "", 200, "created_at")
		e.check(phase+" get team", "GET", teamPath, "", 200, "created_at", "updated_at")
		e.check(phase+" list teams", "GET", orgPath+"/teams", "", 200, "created_at", "updated_at")
		e.check(phase+" list team members", "GET", teamPath+"/members", "", 200, "created_at")
		e.check(phase+" get service account", "GET", orgPath+"/service-accounts/"+saID, "", 200, "created_at", "updated_at")
		e.check(phase+" list service accounts", "GET", orgPath+"/service-accounts", "", 200, "created_at", "updated_at")
		e.check(phase+" list invites", "GET", orgPath+"/invites", "", 200, "created_at", "expires_at")
		e.check(phase+" get key", "GET", orgPath+"/keys/"+keyID, "", 200, "created_at", "updated_at", "expires_at", "last_used_at")
		e.check(phase+" list keys", "GET", orgPath+"/keys", "", 200, "created_at", "updated_at", "expires_at", "last_used_at")
		e.check(phase+" get model", "GET", "/api/v1/models/"+modelID, "", 200, "created_at", "updated_at")
		e.check(phase+" list models", "GET", "/api/v1/models", "", 200, "created_at", "updated_at")
		e.check(phase+" list deployments", "GET", "/api/v1/models/"+modelID+"/deployments", "", 200, "created_at", "updated_at")
		e.check(phase+" list aliases", "GET", orgPath+"/model-aliases", "", 200, "created_at")
		e.check(phase+" get mcp server", "GET", "/api/v1/mcp-servers/"+mcpID, "", 200, "created_at", "updated_at")
		e.check(phase+" list mcp servers", "GET", "/api/v1/mcp-servers", "", 200, "created_at", "updated_at")
		e.check(phase+" list budget alerts", "GET", orgPath+"/budget-alerts", "", 200, "created_at", "updated_at")
		e.check(phase+" list budget alert events", "GET", orgPath+"/budget-alerts/events", "", 200, "created_at", "sent_at")
	}

	// Mark the key as used so last_used_at is present.
	e.rewriteTimestamps("api_keys", "last_used_at")
	if _, err := e.db.SQL().ExecContext(context.Background(), "UPDATE api_keys SET last_used_at = CURRENT_TIMESTAMP WHERE id = ?", keyID); err != nil {
		t.Fatalf("set last_used_at: %v", err)
	}
	readAll("sqlite default")

	// Rewrite to a PostgreSQL-shaped text with a non-UTC offset.
	for table, cols := range map[string][]string{
		"organizations":         {"created_at", "updated_at"},
		"users":                 {"created_at", "updated_at"},
		"org_memberships":       {"created_at"},
		"teams":                 {"created_at", "updated_at"},
		"team_memberships":      {"created_at"},
		"service_accounts":      {"created_at", "updated_at"},
		"invite_tokens":         {"created_at", "expires_at"},
		"api_keys":              {"created_at", "updated_at", "expires_at", "last_used_at"},
		"models":                {"created_at", "updated_at"},
		"model_deployments":     {"created_at", "updated_at"},
		"model_aliases":         {"created_at"},
		"mcp_servers":           {"created_at", "updated_at"},
		"budget_alert_channels": {"created_at", "updated_at"},
		"budget_alert_events":   {"created_at", "sent_at"},
	} {
		e.rewriteTimestamps(table, cols...)
	}
	readAll("postgres shape")

	// The rewritten values are the +02 instant in UTC, everywhere.
	for _, tc := range []struct{ label, path, field string }{
		{"org", orgPath, "created_at"},
		{"user", "/api/v1/users/" + userID, "updated_at"},
		{"team", teamPath, "created_at"},
		{"service account", orgPath + "/service-accounts/" + saID, "updated_at"},
		{"key", orgPath + "/keys/" + keyID, "last_used_at"},
		{"key expiry", orgPath + "/keys/" + keyID, "expires_at"},
		{"model", "/api/v1/models/" + modelID, "created_at"},
		{"mcp server", "/api/v1/mcp-servers/" + mcpID, "updated_at"},
	} {
		_, v := e.call("GET", tc.path, "")
		if got := str(v, tc.field); got != wantFromStored {
			t.Errorf("%s %s = %q, want %q", tc.label, tc.field, got, wantFromStored)
		}
	}
	for _, tc := range []struct{ label, path, field string }{
		{"invite", orgPath + "/invites", "expires_at"},
		{"org member", orgPath + "/members", "created_at"},
		{"team member", teamPath + "/members", "created_at"},
		{"alias", orgPath + "/model-aliases", "created_at"},
		{"deployment", "/api/v1/models/" + modelID + "/deployments", "updated_at"},
		{"budget alert", orgPath + "/budget-alerts", "updated_at"},
		{"budget alert event", orgPath + "/budget-alerts/events", "sent_at"},
		{"budget alert event created", orgPath + "/budget-alerts/events", "created_at"},
	} {
		_, v := e.call("GET", tc.path, "")
		list := asList(v)
		if len(list) == 0 {
			t.Errorf("%s: empty list", tc.label)
			continue
		}
		if got := str(list[0], tc.field); got != wantFromStored {
			t.Errorf("%s %s = %q, want %q", tc.label, tc.field, got, wantFromStored)
		}
	}

	// Rotation returns converted timestamps for the new key and the old key's
	// grace expiry.
	e.check("rotate key", "POST", orgPath+"/keys/"+keyID+"/rotate", `{}`, 200, "new_key.expires_at", "old_key.expires_at")
}

func TestAdminResponses_LicenseExpiryIsUTC(t *testing.T) {
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	claims := licensetest.NewEnterpriseClaims([]string{license.FeatureAuditLogs})
	jwtKey := licensetest.SignTestJWT(t, priv, claims)

	e := newTSEnv(t, "ts_license")
	status, v := e.call("PUT", "/api/v1/settings/license", fmt.Sprintf(`{"key":%q}`, jwtKey))
	if status != http.StatusOK {
		t.Fatalf("SetLicense status = %d, body %v", status, v)
	}
	set := map[string][]string{}
	timestampFields(obj(v)["license"], "", set)
	status, v = e.call("GET", "/api/v1/license", "")
	if status != http.StatusOK {
		t.Fatalf("GetLicense status = %d", status)
	}
	get := map[string][]string{}
	timestampFields(v, "", get)
	for label, fields := range map[string]map[string][]string{"set": set, "get": get} {
		if len(fields["expires_at"]) != 1 {
			t.Errorf("%s: expires_at missing: %v", label, fields)
			continue
		}
		if s := fields["expires_at"][0]; !strings.HasSuffix(s, "Z") {
			t.Errorf("%s: expires_at = %q, want a UTC instant ending in Z", label, s)
		}
	}
}
