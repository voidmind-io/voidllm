// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/health"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

const (
	remoteNERToken = "tok-app-0123456789abcdefghijklmnopqr"
	remoteNERName  = "Frieda Quast"
)

// countingUpstream records every request body it receives.
type countingUpstream struct {
	mu     sync.Mutex
	bodies []string
}

func (u *countingUpstream) all() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.bodies...)
}

type remoteNERApp struct {
	a      *Application
	up     *countingUpstream
	fake   *nertest.Service
	holder *license.Holder
	key    string
}

// newRemoteNERApp wires a proxy with one PII filtered model to a sidecar
// helper the way New does.
func newRemoteNERApp(t *testing.T, lic license.License, setup func(*nertest.Service)) *remoteNERApp {
	t.Helper()
	up := &countingUpstream{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		up.mu.Lock()
		up.bodies = append(up.bodies, string(b))
		up.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[]}`))
	}))
	t.Cleanup(srv.Close)

	fake := nertest.NewService(t, remoteNERToken)
	fake.SetNames(remoteNERName)
	if setup != nil {
		setup(fake)
	}
	socket := fake.StartUnix(t)

	yes := true
	cfg := config.PIIConfig{
		Enabled: &yes,
		Action:  "pseudonymize",
		NER: config.PIINERConfig{
			Enabled: true, Mode: config.NERModeSidecar, Socket: socket, Token: remoteNERToken,
			ModelSHA256: nertest.ServiceSHA, Labels: []string{"PERSON"}, MinScore: 0.5,
			Timeout: 2 * time.Second, CommonWordMinScore: 0.9,
			Cache: config.PIINERCacheConfig{Enabled: &yes, TTL: time.Minute, MaxEntries: 100},
		},
	}
	silent := slog.New(slog.NewTextHandler(io.Discard, nil))
	encKey := bytes.Repeat([]byte{7}, 32)
	engine, err := buildPIIEngine(encKey, cfg, silent)
	if err != nil {
		t.Fatalf("buildPIIEngine: %v", err)
	}
	t.Cleanup(engine.Close)
	holder := license.NewHolder(lic)
	svc, err := startRemotePIINER(context.Background(), encKey, cfg, holder, "inst-app", engine, silent, func(o *ner.RemoteOptions) {
		o.ProbeInterval, o.ProbeTimeout = 20*time.Millisecond, 500*time.Millisecond
		o.BackoffMin, o.BackoffMax = 5*time.Millisecond, 20*time.Millisecond
	})
	if err != nil {
		t.Fatalf("startRemotePIINER: %v", err)
	}
	t.Cleanup(func() { stopPIINER(svc, silent) })

	reg, err := proxy.NewRegistry([]config.ModelConfig{{
		Name: "test-model", Provider: "vllm", BaseURL: srv.URL, APIKey: "k", PIIFilter: &yes,
	}, {
		Name: "plain-model", Provider: "vllm", BaseURL: srv.URL, APIKey: "k", PIIFilter: new(bool),
	}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	a := newTunnelTestApp(t, srv.URL, 0, 0, config.ProxyConfig{})
	h := proxy.NewProxyHandler(reg, silent)
	h.PIIEngine = engine
	h.PIIPolicies = proxy.NewPIIPolicyCache(globalPIIPolicy(cfg))
	h.License = holder
	a.proxyHandler = h
	a.nerService = svc
	a.setupRoutes()
	key := issueTunnelTestKey(t, a, auth.KeyInfo{ID: "key-ner", OrgID: "org-1", Role: "member"})
	return &remoteNERApp{a: a, up: up, fake: fake, holder: holder, key: key}
}

// send posts a chat completion with a name and returns status and error code.
func (e *remoteNERApp) send(t *testing.T) (int, string) {
	t.Helper()
	status, _, body := previewRequest(t, e.a.proxyApp, "/v1/chat/completions", e.key,
		`{"model":"test-model","messages":[{"role":"user","content":"Ich bin `+remoteNERName+`."}]}`)
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if strings.Contains(env.Error.Message, "sock") || strings.Contains(env.Error.Message, "http") {
		t.Errorf("error message names a target: %q", env.Error.Message)
	}
	return status, env.Error.Code
}

// refused checks that the request fails with code and nothing reached the
// upstream.
func (e *remoteNERApp) refused(t *testing.T, code string) {
	t.Helper()
	before := len(e.up.all())
	status, got := e.send(t)
	if status != http.StatusServiceUnavailable || got != code {
		t.Errorf("status = %d code = %q, want 503 %q", status, got, code)
	}
	if after := len(e.up.all()); after != before {
		t.Errorf("a refused request reached the upstream")
	}
}

// forwarded checks that the request is served without the name.
func (e *remoteNERApp) forwarded(t *testing.T) {
	t.Helper()
	before := len(e.up.all())
	if status, code := e.send(t); status != http.StatusOK {
		t.Fatalf("status = %d code = %q", status, code)
	}
	bodies := e.up.all()
	if len(bodies) != before+1 || strings.Contains(bodies[len(bodies)-1], "Frieda") {
		t.Errorf("upstream bodies = %v", bodies)
	}
}

// licenseMissing reports whether only a license keeps the detector from being
// used.
func (e *remoteNERApp) licenseMissing() bool {
	_, missing, _ := e.a.nerService.Status()
	return missing != ""
}

func (e *remoteNERApp) waitState(t *testing.T, state ner.State) {
	t.Helper()
	e.waitFor(t, string(state), func() bool { return e.a.nerService.State() == state })
}

func (e *remoteNERApp) waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(4 * time.Second)
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		case <-tick.C:
		}
	}
}

// TestRemoteNER_LicenseMatrix is not parallel: it replaces the public key of
// the license package.
func TestRemoteNER_LicenseMatrix(t *testing.T) {
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	signed := func(plan string, features ...string) license.License {
		claims := licensetest.NewEnterpriseClaims(features)
		claims.Plan = plan
		lic, err := license.ValidateKey(licensetest.SignTestJWT(t, priv, claims))
		if err != nil {
			t.Fatalf("ValidateKey: %v", err)
		}
		return lic
	}
	community := license.Verify("", false)
	pro := signed("pro", license.FeaturePIIGovernance, license.FeatureCostReports)
	enterprise := signed("enterprise", license.FeatureSSOOIDC)
	named := signed("enterprise", license.FeaturePIINERService)

	for name, tt := range map[string]struct {
		lic      license.License
		entitled bool
	}{
		"none": {community, false}, "pro": {pro, false},
		"enterprise": {enterprise, true}, "feature": {named, true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newRemoteNERApp(t, tt.lic, nil)
			if tt.entitled {
				e.waitState(t, ner.StateReady)
				e.forwarded(t)
				return
			}
			e.waitFor(t, "helper ready", e.licenseMissing)
			e.refused(t, "pii_detector_license_required")
			if len(e.fake.Texts()) != 0 {
				t.Errorf("texts reached the helper: %v", e.fake.Texts())
			}
		})
	}

	t.Run("activation and expiry while running, warm cache", func(t *testing.T) {
		e := newRemoteNERApp(t, community, nil)
		e.waitFor(t, "helper ready", e.licenseMissing)
		e.refused(t, "pii_detector_license_required")

		e.holder.Store(enterprise)
		e.forwarded(t)
		e.forwarded(t) // served from the cache

		if !license.CheckExpiry(context.Background(), e.holder, license.ExpiryWatcherConfig{
			Now: func() time.Time { return time.Now().Add(100 * 365 * 24 * time.Hour) },
			Log: slog.New(slog.DiscardHandler),
		}) {
			t.Fatal("the license did not expire")
		}
		e.refused(t, "pii_detector_license_required")

		e.holder.Store(pro)
		e.refused(t, "pii_detector_license_required")
		e.holder.Store(enterprise)
		e.forwarded(t)

		e.fake.Stop()
		e.waitState(t, ner.StateUnavailable)
		e.refused(t, "pii_detector_unavailable")
	})

	for name, tt := range map[string]struct {
		setup func(*nertest.Service)
		state ner.State
		code  string
	}{
		"helper unlicensed": {func(f *nertest.Service) { f.SetMode(nertest.ServiceUnlicensed) },
			ner.StateHelperLicenseRequired, "pii_detector_license_required"},
		"helper loading": {func(f *nertest.Service) { f.SetMode(nertest.ServiceLoading) },
			ner.StateUnavailable, "pii_detector_unavailable"},
		"wrong model": {func(f *nertest.Service) { f.SetSHA(strings.Repeat("00", 32)) },
			ner.StateUnavailable, "pii_detector_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newRemoteNERApp(t, enterprise, tt.setup)
			e.waitState(t, tt.state)
			e.refused(t, tt.code)
		})
	}

	t.Run("readiness", func(t *testing.T) {
		database, err := db.Open(context.Background(), config.DatabaseConfig{
			Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "r.db"), MaxOpenConns: 1, MaxIdleConns: 1,
		})
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(func() {
			if err := database.Close(); err != nil {
				t.Errorf("close: %v", err)
			}
		})
		// Every state of the helper, with and without the license of VoidLLM.
		for _, tt := range []struct {
			name   string
			setup  func(*nertest.Service)
			reason string
			// status, detector and detail of the licensed instance, and of the
			// unlicensed one.
			licensed, unlicensed readyzAnswer
		}{
			{"ready", func(*nertest.Service) {}, "",
				readyzAnswer{200, "ok", ""}, readyzAnswer{200, "license_required", ""}},
			{"helper unlicensed", func(f *nertest.Service) { f.SetMode(nertest.ServiceUnlicensed) }, "helper_license_required",
				readyzAnswer{200, "helper_license_required", ""}, readyzAnswer{200, "license_required", ""}},
			{"loading", func(f *nertest.Service) { f.SetMode(nertest.ServiceLoading) }, "loading",
				readyzAnswer{503, "down", "loading"}, readyzAnswer{503, "down", "loading"}},
			{"unreachable", nil, "unreachable",
				readyzAnswer{503, "down", "unreachable"}, readyzAnswer{503, "down", "unreachable"}},
			{"wrong token", func(f *nertest.Service) { f.SetToken("another-token-0123456789abcdefghijkl") }, "unauthorized",
				readyzAnswer{503, "down", "unauthorized"}, readyzAnswer{503, "down", "unauthorized"}},
			{"wrong model", func(f *nertest.Service) { f.SetSHA(strings.Repeat("00", 32)) }, "wrong_model",
				readyzAnswer{503, "down", "wrong_model"}, readyzAnswer{503, "down", "wrong_model"}},
			{"no common label", func(f *nertest.Service) { f.SetLabels("ADDRESS") }, "unsupported_labels",
				readyzAnswer{503, "down", "unsupported_labels"}, readyzAnswer{503, "down", "unsupported_labels"}},
			{"invalid response", func(f *nertest.Service) { f.SetMode(nertest.ServiceGarbled) }, "invalid_response",
				readyzAnswer{503, "down", "invalid_response"}, readyzAnswer{503, "down", "invalid_response"}},
		} {
			t.Run(tt.name, func(t *testing.T) {
				e := newRemoteNERApp(t, enterprise, tt.setup)
				if tt.reason == "unreachable" {
					e.waitState(t, ner.StateReady)
					e.fake.Stop()
				}
				app := fiber.New()
				app.Get("/readyz", health.Readiness(database, nil, e.a.readinessOptions()...))
				// The wrong model, token and labels are only noticed once a
				// probe ran; before that the reason is "loading".
				e.waitFor(t, tt.name, func() bool {
					if tt.reason == "" {
						return e.a.nerService.State() == ner.StateReady
					}
					_, _, why := e.a.nerService.Status()
					return why == tt.reason && (tt.reason != "loading" || e.fake.Requests() > 0)
				})
				check := func(want readyzAnswer) {
					t.Helper()
					status, _, body := previewRequestGet(t, app, "/readyz")
					var b map[string]string
					if err := json.Unmarshal([]byte(body), &b); err != nil {
						t.Fatalf("decode %s: %v", body, err)
					}
					if got := (readyzAnswer{status, b["pii_detector"], b["pii_detector_reason"]}); got != want {
						t.Errorf("readyz = %+v, want %+v", got, want)
					}
				}
				check(tt.licensed)
				if tt.licensed.status != http.StatusOK || tt.licensed.detector != "ok" {
					before := len(e.up.all())
					if status, _ := e.send(t); status != http.StatusServiceUnavailable || len(e.up.all()) != before {
						t.Errorf("a request was served in state %q: %d", tt.name, status)
					}
				}
				e.holder.Store(community)
				check(tt.unlicensed)
				e.refused(t, "pii_detector_license_required")
			})
		}
	})
}

// readyzAnswer is what /readyz says about model detection.
type readyzAnswer struct {
	status           int
	detector, reason string
}

func previewRequestGet(t *testing.T, app *fiber.App, path string) (int, http.Header, string) {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest(http.MethodGet, path, nil), tunnelTestTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

func TestStartRemotePIINER_SocketDirectoryAndModelHashAreLogged(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		mode os.FileMode
		warn bool
	}{"private": {0o700, false}, "shared": {0o770, true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "s")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			// Chmod is not narrowed by the umask.
			if err := os.Chmod(dir, tt.mode); err != nil {
				t.Fatal(err)
			}
			yes := true
			cfg := config.PIIConfig{Enabled: &yes, NER: config.PIINERConfig{
				Enabled: true, Mode: config.NERModeSidecar, Socket: filepath.Join(dir, "n.sock"),
				Token: remoteNERToken, ModelSHA256: nertest.ServiceSHA, Labels: []string{"PERSON"}, MinScore: 0.5,
			}}
			encKey := bytes.Repeat([]byte{7}, 32)
			engine, err := buildPIIEngine(encKey, cfg, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatalf("buildPIIEngine: %v", err)
			}
			t.Cleanup(engine.Close)
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
			// The probe has its own silent logger below the start-up lines, so
			// the buffer is read only after the service stopped.
			svc, err := startRemotePIINER(context.Background(), encKey, cfg, license.NewHolder(license.Verify("", false)),
				"", engine, log)
			if err != nil {
				t.Fatalf("startRemotePIINER: %v", err)
			}
			stopPIINER(svc, slog.New(slog.DiscardHandler))
			out := logs.String()
			if got := strings.Contains(out, "writable by other users"); got != tt.warn {
				t.Errorf("warned = %v: %s", got, out)
			}
			if !strings.Contains(out, "model_sha256="+nertest.ServiceSHA) {
				t.Errorf("startup log names no model hash: %s", out)
			}
		})
	}
}

func TestStartRemotePIINER_UnreachableHelperStarts(t *testing.T) {
	t.Parallel()
	cfg := config.PIIConfig{NER: config.PIINERConfig{
		Enabled: true, Mode: config.NERModeRemote, URL: "https://127.0.0.1:1", Token: remoteNERToken,
		Model: "distilbert-multilingual-ner-int8", Labels: []string{"PERSON"}, MinScore: 0.5,
	}}
	silent := slog.New(slog.DiscardHandler)
	yes := true
	cfg.Enabled = &yes
	encKey := bytes.Repeat([]byte{7}, 32)
	engine, err := buildPIIEngine(encKey, cfg, silent)
	if err != nil {
		t.Fatalf("buildPIIEngine: %v", err)
	}
	t.Cleanup(engine.Close)
	svc, err := startRemotePIINER(context.Background(), encKey, cfg, license.NewHolder(license.Verify("", false)), "", engine, silent)
	if err != nil {
		t.Fatalf("startRemotePIINER: %v", err)
	}
	stopPIINER(svc, silent)
}

// Config validation does not read the CA file, so the start of the server has
// to fail on an unusable one.
func TestStartRemotePIINER_UnusableCAFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	junk := filepath.Join(dir, "junk.pem")
	if err := os.WriteFile(junk, []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"missing":        filepath.Join(dir, "none.pem"),
		"no certificate": junk,
		"a directory":    dir,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			yes := true
			cfg := config.PIIConfig{Enabled: &yes, NER: config.PIINERConfig{
				Enabled: true, Mode: config.NERModeRemote, URL: "https://127.0.0.1:1", CAFile: path,
				Token: remoteNERToken, ModelSHA256: nertest.ServiceSHA, Labels: []string{"PERSON"}, MinScore: 0.5,
			}}
			silent := slog.New(slog.DiscardHandler)
			encKey := bytes.Repeat([]byte{7}, 32)
			engine, err := buildPIIEngine(encKey, cfg, silent)
			if err != nil {
				t.Fatalf("buildPIIEngine: %v", err)
			}
			t.Cleanup(engine.Close)
			svc, err := startRemotePIINER(context.Background(), encKey, cfg,
				license.NewHolder(license.Verify("", false)), "", engine, silent)
			if err == nil {
				stopPIINER(svc, silent)
				t.Fatal("started with an unusable ca file")
			}
			if !strings.Contains(err.Error(), "settings.pii.ner.ca_file") {
				t.Errorf("error does not name the setting: %v", err)
			}
		})
	}
}

// Only the outage of a central helper keeps the instance ready. Requests that
// need detection are refused all the same, the others are served.
// Not parallel: it replaces the public key of the license package.
func TestRemoteNER_OutageByMode(t *testing.T) {
	database, err := db.Open(context.Background(), config.DatabaseConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "r.db")})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	enterprise, err := license.ValidateKey(licensetest.SignTestJWT(t, priv,
		licensetest.NewEnterpriseClaims([]string{license.FeaturePIINERService})))
	if err != nil {
		t.Fatalf("ValidateKey: %v", err)
	}
	for mode, want := range map[string]int{
		config.NERModeManaged: http.StatusServiceUnavailable,
		config.NERModeSidecar: http.StatusServiceUnavailable,
		config.NERModeRemote:  http.StatusOK,
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			e := newRemoteNERApp(t, enterprise, nil)
			e.a.cfg.Settings.PII.NER.Mode = mode
			e.waitState(t, ner.StateReady)
			app := fiber.New()
			app.Get("/readyz", health.Readiness(database, nil, e.a.readinessOptions()...))
			if mode == config.NERModeRemote {
				// Down and ready again: the instance stays ready throughout.
				readyz := func(detector string) {
					t.Helper()
					status, _, body := previewRequestGet(t, app, "/readyz")
					if status != http.StatusOK || !strings.Contains(body, `"pii_detector":"`+detector+`"`) {
						t.Errorf("readyz = %d %s, want 200 %s", status, body, detector)
					}
				}
				e.fake.SetMode(nertest.ServiceLoading)
				e.waitFor(t, "loading", func() bool {
					_, _, why := e.a.nerService.Status()
					return why == "loading"
				})
				readyz("down")
				e.refused(t, "pii_detector_unavailable")
				e.fake.SetMode(nertest.ServiceReady)
				e.waitState(t, ner.StateReady)
				readyz("ok")
				e.forwarded(t)
			}
			e.fake.Stop()
			e.waitFor(t, "unreachable", func() bool {
				_, _, why := e.a.nerService.Status()
				return why == "unreachable"
			})
			status, _, body := previewRequestGet(t, app, "/readyz")
			var b map[string]string
			if err := json.Unmarshal([]byte(body), &b); err != nil {
				t.Fatalf("decode %s: %v", body, err)
			}
			if status != want || b["pii_detector"] != "down" || b["pii_detector_reason"] != "unreachable" {
				t.Errorf("readyz = %d %s, want %d", status, body, want)
			}

			e.refused(t, "pii_detector_unavailable")
			before := len(e.up.all())
			status, _, body = previewRequest(t, e.a.proxyApp, "/v1/chat/completions", e.key,
				`{"model":"plain-model","messages":[{"role":"user","content":"Hallo"}]}`)
			if status != http.StatusOK || len(e.up.all()) != before+1 {
				t.Errorf("a request without the filter: %d %s", status, body)
			}
		})
	}
}
