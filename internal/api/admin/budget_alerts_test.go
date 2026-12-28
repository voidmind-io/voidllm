// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin_test

import (
	"context"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	"github.com/voidmind-io/voidllm/pkg/crypto"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

var alertTestKey = []byte("0123456789abcdef0123456789abcdef")

type alertFixture struct {
	app      *fiber.App
	database *db.DB
	org      *db.Org
	other    *db.Org
	orgAdmin string
	foreign  string
	member   string
	sysAdmin string
}

func newAlertFixture(t *testing.T, name string, licensed, allowPrivate bool) *alertFixture {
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
	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		Resolver: noLookupResolver{},
		DB:       database, HMACSecret: testHMACSecret, KeyCache: keyCache, EncryptionKey: alertTestKey,
		License:                       license.NewHolder(license.Verify("", licensed)),
		AlertAllowPrivateDestinations: allowPrivate,
		AlertSender:                   alerts.NewSender(mcp.SSRFPolicy{AllowAll: allowPrivate}),
		Log:                           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)

	f := &alertFixture{app: app, database: database}
	f.org = mustCreateOrg(t, database, "Acme", "acme-"+name)
	f.other = mustCreateOrg(t, database, "Other", "other-"+name)
	// Loading the DB keys replaces the cache, so it must come first.
	f.sysAdmin = mustCreateSystemAdminCallerKey(t, database, keyCache, f.org.ID)
	f.orgAdmin = addTestKeyInfo(t, keyCache, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "oa", OrgID: f.org.ID})
	f.foreign = addTestKeyInfo(t, keyCache, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "fa", OrgID: f.other.ID})
	f.member = addTestKeyInfo(t, keyCache, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "mem", OrgID: f.org.ID})
	return f
}

func (f *alertFixture) call(t *testing.T, method, path, token string, body any) (int, map[string]any, string) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		rdr = bodyJSON(t, body)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := f.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if len(raw) > 0 {
		decodeBody(t, strings.NewReader(string(raw)), &out)
	}
	return resp.StatusCode, out, string(raw)
}

func (f *alertFixture) path(suffix string) string {
	return "/api/v1/orgs/" + f.org.ID + "/budget-alerts" + suffix
}

func (f *alertFixture) create(t *testing.T, body map[string]any) (int, map[string]any, string) {
	t.Helper()
	return f.call(t, "POST", f.path(""), f.orgAdmin, body)
}

func TestBudgetAlerts_CreateListNeverReturnsSecrets(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-create", true, true)
	const secretURL = "http://hooks.example.test/services/T000/B000/SECRETTOKEN"

	status, ch, raw := f.create(t, map[string]any{"name": " Ops ", "kind": "webhook", "url": secretURL})
	if status != 201 {
		t.Fatalf("create status = %d, body %s", status, raw)
	}
	secret, _ := ch["signing_secret"].(string)
	if !strings.HasPrefix(secret, "whsec_") {
		t.Errorf("signing_secret = %q, want one-time secret", secret)
	}
	if ch["name"] != "Ops" || ch["kind"] != "webhook" || ch["enabled"] != true || ch["has_signing_secret"] != true {
		t.Errorf("channel = %v", ch)
	}
	if ch["url_hint"] != "hooks.example.test/…" {
		t.Errorf("url_hint = %v", ch["url_hint"])
	}
	if th, _ := ch["thresholds"].([]any); len(th) != 2 || th[0] != float64(80) || th[1] != float64(100) {
		t.Errorf("default thresholds = %v", ch["thresholds"])
	}
	if sc, ok := ch["scopes"].([]any); !ok || len(sc) != 0 {
		t.Errorf("default scopes = %v", ch["scopes"])
	}
	if strings.Contains(raw, "SECRETTOKEN") {
		t.Errorf("create response leaks the url")
	}

	status, list, raw := f.call(t, "GET", f.path(""), f.orgAdmin, nil)
	if status != 200 {
		t.Fatalf("list status = %d", status)
	}
	data, _ := list["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("list = %s", raw)
	}
	if strings.Contains(raw, "SECRETTOKEN") || strings.Contains(raw, secret) || strings.Contains(raw, "\"signing_secret\":") {
		t.Errorf("list leaks secrets: %s", raw)
	}

	// Stored encrypted, with the documented AAD.
	stored, err := f.database.ListBudgetAlertChannels(context.Background(), f.org.ID)
	if err != nil || len(stored) != 1 {
		t.Fatalf("stored = %v, %v", stored, err)
	}
	if strings.Contains(stored[0].URLEnc, "SECRETTOKEN") || strings.Contains(stored[0].SigningSecretEnc, secret) {
		t.Errorf("secrets stored in plaintext")
	}
	got, err := crypto.DecryptString(stored[0].URLEnc, alertTestKey, alerts.URLAAD(f.org.ID, stored[0].ID))
	if err != nil || got != secretURL {
		t.Errorf("decrypt url = %q, %v", got, err)
	}
	gotSecret, err := crypto.DecryptString(stored[0].SigningSecretEnc, alertTestKey, alerts.SecretAAD(f.org.ID, stored[0].ID))
	if err != nil || gotSecret != secret {
		t.Errorf("decrypt secret = %q, %v", gotSecret, err)
	}
}

func TestBudgetAlerts_SlackHasNoSigningSecret(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-slack", true, false)
	status, ch, raw := f.create(t, map[string]any{
		"name": "Slack", "kind": "slack", "url": "https://hooks.slack.com/services/T/B/X",
		"thresholds": []int{100, 50}, "scopes": []string{"key", "org", "org"}, "enabled": false,
	})
	if status != 201 {
		t.Fatalf("status = %d, body %s", status, raw)
	}
	if _, ok := ch["signing_secret"]; ok || ch["has_signing_secret"] != false {
		t.Errorf("slack channel = %v", ch)
	}
	if th := ch["thresholds"].([]any); th[0] != float64(50) || th[1] != float64(100) {
		t.Errorf("thresholds not sorted: %v", th)
	}
	if sc := ch["scopes"].([]any); len(sc) != 2 || sc[0] != "org" || sc[1] != "key" {
		t.Errorf("scopes = %v", sc)
	}
	if ch["enabled"] != false || ch["url_hint"] != "hooks.slack.com/…" {
		t.Errorf("channel = %v", ch)
	}
}

func TestBudgetAlerts_Validation(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-valid", true, false)
	long := strings.Repeat("n", 101)
	tests := []struct {
		name string
		body map[string]any
	}{
		{"empty name", map[string]any{"name": " ", "kind": "slack", "url": "https://hooks.slack.com/x"}},
		{"long name", map[string]any{"name": long, "kind": "slack", "url": "https://hooks.slack.com/x"}},
		{"bad kind", map[string]any{"name": "a", "kind": "sms", "url": "https://hooks.slack.com/x"}},
		{"http url", map[string]any{"name": "a", "kind": "slack", "url": "http://hooks.slack.com/x"}},
		{"no url", map[string]any{"name": "a", "kind": "slack"}},
		{"credentials in url", map[string]any{"name": "a", "kind": "webhook", "url": "https://u:p@example.com/x"}},
		{"loopback url", map[string]any{"name": "a", "kind": "webhook", "url": "https://127.0.0.1/x"}},
		{"localhost url", map[string]any{"name": "a", "kind": "webhook", "url": "https://localhost/x"}},
		{"metadata url", map[string]any{"name": "a", "kind": "webhook", "url": "https://169.254.169.254/x"}},
		{"ftp url", map[string]any{"name": "a", "kind": "webhook", "url": "ftp://example.com/x"}},
		{"no thresholds", map[string]any{"name": "a", "kind": "slack", "url": "https://hooks.slack.com/x", "thresholds": []int{}}},
		{"too many thresholds", map[string]any{"name": "a", "kind": "slack", "url": "https://hooks.slack.com/x", "thresholds": []int{10, 20, 30, 40, 50, 60}}},
		{"duplicate thresholds", map[string]any{"name": "a", "kind": "slack", "url": "https://hooks.slack.com/x", "thresholds": []int{80, 80}}},
		{"threshold zero", map[string]any{"name": "a", "kind": "slack", "url": "https://hooks.slack.com/x", "thresholds": []int{0}}},
		{"threshold 101", map[string]any{"name": "a", "kind": "slack", "url": "https://hooks.slack.com/x", "thresholds": []int{101}}},
		{"bad scope", map[string]any{"name": "a", "kind": "slack", "url": "https://hooks.slack.com/x", "scopes": []string{"model"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, _, raw := f.create(t, tc.body)
			if status != 400 {
				t.Errorf("status = %d, want 400, body %s", status, raw)
			}
		})
	}
	status, _, _ := f.call(t, "POST", f.path(""), f.orgAdmin, nil)
	if status != 400 {
		t.Errorf("empty body status = %d, want 400", status)
	}
}

func TestBudgetAlerts_MaxChannelsPerOrg(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-max", true, false)
	for i := 0; i < db.MaxBudgetAlertChannelsPerOrg; i++ {
		if status, _, raw := f.create(t, map[string]any{"name": "c", "kind": "slack", "url": "https://hooks.slack.com/x"}); status != 201 {
			t.Fatalf("create %d status = %d, body %s", i, status, raw)
		}
	}
	if status, _, _ := f.create(t, map[string]any{"name": "c", "kind": "slack", "url": "https://hooks.slack.com/x"}); status != 409 {
		t.Errorf("11th channel status = %d, want 409", status)
	}
}

func TestBudgetAlerts_RBACAndOrgBoundary(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-rbac", true, false)
	body := map[string]any{"name": "a", "kind": "slack", "url": "https://hooks.slack.com/x"}

	for name, token := range map[string]string{"member": f.member, "foreign org admin": f.foreign} {
		for _, m := range []string{"GET", "POST"} {
			status, _, _ := f.call(t, m, f.path(""), token, body)
			if status != 403 {
				t.Errorf("%s %s status = %d, want 403", name, m, status)
			}
		}
		if status, _, _ := f.call(t, "GET", f.path("/events"), token, nil); status != 403 {
			t.Errorf("%s events status = %d, want 403", name, status)
		}
	}

	// A system admin may manage any org.
	if status, _, raw := f.call(t, "POST", "/api/v1/orgs/"+f.other.ID+"/budget-alerts", f.sysAdmin, body); status != 201 {
		t.Errorf("system admin create status = %d, body %s", status, raw)
	}
	// A channel is only reachable through its own org.
	_, ch, _ := f.create(t, body)
	id := ch["id"].(string)
	if status, _, _ := f.call(t, "PATCH", "/api/v1/orgs/"+f.other.ID+"/budget-alerts/"+id, f.sysAdmin, map[string]any{"name": "x"}); status != 404 {
		t.Errorf("cross-org patch status = %d, want 404", status)
	}
	if status, _, _ := f.call(t, "DELETE", "/api/v1/orgs/"+f.other.ID+"/budget-alerts/"+id, f.sysAdmin, nil); status != 404 {
		t.Errorf("cross-org delete status = %d, want 404", status)
	}
	if status, _, _ := f.call(t, "POST", "/api/v1/orgs/missing/budget-alerts", f.sysAdmin, body); status != 404 {
		t.Errorf("unknown org status = %d, want 404", status)
	}
}

func TestBudgetAlerts_LicenseGate(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-license", false, true)
	body := map[string]any{"name": "a", "kind": "slack", "url": "https://hooks.slack.com/x"}

	status, resp, raw := f.create(t, body)
	if status != 403 {
		t.Fatalf("unlicensed create status = %d, body %s", status, raw)
	}
	if errObj, _ := resp["error"].(map[string]any); errObj["code"] != "feature_unavailable" {
		t.Errorf("error = %v", resp)
	}
	status, list, _ := f.call(t, "GET", f.path(""), f.orgAdmin, nil)
	if status != 200 || len(list["data"].([]any)) != 0 {
		t.Errorf("unlicensed list = %d %v", status, list)
	}
	if status, _, _ := f.call(t, "GET", f.path("/events"), f.orgAdmin, nil); status != 200 {
		t.Errorf("unlicensed events status = %d", status)
	}

	// A channel that exists (for example from before a license lapsed) can be
	// renamed and disabled but not enabled or tested.
	id := f.insertChannel(t, false)
	if status, _, _ := f.call(t, "PATCH", f.path("/"+id), f.orgAdmin, map[string]any{"name": "renamed"}); status != 200 {
		t.Errorf("unlicensed rename status = %d", status)
	}
	if status, _, _ := f.call(t, "PATCH", f.path("/"+id), f.orgAdmin, map[string]any{"enabled": true}); status != 403 {
		t.Errorf("unlicensed enable status = %d, want 403", status)
	}
	if status, _, _ := f.call(t, "POST", f.path("/"+id+"/test"), f.orgAdmin, nil); status != 403 {
		t.Errorf("unlicensed test status = %d, want 403", status)
	}
	if status, _, _ := f.call(t, "DELETE", f.path("/"+id), f.orgAdmin, nil); status != 204 {
		t.Errorf("unlicensed delete status = %d, want 204", status)
	}
}

// insertChannel stores a webhook channel directly.
func (f *alertFixture) insertChannel(t *testing.T, enabled bool) string {
	t.Helper()
	id := "11111111-1111-7111-8111-111111111111"
	urlEnc, err := crypto.EncryptString("https://example.com/hook", alertTestKey, alerts.URLAAD(f.org.ID, id))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if _, err := f.database.CreateBudgetAlertChannel(context.Background(), f.org.ID, db.BudgetAlertChannelParams{
		ID: id, Name: "old", Kind: "slack", URLEnc: urlEnc, Thresholds: []int{80}, Enabled: enabled,
	}); err != nil {
		t.Fatalf("insert channel: %v", err)
	}
	return id
}

func TestBudgetAlerts_UpdateKeepsURLAndRotatesSecret(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-update", true, true)
	_, ch, _ := f.create(t, map[string]any{"name": "hook", "kind": "webhook", "url": "http://one.example.test/a"})
	id := ch["id"].(string)
	secret := ch["signing_secret"].(string)

	status, upd, raw := f.call(t, "PATCH", f.path("/"+id), f.orgAdmin, map[string]any{
		"name": "renamed", "thresholds": []int{90, 60}, "scopes": []string{"team"}, "enabled": false,
	})
	if status != 200 {
		t.Fatalf("patch status = %d, body %s", status, raw)
	}
	if upd["name"] != "renamed" || upd["enabled"] != false || upd["url_hint"] != "one.example.test/…" {
		t.Errorf("updated = %v", upd)
	}
	if th := upd["thresholds"].([]any); th[0] != float64(60) || th[1] != float64(90) {
		t.Errorf("thresholds = %v", th)
	}
	if _, ok := upd["signing_secret"]; ok {
		t.Errorf("plain update returned a signing secret")
	}
	stored, _ := f.database.GetBudgetAlertChannel(context.Background(), f.org.ID, id)
	if got, _ := crypto.DecryptString(stored.SigningSecretEnc, alertTestKey, alerts.SecretAAD(f.org.ID, id)); got != secret {
		t.Errorf("signing secret changed without rotation")
	}

	// Empty url keeps; a new url replaces and is still encrypted.
	if status, upd, _ = f.call(t, "PATCH", f.path("/"+id), f.orgAdmin, map[string]any{"url": ""}); status != 200 || upd["url_hint"] != "one.example.test/…" {
		t.Errorf("empty url patch = %d %v", status, upd)
	}
	if status, upd, _ = f.call(t, "PATCH", f.path("/"+id), f.orgAdmin, map[string]any{"url": "http://two.example.test/b"}); status != 200 || upd["url_hint"] != "two.example.test/…" {
		t.Errorf("new url patch = %d %v", status, upd)
	}

	status, upd, _ = f.call(t, "PATCH", f.path("/"+id), f.orgAdmin, map[string]any{"rotate_signing_secret": true})
	rotated, _ := upd["signing_secret"].(string)
	if status != 200 || !strings.HasPrefix(rotated, "whsec_") || rotated == secret {
		t.Errorf("rotate = %d %v", status, upd)
	}
	stored, _ = f.database.GetBudgetAlertChannel(context.Background(), f.org.ID, id)
	if got, _ := crypto.DecryptString(stored.SigningSecretEnc, alertTestKey, alerts.SecretAAD(f.org.ID, id)); got != rotated {
		t.Errorf("rotated secret not stored")
	}

	if status, _, _ := f.call(t, "PATCH", f.path("/"+id), f.orgAdmin, map[string]any{"thresholds": []int{0}}); status != 400 {
		t.Errorf("invalid patch status = %d, want 400", status)
	}
	if status, _, _ := f.call(t, "PATCH", f.path("/missing"), f.orgAdmin, map[string]any{"name": "x"}); status != 404 {
		t.Errorf("unknown channel status = %d, want 404", status)
	}

	// Slack channels cannot rotate.
	_, slack, _ := f.create(t, map[string]any{"name": "s", "kind": "slack", "url": "https://hooks.slack.com/x"})
	if status, _, _ := f.call(t, "PATCH", f.path("/"+slack["id"].(string)), f.orgAdmin, map[string]any{"rotate_signing_secret": true}); status != 400 {
		t.Errorf("slack rotate status = %d, want 400", status)
	}
}

func TestBudgetAlerts_DeleteSoftDeletes(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-delete", true, false)
	_, ch, _ := f.create(t, map[string]any{"name": "s", "kind": "slack", "url": "https://hooks.slack.com/x"})
	id := ch["id"].(string)
	if status, _, _ := f.call(t, "DELETE", f.path("/"+id), f.orgAdmin, nil); status != 204 {
		t.Fatalf("delete status = %d", status)
	}
	if status, _, _ := f.call(t, "DELETE", f.path("/"+id), f.orgAdmin, nil); status != 404 {
		t.Errorf("second delete status = %d, want 404", status)
	}
	_, list, _ := f.call(t, "GET", f.path(""), f.orgAdmin, nil)
	if len(list["data"].([]any)) != 0 {
		t.Errorf("deleted channel still listed")
	}
	var deletedAt *string
	if err := f.database.SQL().QueryRowContext(context.Background(), "SELECT deleted_at FROM budget_alert_channels WHERE id = ?", id).Scan(&deletedAt); err != nil || deletedAt == nil {
		t.Errorf("row not soft-deleted: %v %v", deletedAt, err)
	}
}

func TestBudgetAlerts_TestEndpoint(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-test", true, true)

	var mu sync.Mutex
	var gotBody []byte
	var gotSig, gotTS, gotEventID string
	status := http.StatusOK
	rcv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody, gotSig = b, r.Header.Get("X-VoidLLM-Signature")
		gotTS, gotEventID = r.Header.Get("X-VoidLLM-Timestamp"), r.Header.Get("X-VoidLLM-Event-Id")
		st := status
		mu.Unlock()
		w.WriteHeader(st)
	}))
	defer rcv.Close()

	_, ch, _ := f.create(t, map[string]any{"name": "hook", "kind": "webhook", "url": rcv.URL})
	id, secret := ch["id"].(string), ch["signing_secret"].(string)

	code, res, raw := f.call(t, "POST", f.path("/"+id+"/test"), f.orgAdmin, nil)
	if code != 200 || res["ok"] != true || res["status_code"] != float64(200) || res["error"] != "" {
		t.Fatalf("test result = %d %s", code, raw)
	}
	mu.Lock()
	body, sig, ts, eventID := gotBody, gotSig, gotTS, gotEventID
	mu.Unlock()
	if !strings.Contains(string(body), `"test":true`) || !strings.Contains(string(body), f.org.ID) {
		t.Errorf("test payload = %s", body)
	}
	if sig != alerts.Sign(secret, ts, body) {
		t.Errorf("test signature = %q", sig)
	}
	if eventID == "" || !strings.Contains(string(body), `"id":"`+eventID+`"`) {
		t.Errorf("event id header %q does not match the payload id in %s", eventID, body)
	}

	// A second test within the cooldown is refused without contacting the
	// destination.
	code, res, _ = f.call(t, "POST", f.path("/"+id+"/test"), f.orgAdmin, nil)
	if code != 429 {
		t.Errorf("second test status = %d, want 429 (cooldown)", code)
	}

	// Another channel failing at HTTP level reports only a coarse code.
	mu.Lock()
	status = http.StatusBadGateway
	mu.Unlock()
	_, ch2, _ := f.create(t, map[string]any{"name": "hook2", "kind": "webhook", "url": rcv.URL})
	code, res, _ = f.call(t, "POST", f.path("/"+ch2["id"].(string)+"/test"), f.orgAdmin, nil)
	if code != 200 || res["ok"] != false || res["status_code"] != float64(502) || res["error"] != "http_error" {
		t.Errorf("failed test result = %d %v", code, res)
	}

	if code, _, _ := f.call(t, "POST", f.path("/missing/test"), f.orgAdmin, nil); code != 404 {
		t.Errorf("unknown channel test status = %d, want 404", code)
	}
	if code, _, _ := f.call(t, "POST", f.path("/"+id+"/test"), f.member, nil); code != 403 {
		t.Errorf("member test status = %d, want 403", code)
	}
}

func TestBudgetAlerts_TestEndpointBlocksInternalDestinations(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-ssrf", true, false)
	rcv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("internal destination was contacted")
	}))
	defer rcv.Close()

	// Plant a channel whose stored URL points at a loopback server, as if it
	// had been saved while private URLs were allowed.
	id := "22222222-2222-7222-8222-222222222222"
	urlEnc, _ := crypto.EncryptString(strings.Replace(rcv.URL, "http://", "http://", 1), alertTestKey, alerts.URLAAD(f.org.ID, id))
	if _, err := f.database.CreateBudgetAlertChannel(context.Background(), f.org.ID, db.BudgetAlertChannelParams{
		ID: id, Name: "x", Kind: "slack", URLEnc: urlEnc, Thresholds: []int{80}, Enabled: true,
	}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	code, res, _ := f.call(t, "POST", f.path("/"+id+"/test"), f.orgAdmin, nil)
	if code != 200 || res["ok"] != false || res["error"] != "unreachable" || res["status_code"] != float64(0) {
		t.Errorf("result = %d %v", code, res)
	}
}

func TestBudgetAlerts_Events(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-events", true, false)
	ctx := context.Background()
	_, ch, _ := f.create(t, map[string]any{"name": "Chan", "kind": "slack", "url": "https://hooks.slack.com/x"})
	chID := ch["id"].(string)

	day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	ev := &db.BudgetAlertEvent{OrgID: f.org.ID, ChannelID: chID, Scope: "key", ScopeID: "k1", ScopeName: "ci", Metric: "cost", Window: "daily", WindowStart: day, Threshold: 80}
	if ok, err := f.database.ClaimBudgetAlertEvent(ctx, ev); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	pending := &db.BudgetAlertEvent{OrgID: f.org.ID, ChannelID: chID, Scope: "key", ScopeID: "k1", ScopeName: "ci", Metric: "cost", Window: "daily", WindowStart: day, Threshold: 100}
	if ok, err := f.database.ClaimBudgetAlertEvent(ctx, pending); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if ok, err := f.database.CompleteBudgetAlertEvent(ctx, ev.ID, "", "sent", 1, "", time.Time{}, time.Now()); err != nil || !ok {
		t.Fatalf("complete: %v %v", ok, err)
	}
	foreign := &db.BudgetAlertEvent{OrgID: f.other.ID, ChannelID: "x", Scope: "org", ScopeID: "o", Metric: "tokens", Window: "daily", WindowStart: day, Threshold: 80}
	if ok, err := f.database.ClaimBudgetAlertEvent(ctx, foreign); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}

	status, resp, raw := f.call(t, "GET", f.path("/events?limit=50"), f.orgAdmin, nil)
	if status != 200 {
		t.Fatalf("status = %d, body %s", status, raw)
	}
	data := resp["data"].([]any)
	if len(data) != 2 {
		t.Fatalf("events = %s", raw)
	}
	newest, oldest := data[0].(map[string]any), data[1].(map[string]any)
	for _, k := range []string{"id", "channel_id", "channel_name", "scope", "scope_id", "scope_name", "metric", "window",
		"threshold", "status", "attempts", "last_error_code", "created_at", "sent_at"} {
		if _, ok := newest[k]; !ok {
			t.Errorf("event lacks %q", k)
		}
	}
	if newest["status"] != "pending" || newest["sent_at"] != nil || oldest["status"] != "sent" || oldest["sent_at"] == nil {
		t.Errorf("events = %v / %v", newest, oldest)
	}
	if oldest["channel_name"] != "Chan" || oldest["scope_name"] != "ci" || oldest["window"] != "daily" {
		t.Errorf("oldest = %v", oldest)
	}

	for _, q := range []string{"limit=0", "limit=abc", "limit=201"} {
		if status, _, _ := f.call(t, "GET", f.path("/events?"+q), f.orgAdmin, nil); status != 400 {
			t.Errorf("%s status = %d, want 400", q, status)
		}
	}
	if status, resp, _ := f.call(t, "GET", f.path("/events?limit=1"), f.orgAdmin, nil); status != 200 || len(resp["data"].([]any)) != 1 {
		t.Errorf("limit=1 = %d %v", status, resp)
	}
}

func TestBudgetAlerts_TestCooldownIsPerChannelAndSetsRetryAfter(t *testing.T) {
	t.Parallel()
	f := newAlertFixture(t, "ba-cooldown", true, true)
	rcv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer rcv.Close()
	_, a, _ := f.create(t, map[string]any{"name": "a", "kind": "slack", "url": rcv.URL})
	_, b, _ := f.create(t, map[string]any{"name": "b", "kind": "slack", "url": rcv.URL})

	if code, _, _ := f.call(t, "POST", f.path("/"+a["id"].(string)+"/test"), f.orgAdmin, nil); code != 200 {
		t.Fatalf("first test status = %d", code)
	}
	req := httptest.NewRequest("POST", f.path("/"+a["id"].(string)+"/test"), nil)
	req.Header.Set("Authorization", "Bearer "+f.orgAdmin)
	resp, err := f.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 429 {
		t.Errorf("repeat test status = %d, want 429", resp.StatusCode)
	}
	if ra := resp.Header.Get("Retry-After"); ra == "" || ra == "0" {
		t.Errorf("Retry-After = %q, want seconds until the cooldown ends", ra)
	}
	if code, _, _ := f.call(t, "POST", f.path("/"+b["id"].(string)+"/test"), f.orgAdmin, nil); code != 200 {
		t.Errorf("other channel status = %d, want 200 (cooldown is per channel)", code)
	}
}

func TestBudgetAlerts_PrivateDestinationsFollowTheirOwnSetting(t *testing.T) {
	t.Parallel()
	// The MCP private-URL switch must not open alert destinations.
	f := newAlertFixture(t, "ba-private-mcp", true, false)
	status, _, raw := f.create(t, map[string]any{"name": "a", "kind": "webhook", "url": "http://127.0.0.1:9/x"})
	if status != 400 {
		t.Errorf("private destination status = %d, want 400, body %s", status, raw)
	}
	allowed := newAlertFixture(t, "ba-private-on", true, true)
	if status, _, raw := allowed.create(t, map[string]any{"name": "a", "kind": "webhook", "url": "http://127.0.0.1:9/x"}); status != 201 {
		t.Errorf("allowed private destination status = %d, body %s", status, raw)
	}
}
