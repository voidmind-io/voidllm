package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// reloadScenarioEnv selects the scenario the child process runs. New registers
// process-wide Prometheus collectors, so each scenario runs in its own process.
const reloadScenarioEnv = "VOIDLLM_TEST_MODEL_RELOAD"

// A rename, deletion or deactivation made on one instance reaches a second
// instance on the same database: through Redis, or without it through the
// periodic reload. Both instances report which models are in their file.
func TestNew_ModelChangesReachSecondInstance(t *testing.T) {
	t.Parallel()

	for _, scenario := range []string{"redis", "periodic"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(os.Args[0], "-test.run=^TestModelReloadChild$", "-test.v")
			// Without the second the race detector waits at exit.
			cmd.Env = append(os.Environ(), reloadScenarioEnv+"="+scenario, "GORACE=atexit_sleep_ms=0")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("scenario failed: %v\n%s", err, out)
			}
		})
	}
}

// TestModelReloadChild runs one scenario of
// TestNew_ModelChangesReachSecondInstance and does nothing otherwise.
func TestModelReloadChild(t *testing.T) {
	scenario := os.Getenv(reloadScenarioEnv)
	if scenario == "" {
		t.Skip("runs only as a child of TestNew_ModelChangesReachSecondInstance")
	}

	licenseKey, redisYAML := "", ""
	var mr *miniredis.Miniredis
	if scenario == "redis" {
		pub, priv := licensetest.NewTestKeypair(t)
		licensetest.WithTestPublicKey(t, pub)
		licenseKey = licensetest.SignTestJWT(t, priv,
			licensetest.NewEnterpriseClaims([]string{license.FeatureMultiInstance}))
		mr = miniredis.RunT(t)
		redisYAML = "redis:\n  enabled: true\n  url: redis://" + mr.Addr() + "/0\n"
	}

	dir := t.TempDir()
	yaml := `
settings:
  license: "` + licenseKey + `"
  update_check: false
  encryption_key: MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=
cache:
  model_ttl: 20ms
models:
  - name: from-file
    provider: openai
    base_url: https://api.openai.com/v1
database:
  driver: sqlite
  dsn: ` + filepath.Join(dir, "v.db") + "\n" + redisYAML
	path := filepath.Join(dir, "voidllm.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	// Port 0 in the file means the default port, so a free one is picked here.
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	cfg.Server.Proxy.Port = free.Addr().(*net.TCPAddr).Port
	if err := free.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	start := func() *Application {
		a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), false)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() { a.cleanup(context.Background()) })
		return a
	}
	first := start()
	// The collectors of the first instance stay in the old registry.
	prometheus.DefaultRegisterer = prometheus.NewRegistry()
	second := start()

	// reloads counts the successful periodic reloads of the second instance.
	var reloads atomic.Int64
	if scenario == "periodic" {
		load := second.adminHandler.ReloadModels
		second.adminHandler.ReloadModels = func(ctx context.Context) error {
			err := load(ctx)
			if err == nil {
				reloads.Add(1)
			}
			return err
		}
		if err := second.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = second.proxyApp.Shutdown() })
	} else {
		channel := cfg.Redis.KeyPrefix + voidredis.ChannelModels
		waitFor(t, "both instances to subscribe", func() bool { return mr.PubSubNumSub(channel)[channel] == 2 })
	}

	raw, err := keygen.Generate(keygen.KeyTypeSession)
	if err != nil {
		t.Fatalf("keygen.Generate: %v", err)
	}
	first.keyCache.Set(keygen.Hash(raw, first.hmacSecret),
		auth.KeyInfo{ID: "reload-admin", KeyType: keygen.KeyTypeSession, Role: auth.RoleSystemAdmin})
	api := fiber.New()
	admin.RegisterRoutes(api, first.adminHandler, first.keyCache, first.hmacSecret, nil)
	call := func(method, url, body string) []byte {
		t.Helper()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+raw)
		resp, err := api.Test(req, fiber.TestConfig{Timeout: 0})
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("%s %s: read body: %v", method, url, err)
		}
		if resp.StatusCode >= 300 {
			t.Fatalf("%s %s: status = %d, body = %s", method, url, resp.StatusCode, out)
		}
		return out
	}
	has := func(name string) bool {
		_, ok := second.registry.Entry(name)
		return ok
	}
	// reaches waits until the change just made has reached the second instance.
	reaches := func(what string, done func() bool) {
		t.Helper()
		if scenario == "redis" {
			waitFor(t, what, done)
			return
		}
		// Of two reloads succeeding from now on, the second one started after
		// the change.
		seen := reloads.Load()
		waitFor(t, "two periodic reloads", func() bool { return reloads.Load() >= seen+2 })
		if !done() {
			t.Errorf("%s did not reach the second instance", what)
		}
	}
	urlOf := func(name string) string {
		m, err := first.database.GetModelByName(context.Background(), name)
		if err != nil {
			t.Fatalf("GetModelByName %s: %v", name, err)
		}
		return "/api/v1/models/" + m.ID
	}

	for _, name := range []string{"renamed", "deleted", "deactivated"} {
		call("POST", "/api/v1/models",
			`{"name":"`+name+`","provider":"openai","base_url":"https://api.openai.com/v1"}`)
		reaches("the new model "+name, func() bool { return has(name) })
	}

	var fromFile struct {
		InConfigFile bool `json:"in_config_file"`
	}
	if err := json.Unmarshal(call("GET", urlOf("from-file"), ""), &fromFile); err != nil {
		t.Fatalf("decode model: %v", err)
	}
	if !fromFile.InConfigFile {
		t.Error("in_config_file = false for a model of the file")
	}

	call("PATCH", urlOf("renamed"), `{"name":"new-name"}`)
	reaches("the rename", func() bool { return has("new-name") && !has("renamed") })
	call("DELETE", urlOf("deleted"), "")
	reaches("the deletion", func() bool { return !has("deleted") })
	call("PATCH", urlOf("deactivated")+"/deactivate", "")
	reaches("the deactivation", func() bool { return !has("deactivated") })
}
