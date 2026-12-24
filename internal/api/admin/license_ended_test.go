package admin_test

import (
	"context"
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
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
)

type endedBody struct {
	Expired          bool   `json:"expired"`
	ExpiredTrial     bool   `json:"expired_trial"`
	Trial            bool   `json:"trial"`
	RestartRequired  bool   `json:"restart_required"`
	DaysLeft         *int   `json:"days_left"`
	ExpiresInSeconds *int64 `json:"expires_in_seconds"`
}

func getEnded(t *testing.T, h *admin.Handler) endedBody {
	t.Helper()
	h.HMACSecret = testHMACSecret
	h.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	h.KeyCache = cache.New[string, auth.KeyInfo]()
	app := fiber.New()
	admin.RegisterRoutes(app, h, h.KeyCache, testHMACSecret, nil)

	req := httptest.NewRequest("GET", "/api/v1/license", nil)
	req.Header.Set("Authorization", "Bearer "+addTestKey(t, h.KeyCache, auth.RoleMember, "org-ended"))
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var body endedBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return body
}

// TestGetLicense_Expiry covers the time left and the answer before and after
// the expiry check. It does not run in parallel: it swaps the embedded public
// key.
func TestGetLicense_Expiry(t *testing.T) {
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)

	signed := func(trial bool) license.License {
		claims := licensetest.NewEnterpriseClaims([]string{license.FeatureAuditLogs})
		claims.Trial = trial
		lic, err := license.ValidateKey(licensetest.SignTestJWT(t, priv, claims))
		if err != nil {
			t.Fatalf("ValidateKey: %v", err)
		}
		return lic
	}

	t.Run("no expiry", func(t *testing.T) {
		for _, lic := range []license.License{license.Verify("", false), license.Verify("", true)} {
			body := getEnded(t, &admin.Handler{License: license.NewHolder(lic)})
			if body.ExpiresInSeconds != nil || body.Expired {
				t.Errorf("%s: expires_in_seconds %v expired %v, want absent and false",
					lic.Plan(), body.ExpiresInSeconds, body.Expired)
			}
		}
	})

	t.Run("running", func(t *testing.T) {
		body := getEnded(t, &admin.Handler{License: license.NewHolder(signed(true))})
		day := int64(24 * time.Hour / time.Second)
		if s := body.ExpiresInSeconds; s == nil || *s > day || *s < day-60 {
			t.Errorf("expires_in_seconds = %v, want about %d", s, day)
		}
		if body.Expired || body.RestartRequired || !body.Trial {
			t.Errorf("body = %+v, want a running trial", body)
		}
	})

	for _, tt := range []struct {
		name         string
		trial, gated bool
	}{
		{name: "paid"},
		{name: "trial with startup features", trial: true, gated: true},
	} {
		t.Run("ended "+tt.name, func(t *testing.T) {
			lic := signed(tt.trial)
			licensetest.Expire(t, lic, time.Now().Add(-time.Minute))
			holder := license.NewHolder(lic)
			state := license.NewExpiryState(tt.gated)
			check := func(when string) {
				t.Helper()
				body := getEnded(t, &admin.Handler{License: holder, LicenseExpiry: state})
				if !body.Expired || body.ExpiredTrial != tt.trial || body.Trial || body.RestartRequired != tt.gated {
					t.Errorf("%s: body = %+v, want expired, trial %v, restart %v", when, body, tt.trial, tt.gated)
				}
				if s := body.ExpiresInSeconds; s == nil || *s > -59 {
					t.Errorf("%s: expires_in_seconds = %v, want about -60", when, s)
				}
				if body.DaysLeft == nil || *body.DaysLeft != 0 {
					t.Errorf("%s: days_left = %v, want 0", when, body.DaysLeft)
				}
			}

			check("before the check")
			if holder.Load() != lic {
				t.Fatal("GET /license replaced the license")
			}
			if !license.CheckExpiry(context.Background(), holder, license.ExpiryWatcherConfig{State: state}) {
				t.Fatal("CheckExpiry() = false, want true")
			}
			check("after the check")
		})
	}
}
