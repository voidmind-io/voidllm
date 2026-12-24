package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
)

// TestGetLicense_TrialUsed covers trial_used across restarts, which are a new
// holder and handler on the same database. It does not run in parallel: it
// swaps the embedded public key.
func TestGetLicense_TrialUsed(t *testing.T) {
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	ctx := context.Background()

	key := func(trial bool, id, instance string, expiresIn time.Duration) string {
		claims := licensetest.NewEnterpriseClaims(nil)
		claims.Trial, claims.ID, claims.InstanceID = trial, id, instance
		claims.ExpiresAt = jwt.NewNumericDate(time.Now().Add(expiresIn))
		return licensetest.SignTestJWT(t, priv, claims)
	}
	newDB := func(t *testing.T) *db.DB {
		t.Helper()
		database, err := db.Open(ctx, config.DatabaseConfig{
			Driver:       "sqlite",
			DSN:          fmt.Sprintf("file:trialused_%d?mode=memory&cache=private", time.Now().UnixNano()),
			MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute,
		})
		if err != nil {
			t.Fatalf("open test DB: %v", err)
		}
		t.Cleanup(func() { _ = database.Close() })
		if err := migrateTestDB(ctx, database.SQL()); err != nil {
			t.Fatalf("run migrations: %v", err)
		}
		return database
	}
	// trialUsed asks a freshly started handler holding lic.
	trialUsed := func(t *testing.T, database *db.DB, lic license.License) bool {
		t.Helper()
		keys := cache.New[string, auth.KeyInfo]()
		h := &admin.Handler{
			DB: database, License: license.NewHolder(lic), KeyCache: keys, HMACSecret: testHMACSecret,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		app := fiber.New()
		admin.RegisterRoutes(app, h, keys, testHMACSecret, nil)
		req := httptest.NewRequest("GET", "/api/v1/license", nil)
		req.Header.Set("Authorization", "Bearer "+addTestKey(t, keys, auth.RoleMember, "org-trial"))
		resp, err := app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		var body struct {
			TrialUsed *bool `json:"trial_used"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.TrialUsed == nil {
			t.Fatalf("decode: %v, trial_used present = %v", err, body.TrialUsed != nil)
		}
		return *body.TrialUsed
	}
	community := license.Verify("", false)

	t.Run("recorded end survives a restart", func(t *testing.T) {
		database := newDB(t)
		if trialUsed(t, database, community) {
			t.Fatal("trial_used = true before any trial")
		}
		trial, err := license.ValidateKey(key(true, "t1", "", time.Hour))
		if err != nil {
			t.Fatalf("ValidateKey: %v", err)
		}
		if trialUsed(t, database, trial) {
			t.Error("trial_used = true while the trial runs")
		}
		if err := license.RecordEndedTrial(ctx, database, trial); err != nil {
			t.Fatalf("RecordEndedTrial: %v", err)
		}
		if !trialUsed(t, database, community) {
			t.Error("trial_used = false after a restart")
		}
		paid, err := license.ValidateKey(key(false, "p1", "", time.Hour))
		if err != nil {
			t.Fatalf("ValidateKey: %v", err)
		}
		if !trialUsed(t, database, paid) {
			t.Error("trial_used = false once another license is active")
		}
	})

	tests := []struct {
		name string
		key  string
		want bool
	}{
		{"trial ended while stopped", key(true, "t2", "", -time.Hour), true},
		{"trial of this instance ended", key(true, "t3", "here", -time.Hour), true},
		{"paid license ended", key(false, "p2", "", -time.Hour), false},
		{"trial of another instance", key(true, "t4", "elsewhere", -time.Hour), false},
		{"trial still running", key(true, "t5", "", time.Hour), false},
		{"no license key", "not a key", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			database := newDB(t)
			if err := license.NewHolder(community).RecordLapsedTrial(ctx, database, tt.key, "here"); err != nil {
				t.Fatalf("RecordLapsedTrial: %v", err)
			}
			if got := trialUsed(t, database, community); got != tt.want {
				t.Errorf("trial_used = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("an older key of the running trial", func(t *testing.T) {
		database := newDB(t)
		current, err := license.ValidateKey(key(true, "t6", "", time.Hour))
		if err != nil {
			t.Fatalf("ValidateKey: %v", err)
		}
		if err := license.NewHolder(current).RecordLapsedTrial(ctx, database, key(true, "t6", "", -time.Hour), "here"); err != nil {
			t.Fatalf("RecordLapsedTrial: %v", err)
		}
		if err := license.CheckTrialNotEnded(ctx, database, current); err != nil {
			t.Errorf("the running trial was recorded as ended: %v", err)
		}
	})

	// The expiry check has not run yet when another key replaces the trial.
	t.Run("trial recorded when it is replaced", func(t *testing.T) {
		database := newDB(t)
		trial, err := license.ValidateKey(key(true, "t7", "", time.Hour))
		if err != nil {
			t.Fatalf("ValidateKey: %v", err)
		}
		licensetest.Expire(t, trial, time.Now().Add(-time.Second))
		keys := cache.New[string, auth.KeyInfo]()
		h := &admin.Handler{
			DB: database, License: license.NewHolder(trial), KeyCache: keys, HMACSecret: testHMACSecret,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		app := fiber.New()
		admin.RegisterRoutes(app, h, keys, testHMACSecret, nil)
		body := `{"key":"` + key(false, "p3", "", time.Hour) + `"}`
		req := httptest.NewRequest("PUT", "/api/v1/settings/license", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+addTestKey(t, keys, auth.RoleSystemAdmin, ""))
		resp, err := app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		if used, err := license.HasEndedTrial(ctx, database); err != nil || !used {
			t.Errorf("recorded = %v, error = %v, want the replaced trial recorded", used, err)
		}
	})

	t.Run("unreadable list", func(t *testing.T) {
		database := newDB(t)
		if err := database.SetSetting(ctx, "ended_trial_ids", "{"); err != nil {
			t.Fatalf("SetSetting: %v", err)
		}
		if trialUsed(t, database, community) {
			t.Error("trial_used = true from an unreadable list")
		}
	})
}

// TestGetLicense_RedisNoLongerIncluded checks that both restart fields agree
// when a key without multi-instance support replaced one that had it while
// Redis is connected.
func TestGetLicense_RedisNoLongerIncluded(t *testing.T) {
	t.Parallel()

	body := getEnded(t, &admin.Handler{
		License:     license.NewHolder(license.Verify("", false)),
		RedisStatus: admin.RedisStatusActive,
	})
	if !body.RestartRequired || body.Expired {
		t.Errorf("restart_required = %v, expired = %v, want true and false", body.RestartRequired, body.Expired)
	}
}
