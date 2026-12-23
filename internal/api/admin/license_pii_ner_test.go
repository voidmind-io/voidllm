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
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
)

type fixedNERState ner.State

func (s fixedNERState) State() ner.State { return ner.State(s) }

func TestGetLicense_PIINER(t *testing.T) {
	t.Parallel()
	_, database, _ := setupTestApp(t, "file:TestGetLicense_PIINER?mode=memory&cache=private")
	for _, tt := range []struct {
		name   string
		source admin.PIINERStatusSource
		role   string
		want   string
	}{
		{"system admin", fixedNERState(ner.StateHelperLicenseRequired), auth.RoleSystemAdmin, `{"mode":"sidecar","state":"helper_license_required"}`},
		{"org admin", fixedNERState(ner.StateReady), auth.RoleOrgAdmin, ""},
		{"not configured", nil, auth.RoleSystemAdmin, ""},
	} {
		keyCache := cache.New[string, auth.KeyInfo]()
		handler := &admin.Handler{
			DB: database, HMACSecret: testHMACSecret, KeyCache: keyCache,
			License: license.NewHolder(license.Verify("", false)), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			PIINER: tt.source, PIINERMode: "sidecar",
		}
		app := fiber.New()
		admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)
		req := httptest.NewRequest("GET", "/api/v1/license", nil)
		req.Header.Set("Authorization", "Bearer "+addTestKey(t, keyCache, tt.role, "org-ner"))
		resp, err := app.Test(req, fiber.TestConfig{Timeout: 4 * time.Second})
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		var body struct {
			PIINER json.RawMessage `json:"pii_ner"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
		if string(body.PIINER) != tt.want {
			t.Errorf("%s: pii_ner = %s, want %s", tt.name, body.PIINER, tt.want)
		}
	}
}
