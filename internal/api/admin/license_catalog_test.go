package admin_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http/httptest"
	"net/url"
	"slices"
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
	"github.com/voidmind-io/voidllm/internal/licensetest"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/internal/sso"
)

type catalogFeature struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Plan     string  `json:"plan"`
	Included bool    `json:"included"`
	State    *string `json:"state"`
}

// getCatalog requests GET /license as role and returns the catalog by id. An
// absent state is "".
func getCatalog(t *testing.T, h *admin.Handler, role string) (included map[string]bool, states map[string]string) {
	t.Helper()
	h.HMACSecret = testHMACSecret
	h.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	h.KeyCache = cache.New[string, auth.KeyInfo]()
	app := fiber.New()
	admin.RegisterRoutes(app, h, h.KeyCache, testHMACSecret, nil)

	req := httptest.NewRequest("GET", "/api/v1/license", nil)
	req.Header.Set("Authorization", "Bearer "+addTestKey(t, h.KeyCache, role, "org-catalog"))
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body struct {
		Catalog []catalogFeature `json:"feature_catalog"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Catalog) != len(license.Catalog()) {
		t.Fatalf("catalog has %d entries, want %d", len(body.Catalog), len(license.Catalog()))
	}
	included, states = map[string]bool{}, map[string]string{}
	for _, f := range body.Catalog {
		included[f.ID] = f.Included
		if f.State != nil {
			states[f.ID] = *f.State
		} else {
			states[f.ID] = ""
		}
	}
	return included, states
}

var (
	proFeatures = []string{license.FeatureMultiOrg, license.FeatureCostReports, license.FeaturePIIGovernance}
	// oldEnterprise is an Enterprise key from before multi_instance,
	// pii_governance and pii_ner_service existed.
	oldEnterprise = []string{
		license.FeatureMultiOrg, license.FeatureCostReports, license.FeatureSSOOIDC,
		license.FeatureAuditLogs, license.FeatureOTelTracing, license.FeatureFallbackChains, "custom_roles",
	}
)

// TestGetLicense_CatalogPlans does not run in parallel: it swaps the embedded
// public key.
func TestGetLicense_CatalogPlans(t *testing.T) {
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)

	signed := func(features []string, plan string, trial bool) license.License {
		claims := licensetest.NewEnterpriseClaims(features)
		claims.Plan, claims.Trial = plan, trial
		return license.Verify(licensetest.SignTestJWT(t, priv, claims), false)
	}
	expired := signed(license.AllFeatures(), "enterprise", false)
	licensetest.Expire(t, expired, time.Now().Add(-time.Hour))

	paid := map[string]bool{}
	var allPaid, proPaid []string
	for _, e := range license.Catalog() {
		if e.Plan == license.PlanCommunity {
			continue
		}
		paid[e.ID] = true
		allPaid = append(allPaid, e.ID)
		if e.Plan == license.PlanPro {
			proPaid = append(proPaid, e.ID)
		}
	}
	// The old key predates PII rules; multi_instance and the NER service
	// follow from the Enterprise plan.
	oldPaid := slices.DeleteFunc(slices.Clone(allPaid), func(id string) bool {
		return id == license.FeaturePIIGovernance
	})

	tests := []struct {
		name string
		lic  license.License
		want []string
	}{
		{"community", license.Verify("", false), nil},
		{"pro", signed(proFeatures, "pro", false), proPaid},
		{"enterprise", signed(license.AllFeatures(), "enterprise", false), allPaid},
		{"old enterprise", signed(oldEnterprise, "enterprise", false), oldPaid},
		{"trial", signed(license.AllFeatures(), "enterprise", true), allPaid},
		{"expired", expired, nil},
		{"dev", license.Verify("", true), allPaid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			included, states := getCatalog(t, &admin.Handler{
				License: license.NewHolder(tt.lic),
				DB:      openCatalogDB(t),
			}, auth.RoleSystemAdmin)
			if _, ok := included["custom_roles"]; ok {
				t.Error("catalog lists custom_roles")
			}
			for _, e := range license.Catalog() {
				want := !paid[e.ID] || slices.Contains(tt.want, e.ID)
				if included[e.ID] != want {
					t.Errorf("%s included = %v, want %v", e.ID, included[e.ID], want)
				}
				if (states[e.ID] == "not_included") == want {
					t.Errorf("%s state = %q with included %v", e.ID, states[e.ID], want)
				}
			}
		})
	}
}

// stateOfBudgetAlerts is "" when budget alerts are included, because whether a
// channel is enabled is not looked up.
func stateOfBudgetAlerts(included map[string]bool) string {
	if included[license.CatalogBudgetAlerts] {
		return ""
	}
	return "not_included"
}

func compareStates(t *testing.T, got, want map[string]string) {
	t.Helper()
	if maps.Equal(got, want) {
		return
	}
	for id := range want {
		if got[id] != want[id] {
			t.Errorf("%s state = %q, want %q", id, got[id], want[id])
		}
	}
}

// fullHandler has every configurable feature configured and running.
func fullHandler(t *testing.T, lic license.License) *admin.Handler {
	t.Helper()
	registry, err := proxy.NewRegistry([]config.ModelConfig{
		{Name: "a", Provider: "openai", BaseURL: "http://127.0.0.1:1", Fallback: "b"},
		{Name: "b", Provider: "openai", BaseURL: "http://127.0.0.1:1"},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return &admin.Handler{
		License:           license.NewHolder(lic),
		DB:                openCatalogDB(t),
		Registry:          registry,
		FallbackMaxDepth:  3,
		RedisStatus:       admin.RedisStatusActive,
		AuditLogger:       &audit.Logger{},
		SSOProvider:       &sso.Provider{},
		OTelActive:        true,
		StartupConfigured: license.StartupConfig{Audit: true, OTel: true, SSO: true},
		CodeModeServer:    mcp.NewServer("code-mode", "test"),
		OAuthUser:         userauth.NewService(userauth.Config{PublicURL: "https://voidllm.example"}),
		PIINER:            fixedNERState(ner.StateReady),
		PIINERMode:        config.NERModeSidecar,
		PIIEnabled:        true,
	}
}

var configured = []string{
	license.FeatureSSOOIDC, license.FeatureAuditLogs, license.FeatureOTelTracing,
	license.FeatureFallbackChains, license.FeatureMultiInstance, license.FeaturePIINERService,
	license.CatalogCodeMode, license.CatalogMCPUserOAuth, license.CatalogPIIMasking,
}

func TestGetLicense_CatalogStates(t *testing.T) {
	t.Parallel()

	dev := license.Verify("", true)
	community := license.Verify("", false)

	// want lists the states that differ from "active" for included features.
	all := func(state string, ids ...string) map[string]string {
		m := map[string]string{}
		for _, id := range ids {
			m[id] = state
		}
		return m
	}
	startup := []string{license.FeatureSSOOIDC, license.FeatureAuditLogs, license.FeatureOTelTracing}
	hidden := []string{
		license.FeatureSSOOIDC, license.FeatureAuditLogs, license.FeatureOTelTracing,
		license.FeatureFallbackChains, license.FeaturePIINERService,
		license.CatalogCodeMode, license.CatalogMCPUserOAuth, license.CatalogPIIMasking,
	}
	unconfigured := func(h *admin.Handler) {
		*h = admin.Handler{License: h.License, DB: h.DB}
	}

	tests := []struct {
		name   string
		lic    license.License
		role   string
		modify func(h *admin.Handler)
		want   map[string]string
	}{
		{name: "all running", lic: dev},
		{name: "nothing configured", lic: dev, modify: unconfigured, want: func() map[string]string {
			m := all("not_configured", configured...)
			// PII rules can switch masking on for one organization.
			m[license.CatalogPIIMasking] = ""
			return m
		}()},
		{name: "waiting for restart", lic: dev, modify: func(h *admin.Handler) {
			h.AuditLogger, h.SSOProvider, h.OTelActive = nil, nil, false
			h.SkippedAtStartup = startup
			h.RedisStatus = admin.RedisStatusUnlicensed
		}, want: all("restart_required", append(slices.Clone(startup), license.FeatureMultiInstance)...)},
		{name: "failed to start", lic: dev, modify: func(h *admin.Handler) {
			h.SSOProvider, h.OTelActive = nil, false
			h.RedisStatus = admin.RedisStatusUnreachable
			h.PIINER = fixedNERState(ner.StateUnavailable)
		}, want: all("", license.FeatureSSOOIDC, license.FeatureOTelTracing,
			license.FeatureMultiInstance, license.FeaturePIINERService)},
		{name: "managed name detection and no fallback model", lic: dev, modify: func(h *admin.Handler) {
			h.PIINERMode = config.NERModeManaged
			registry, err := proxy.NewRegistry(nil)
			if err != nil {
				t.Fatalf("NewRegistry: %v", err)
			}
			h.Registry = registry
		}, want: all("not_configured", license.FeaturePIINERService, license.FeatureFallbackChains)},
		{name: "member", lic: dev, role: auth.RoleMember, want: all("", hidden...)},
		{name: "org admin", lic: dev, role: auth.RoleOrgAdmin, want: all("", hidden...)},
		// A policy stored under a license stays in force without it.
		{name: "community with a stored policy", lic: community, modify: func(h *admin.Handler) {
			unconfigured(h)
			h.PIIPolicies = proxy.NewPIIPolicyCache(piiGlobalConfig(false))
			h.PIIPolicies.Load([]piipolicy.Entry{{OrgID: "o1"}})
		}, want: func() map[string]string {
			m := all("not_configured", license.CatalogCodeMode)
			m[license.CatalogPIIMasking] = ""
			return m
		}()},
		{name: "community masking not configured", lic: community, modify: unconfigured, want: all("not_configured", license.CatalogPIIMasking, license.CatalogCodeMode)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := fullHandler(t, tt.lic)
			if tt.modify != nil {
				tt.modify(h)
			}
			role := tt.role
			if role == "" {
				role = auth.RoleSystemAdmin
			}
			included, states := getCatalog(t, h, role)
			want := map[string]string{}
			for id, in := range included {
				want[id] = "active"
				if !in {
					want[id] = "not_included"
				}
			}
			want[license.CatalogBudgetAlerts] = stateOfBudgetAlerts(included)
			maps.Copy(want, tt.want)
			compareStates(t, states, want)
		})
	}
}

// startupWired are the features that keep running after the license stops
// including them.
var startupWired = []string{
	license.FeatureSSOOIDC, license.FeatureAuditLogs, license.FeatureOTelTracing,
	license.FeatureMultiInstance,
}

// signedLicense returns a license for a key with the given plan and features.
// The caller has installed the test public key.
func signedLicense(t *testing.T, priv ed25519.PrivateKey, plan string, features []string) license.License {
	t.Helper()
	claims := licensetest.NewEnterpriseClaims(features)
	claims.Plan = plan
	lic := license.Verify(licensetest.SignTestJWT(t, priv, claims), false)
	if lic.Edition() != license.EditionEnterprise {
		t.Fatalf("edition = %q, want enterprise", lic.Edition())
	}
	return lic
}

// TestGetLicense_CatalogLicenseChanges covers a Pro license and a license that
// is replaced while the process runs. It does not run in parallel: it swaps the
// embedded public key.
func TestGetLicense_CatalogLicenseChanges(t *testing.T) {
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	pro := signedLicense(t, priv, "pro", proFeatures)
	enterprise := signedLicense(t, priv, "enterprise", license.AllFeatures())

	proWant := func(included map[string]bool, enterpriseState func(id string) string) map[string]string {
		want := map[string]string{}
		for _, e := range license.Catalog() {
			want[e.ID] = "active"
			if e.Plan == license.PlanEnterprise {
				if included[e.ID] {
					t.Errorf("%s included with a Pro license", e.ID)
				}
				want[e.ID] = enterpriseState(e.ID)
			}
		}
		want[license.CatalogBudgetAlerts] = ""
		return want
	}
	notIncluded := func(string) string { return "not_included" }
	stops := func(id string) string {
		if slices.Contains(startupWired, id) {
			return "stops_on_restart"
		}
		return "not_included"
	}

	t.Run("enterprise replaced by pro", func(t *testing.T) {
		h := fullHandler(t, enterprise)
		included, states := getCatalog(t, h, auth.RoleSystemAdmin)
		for _, id := range startupWired {
			if !included[id] || states[id] != "active" {
				t.Errorf("before: %s included %v state %q", id, included[id], states[id])
			}
		}

		h.License.Store(pro)
		included, states = getCatalog(t, h, auth.RoleSystemAdmin)
		compareStates(t, states, proWant(included, stops))

		for _, role := range []string{auth.RoleOrgAdmin, auth.RoleMember} {
			_, states := getCatalog(t, h, role)
			for _, id := range startupWired {
				if states[id] != "not_included" {
					t.Errorf("%s: %s state = %q, want not_included", role, id, states[id])
				}
			}
		}
	})

	t.Run("unreachable redis is not claimed to keep running", func(t *testing.T) {
		h := fullHandler(t, pro)
		h.RedisStatus = admin.RedisStatusUnreachable
		_, states := getCatalog(t, h, auth.RoleSystemAdmin)
		if got := states[license.FeatureMultiInstance]; got != "not_included" {
			t.Errorf("state = %q, want not_included", got)
		}
	})

	t.Run("pro with nothing wired, then enterprise", func(t *testing.T) {
		h := fullHandler(t, pro)
		h.AuditLogger, h.SSOProvider, h.OTelActive = nil, nil, false
		h.RedisStatus = admin.RedisStatusUnlicensed
		h.SkippedAtStartup = []string{license.FeatureSSOOIDC, license.FeatureAuditLogs, license.FeatureOTelTracing}
		included, states := getCatalog(t, h, auth.RoleSystemAdmin)
		compareStates(t, states, proWant(included, notIncluded))

		h.License.Store(enterprise)
		included, states = getCatalog(t, h, auth.RoleSystemAdmin)
		for _, id := range startupWired {
			if !included[id] || states[id] != "restart_required" {
				t.Errorf("after: %s included %v state %q", id, included[id], states[id])
			}
		}
	})
}

func TestGetLicense_CatalogFallbackTarget(t *testing.T) {
	t.Parallel()

	model := func(name, fallback string, aliases ...string) config.ModelConfig {
		return config.ModelConfig{Name: name, Provider: "openai", BaseURL: "http://127.0.0.1:1", Fallback: fallback, Aliases: aliases}
	}
	tests := []struct {
		name       string
		models     []config.ModelConfig
		deactivate string
		want       string
	}{
		{name: "target", models: []config.ModelConfig{model("a", "b"), model("b", "")}, want: "active"},
		{name: "target by alias", models: []config.ModelConfig{model("a", "second"), model("b", "", "second")}, want: "active"},
		{name: "target deactivated", models: []config.ModelConfig{model("a", "b"), model("b", "")}, deactivate: "b", want: "not_configured"},
		{name: "source deactivated", models: []config.ModelConfig{model("a", "b"), model("b", "")}, deactivate: "a", want: "not_configured"},
		{name: "unknown target", models: []config.ModelConfig{model("a", "gone")}, want: "not_configured"},
		{name: "itself", models: []config.ModelConfig{model("a", "a")}, want: "not_configured"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			registry, err := proxy.NewRegistry(tt.models)
			if err != nil {
				t.Fatalf("NewRegistry: %v", err)
			}
			if tt.deactivate != "" {
				registry.RemoveModel(tt.deactivate)
			}
			h := fullHandler(t, license.Verify("", true))
			h.Registry = registry
			_, states := getCatalog(t, h, auth.RoleSystemAdmin)
			if got := states[license.FeatureFallbackChains]; got != tt.want {
				t.Errorf("state = %q, want %q", got, tt.want)
			}
		})
	}
}

// openCatalogDB opens an empty migrated database for the instance id lookup.
func openCatalogDB(t *testing.T) *db.DB {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver:          "sqlite",
		DSN:             "file:" + url.QueryEscape(t.Name()) + "?mode=memory&cache=private",
		MaxOpenConns:    1,
		MaxIdleConns:    1,
		ConnMaxLifetime: time.Minute,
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
