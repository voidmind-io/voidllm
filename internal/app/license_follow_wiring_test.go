package app

import (
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/golang-jwt/jwt/v5"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
)

// followScenarioEnv selects the scenario the child process of
// TestNew_LicenseFollowUps runs; New can run once per process.
const followScenarioEnv = "VOIDLLM_TEST_LICENSE_FOLLOW"

// TestNew_LicenseFollowUps checks, through the real startup path, what follows
// a license that changes while the process runs.
func TestNew_LicenseFollowUps(t *testing.T) {
	for _, scenario := range []string{"yaml_fallback", "unreachable_redis", "lapsed_trial", "paid_over_trial", "paid_after_ended_trial"} {
		t.Run(scenario, func(t *testing.T) {
			// Each scenario is a process of its own with its own database.
			t.Parallel()
			cmd := exec.Command(os.Args[0], "-test.run=^TestNewLicenseFollowChild$", "-test.v")
			cmd.Env = append(os.Environ(), followScenarioEnv+"="+scenario)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("scenario failed: %v\n%s", err, out)
			}
		})
	}
}

// TestNewLicenseFollowChild does nothing unless started by
// TestNew_LicenseFollowUps.
func TestNewLicenseFollowChild(t *testing.T) {
	scenario := os.Getenv(followScenarioEnv)
	if scenario == "" {
		t.Skip("runs only as a child of TestNew_LicenseFollowUps")
	}
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	validate := func(features ...string) (string, license.License) {
		key := licensetest.SignTestJWT(t, priv, licensetest.NewEnterpriseClaims(features))
		return key, license.Verify(key, false)
	}

	switch scenario {
	case "yaml_fallback":
		followYAMLFallback(t, validate)
	case "unreachable_redis":
		followUnreachableRedis(t, validate)
	case "lapsed_trial":
		claims := licensetest.NewEnterpriseClaims(nil)
		claims.Trial, claims.ID = true, "lapsed"
		claims.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Hour))
		// Redis stays unused: the trial has no features.
		a := newWiringApp(t, "redis://127.0.0.1:1/0", licensetest.SignTestJWT(t, priv, claims))
		used, err := license.HasEndedTrial(t.Context(), a.database)
		if err != nil || !used {
			t.Errorf("trial that ran out while stopped: recorded = %v, error = %v", used, err)
		}
	case "paid_over_trial", "paid_after_ended_trial":
		sign := func(id string, trial bool, issued, ends time.Duration) string {
			claims := licensetest.NewEnterpriseClaims(nil)
			claims.ID, claims.Trial = id, trial
			claims.IssuedAt = jwt.NewNumericDate(time.Now().Add(issued))
			claims.ExpiresAt = jwt.NewNumericDate(time.Now().Add(ends))
			return licensetest.SignTestJWT(t, priv, claims)
		}
		if scenario == "paid_over_trial" {
			followPaidReplacesTrial(t, sign("trial", true, -2*time.Hour, 24*time.Hour),
				sign("paid", false, -time.Hour, 24*time.Hour), false)
		} else {
			// The paid key is older than the trial, which has run out.
			followPaidReplacesTrial(t, sign("trial", true, -2*time.Hour, -time.Minute),
				sign("paid", false, -3*time.Hour, 24*time.Hour), true)
		}
	default:
		t.Fatalf("unknown scenario %q", scenario)
	}
}

// followPaidReplacesTrial starts with a trial stored in the database and a paid
// key in the configuration that has to take its place.
func followPaidReplacesTrial(t *testing.T, trial, paid string, ended bool) {
	path := filepath.Join(t.TempDir(), "voidllm.yaml")
	yaml := `
server:
  proxy:
    port: 0
settings:
  license: "` + paid + `"
  admin_key: ` + strings.Repeat("a", 32) + `
  encryption_key: MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=
database:
  driver: sqlite
  dsn: ` + filepath.Join(filepath.Dir(path), "v.db") + `
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// The database of an earlier run, on which the trial was activated.
	earlier, err := db.Open(t.Context(), cfg.Database)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	if err := db.RunMigrations(t.Context(), earlier.SQL(), earlier.Dialect(), log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := earlier.SetSetting(t.Context(), "license_jwt", trial); err != nil {
		t.Fatalf("store the trial: %v", err)
	}
	if err := earlier.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}

	a, err := New(cfg, log, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { a.cleanup(t.Context()) })

	stored, err := a.database.GetSetting(t.Context(), "license_jwt")
	if err != nil || stored != paid {
		t.Errorf("paid key stored = %v, error = %v", stored == paid, err)
	}
	if lic := a.licHolder.Load(); license.LicenseID(lic) != "paid" || license.IsTrial(lic) || a.rawLicenseKey != paid {
		t.Errorf("license in force = %q, want the paid one", license.LicenseID(lic))
	}
	// Start gives the holder its key when it starts the heartbeat.
	if err := a.licHolder.Activate(a.licHolder.Load(), a.rawLicenseKey, nil); err != nil {
		t.Fatalf("activate: %v", err)
	}
	if license.Sync(t.Context(), a.licHolder, license.SyncConfig{DB: a.database, Log: log}) {
		t.Error("a sync replaced the license")
	}
	if used, err := license.HasEndedTrial(t.Context(), a.database); err != nil || used != ended {
		t.Errorf("replaced trial recorded as ended = %v, error = %v", used, err)
	}
}

// followYAMLFallback starts without a license and a fallback in the YAML file,
// then activates and ends a license without reloading the registry.
func followYAMLFallback(t *testing.T, validate func(...string) (string, license.License)) {
	dir := t.TempDir()
	yaml := `
server:
  proxy:
    port: 0
settings:
  admin_key: ` + strings.Repeat("a", 32) + `
  encryption_key: MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=
  fallback_max_depth: 3
database:
  driver: sqlite
  dsn: ` + filepath.Join(dir, "v.db") + `
models:
  - name: primary
    provider: openai
    base_url: http://127.0.0.1:1
    fallback: backup
  - name: backup
    provider: openai
    base_url: http://127.0.0.1:1
`
	path := filepath.Join(dir, "voidllm.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { a.cleanup(t.Context()) })

	check := func(step string, want bool) {
		t.Helper()
		if _, ok := a.registry.FallbackFor("primary", map[string]bool{}); ok != want {
			t.Errorf("%s: fallback found = %v, want %v", step, ok, want)
		}
	}
	check("no license", false)

	_, lic := validate(license.FeatureFallbackChains)
	a.licHolder.Store(lic)
	check("license activated", true)

	// Past its expiry, before the hourly watcher has replaced it.
	licensetest.Expire(t, lic, time.Now().Add(-time.Second))
	check("license expired", false)

	// A single model written back, as the admin API does on an edit.
	m, ok := a.registry.Entry("primary")
	if !ok {
		t.Fatal("primary is not registered")
	}
	a.registry.ReplaceModel("primary", m)
	check("model written after the license ended", false)

	_, renewed := validate(license.FeatureFallbackChains)
	a.licHolder.Store(renewed)
	check("license renewed", true)
}

// followUnreachableRedis starts licensed with Redis not answering the startup
// ping, then ends and renews the license. Snapshot reads Redis directly, so nothing has to
// be waited for.
func followUnreachableRedis(t *testing.T, validate func(...string) (string, license.License)) {
	mr := miniredis.RunT(t)
	var (
		pinged   atomic.Bool
		commands atomic.Int64
	)
	// Only the first ping fails: that leaves the status unreachable without
	// the retries of a closed port and without a degraded budget counter.
	mr.Server().SetPreHook(func(peer *server.Peer, cmd string, _ ...string) bool {
		if strings.EqualFold(cmd, "PING") && pinged.CompareAndSwap(false, true) {
			peer.WriteError("ERR down")
			return true
		}
		if strings.EqualFold(cmd, "EVALSHA") || strings.EqualFold(cmd, "EVAL") {
			commands.Add(1)
		}
		return false
	})

	key, _ := validate(license.FeatureMultiInstance)
	_, renewed := validate(license.FeatureMultiInstance)
	a := newWiringApp(t, "redis://"+mr.Addr()+"/0", key)
	if got := a.adminHandler.RedisStatus; got != admin.RedisStatusUnreachable {
		t.Fatalf("redis status = %q, want unreachable", got)
	}
	if a.redisBudget == nil {
		t.Fatal("no shared budget counter")
	}
	if a.adminHandler.LicenseExpiry.StartupGated() {
		t.Error("an unreachable Redis needs no restart to be taken away")
	}

	reads := func() int64 {
		before := commands.Load()
		if _, err := a.redisBudget.Snapshot(t.Context(), []string{ratelimit.OrgScope("o")}); err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		return commands.Load() - before
	}
	if reads() == 0 {
		t.Fatal("the counter does not use redis once it is reachable")
	}
	licensetest.Expire(t, a.licHolder.Load(), time.Now().Add(-time.Second))
	if n := reads(); n != 0 {
		t.Errorf("the counter ran %d redis commands after the license ended, want 0", n)
	}
	a.licHolder.Store(renewed)
	if reads() == 0 {
		t.Error("the counter does not use redis again with a renewed license")
	}
}
