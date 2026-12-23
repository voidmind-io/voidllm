package admin_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
)

// TestLicense_RestartRequiredFor activates a key on an instance that started
// without a license and reads the pending features back.
//
// This test MUST NOT run in parallel because it mutates the license package's
// embedded public key via licensetest.WithTestPublicKey.
func TestLicense_RestartRequiredFor(t *testing.T) {
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	key := licensetest.SignTestJWT(t, priv, licensetest.NewEnterpriseClaims(
		[]string{license.FeatureAuditLogs, license.FeatureSSOOIDC, license.FeatureMultiInstance}))

	database, err := db.Open(t.Context(), config.DatabaseConfig{
		Driver: "sqlite", DSN: "file:TestLicense_RestartRequiredFor?mode=memory&cache=private",
		MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open test DB: %v", err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	if err := migrateTestDB(t.Context(), database.SQL()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}
	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		Resolver: noLookupResolver{}, DB: database, HMACSecret: testHMACSecret, KeyCache: keyCache,
		License: license.NewHolder(license.Verify("", false)),
		// OTel is configured but not part of the key, so it never shows up.
		SkippedAtStartup: []string{license.FeatureAuditLogs, license.FeatureOTelTracing, license.FeatureSSOOIDC},
		RedisStatus:      admin.RedisStatusUnlicensed,
		LicenseExpiry:    license.NewExpiryState(false),
		Log:              slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)
	sysAdmin := addTestKey(t, keyCache, auth.RoleSystemAdmin, "org-restart")
	orgAdmin := addTestKey(t, keyCache, auth.RoleOrgAdmin, "org-restart")

	call := func(method, path, token string, body any) map[string]json.RawMessage {
		t.Helper()
		var req = httptest.NewRequest(method, path, nil)
		if body != nil {
			req = httptest.NewRequest(method, path, bodyJSON(t, body))
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		defer func() {
			if err := resp.Body.Close(); err != nil {
				t.Errorf("close body: %v", err)
			}
		}()
		var out map[string]json.RawMessage
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, decode: %v", resp.StatusCode, err)
		}
		return out
	}
	require := func(got map[string]json.RawMessage, want string) {
		t.Helper()
		if string(got["restart_required_for"]) != want {
			t.Errorf("restart_required_for = %s, want %s", got["restart_required_for"], want)
		}
	}

	require(call("GET", "/api/v1/license", sysAdmin, nil), `[]`)
	const pending = `["audit_logs","sso_oidc","multi_instance"]`
	require(call("PUT", "/api/v1/settings/license", sysAdmin, map[string]string{"key": key}), pending)
	require(call("GET", "/api/v1/license", sysAdmin, nil), pending)
	if _, present := call("GET", "/api/v1/license", orgAdmin, nil)["restart_required_for"]; present {
		t.Error("an org admin received restart_required_for")
	}
}
