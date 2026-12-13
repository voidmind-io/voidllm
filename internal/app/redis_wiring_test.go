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
	"github.com/voidmind-io/voidllm/internal/ratelimit"
)

// newWiringApp runs the real startup path against a temporary SQLite database
// and the given Redis URL.
func newWiringApp(t *testing.T, redisURL string, devMode bool) *Application {
	t.Helper()
	dir := t.TempDir()
	yaml := `
server:
  proxy:
    port: 0
settings:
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
	a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), devMode)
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
	for _, scenario := range []string{"unlicensed", "unreachable", "licensed"} {
		t.Run(scenario, func(t *testing.T) {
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
// real startup path. It does nothing unless started by the parent test.
func TestNewRedisWiringChild(t *testing.T) {
	scenario := os.Getenv(wiringScenarioEnv)
	if scenario == "" {
		t.Skip("runs only as a child of TestNew_RedisWiring")
	}
	mr := miniredis.RunT(t)
	addr := mr.Addr()

	switch scenario {
	case "unlicensed":
		a := newWiringApp(t, "redis://"+addr+"/0", false)
		if a.redisConn != nil || a.redisClient != nil || a.redisBudget != nil {
			t.Errorf("redis wired without a license")
		}
		if _, ok := a.budgetCounter.(*ratelimit.MemoryBudgetCounter); !ok {
			t.Errorf("budget counter = %T, want in-memory", a.budgetCounter)
		}
		if _, ok := a.rateLimiter.(*ratelimit.RedisChecker); ok {
			t.Errorf("rate limiter is Redis-backed without a license")
		}
		if a.adminHandler.RedisStatus != admin.RedisStatusUnlicensed {
			t.Errorf("status = %q, want unlicensed", a.adminHandler.RedisStatus)
		}
		if n := mr.TotalConnectionCount(); n != 0 {
			t.Errorf("redis dialed %d times, want 0", n)
		}
	case "unreachable":
		t.Setenv("VOIDLLM_ENTERPRISE_DEV", "1")
		mr.Close()
		a := newWiringApp(t, "redis://"+addr+"/0", true)
		if a.redisClient != nil {
			t.Errorf("redisClient set although Redis did not answer")
		}
		if _, ok := a.rateLimiter.(*ratelimit.RedisChecker); ok {
			t.Errorf("rate limiter is Redis-backed although Redis did not answer")
		}
		if a.adminHandler.RedisStatus != admin.RedisStatusUnreachable {
			t.Errorf("status = %q, want unreachable", a.adminHandler.RedisStatus)
		}
	case "licensed":
		t.Setenv("VOIDLLM_ENTERPRISE_DEV", "1")
		a := newWiringApp(t, "redis://"+addr+"/0", true)
		if a.redisClient == nil || a.redisBudget == nil {
			t.Errorf("redis not wired with an entitled license")
		}
		if _, ok := a.rateLimiter.(*ratelimit.RedisChecker); !ok {
			t.Errorf("rate limiter = %T, want Redis-backed", a.rateLimiter)
		}
		if a.adminHandler.RedisStatus != admin.RedisStatusActive {
			t.Errorf("status = %q, want active", a.adminHandler.RedisStatus)
		}
	default:
		t.Fatalf("unknown scenario %q", scenario)
	}
}
