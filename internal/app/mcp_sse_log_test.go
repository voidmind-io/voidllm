package app

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

const sseLogScenarioEnv = "VOIDLLM_TEST_MCP_SSE_LOG"

// TestNew_SSEDeactivationLogsOrigin runs the startup path in a child process,
// because New registers process-wide Prometheus collectors.
func TestNew_SSEDeactivationLogsOrigin(t *testing.T) {
	t.Parallel()

	cmd := exec.Command(os.Args[0], "-test.run=^TestNewSSEDeactivationChild$", "-test.v")
	cmd.Env = append(os.Environ(), sseLogScenarioEnv+"=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("scenario failed: %v\n%s", err, out)
	}
}

// TestNewSSEDeactivationChild is the body of the scenario above.
func TestNewSSEDeactivationChild(t *testing.T) {
	if os.Getenv(sseLogScenarioEnv) == "" {
		t.Skip("run by TestNew_SSEDeactivationLogsOrigin")
	}
	sse := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(sse.Close)
	url := strings.Replace(sse.URL, "://", "://zzsecret:zzsecret@", 1) + "/zzsecret?k=zzsecret"
	dir := t.TempDir()
	path := filepath.Join(dir, "voidllm.yaml")
	yaml := `
server:
  proxy:
    port: 0
settings:
  admin_key: ` + strings.Repeat("a", 32) + `
  encryption_key: MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=
  mcp:
    allow_private_urls: true
database:
  driver: sqlite
  dsn: ` + filepath.Join(dir, "v.db") + `
mcp_servers:
  - name: old
    alias: old
    url: "` + url + `"
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	var logs bytes.Buffer
	a, err := New(cfg, slog.New(slog.NewTextHandler(&logs, nil)), false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { a.cleanup(t.Context()) })

	out := logs.String()
	if !strings.Contains(out, "deprecated SSE transport") || !strings.Contains(out, "url="+sse.URL+"\n") {
		t.Errorf("log lacks the deactivation line with the origin: %s", out)
	}
	if strings.Contains(out, "zzsecret") {
		t.Errorf("log contains a part of the URL: %s", out)
	}
}
