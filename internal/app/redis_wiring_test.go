package app

import (
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	"github.com/voidmind-io/voidllm/internal/redistest"
)

// newWiringApp runs the real startup path against a temporary SQLite database
// and the given Redis URL.
func newWiringApp(t *testing.T, redisURL, licenseKey string) *Application {
	t.Helper()
	dir := t.TempDir()
	yaml := `
server:
  proxy:
    port: 0
settings:
  license: "` + licenseKey + `"
  admin_key: ` + strings.Repeat("a", 32) + `
  encryption_key: ` + "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" + `
database:
  driver: sqlite
  dsn: ` + filepath.Join(dir, "v.db") + `
redis:
  enabled: true
  url: ` + redisURL + `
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
	return a
}

// wiringScenarioEnv selects the scenario the child process runs. New registers
// process-wide Prometheus collectors, so it can run once per process; each
// scenario therefore runs in its own child process.
const wiringScenarioEnv = "VOIDLLM_TEST_REDIS_WIRING"

func TestNew_RedisWiring(t *testing.T) {
	for _, scenario := range []string{
		"community", "pro", "invalid_url", "legacy_sso", "legacy_audit", "multi_instance", "unreachable",
	} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel() // each child has its own process, database and Redis
			cmd := exec.Command(os.Args[0], "-test.run=^TestNewRedisWiringChild$", "-test.v")
			cmd.Env = append(os.Environ(), wiringScenarioEnv+"="+scenario)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("scenario failed: %v\n%s", err, out)
			}
		})
	}
}

// TestNewRedisWiringChild runs one scenario of TestNew_RedisWiring through the
// real startup path with a signed test license. It does nothing unless started
// by the parent test.
func TestNewRedisWiringChild(t *testing.T) {
	scenario := os.Getenv(wiringScenarioEnv)
	if scenario == "" {
		t.Skip("runs only as a child of TestNew_RedisWiring")
	}
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	sign := func(features ...string) string {
		return licensetest.SignTestJWT(t, priv, licensetest.NewEnterpriseClaims(features))
	}

	mr := miniredis.RunT(t)
	url := "redis://" + mr.Addr() + "/0"

	var (
		key        string
		wantStatus string
		wantRedis  bool
	)
	switch scenario {
	case "community":
		wantStatus = admin.RedisStatusUnlicensed
	case "pro":
		key = sign(license.FeatureCostReports, license.FeatureMultiOrg)
		wantStatus = admin.RedisStatusUnlicensed
	case "invalid_url":
		url = "not a url"
		wantStatus = admin.RedisStatusConfigError
	case "legacy_sso":
		key, wantStatus, wantRedis = sign(license.FeatureSSOOIDC), admin.RedisStatusActive, true
	case "legacy_audit":
		key, wantStatus, wantRedis = sign(license.FeatureAuditLogs), admin.RedisStatusActive, true
	case "multi_instance":
		key, wantStatus, wantRedis = sign(license.FeatureMultiInstance), admin.RedisStatusActive, true
	case "unreachable":
		key, wantStatus = sign(license.FeatureMultiInstance), admin.RedisStatusUnreachable
		down := redistest.RunT(t)
		down.Close()
		url = down.URL()
	default:
		t.Fatalf("unknown scenario %q", scenario)
	}

	a := newWiringApp(t, url, key)

	if got := a.adminHandler.RedisStatus; got != wantStatus {
		t.Errorf("status = %q, want %q", got, wantStatus)
	}
	if (a.redisClient != nil) != wantRedis {
		t.Errorf("redisClient set = %v, want %v", a.redisClient != nil, wantRedis)
	}
	if _, ok := a.rateLimiter.(*ratelimit.RedisChecker); ok != wantRedis {
		t.Errorf("rate limiter is Redis-backed = %v, want %v", ok, wantRedis)
	}
	_, memBudget := a.budgetCounter.(*ratelimit.MemoryBudgetCounter)
	switch scenario {
	case "unreachable":
		if a.redisBudget == nil {
			t.Errorf("budgets should use Redis once it is reachable")
		}
	default:
		if memBudget == wantRedis {
			t.Errorf("budget counter = %T, in-memory = %v, want %v", a.budgetCounter, memBudget, !wantRedis)
		}
	}
	if !wantRedis && scenario != "unreachable" && a.redisConn != nil {
		t.Errorf("redis connection created although Redis is not used")
	}
	if !wantRedis && scenario != "unreachable" && mr.TotalConnectionCount() != 0 {
		t.Errorf("redis dialed %d times, want 0", mr.TotalConnectionCount())
	}
}
