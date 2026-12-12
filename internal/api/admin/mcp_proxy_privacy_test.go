package admin_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
)

// privacyLogBuffer is a goroutine-safe log sink.
type privacyLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *privacyLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *privacyLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestMCPProxy_TransportErrorOmitsUpstreamBytes makes the upstream answer with
// a malformed HTTP response that contains a marker; the Go transport error
// quotes those bytes, so neither the logs nor the client response may carry
// the marker.
func TestMCPProxy_TransportErrorOmitsUpstreamBytes(t *testing.T) {
	t.Parallel()

	const marker = "PRIVACY-MARKER-4c1e"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("response writer is not a Hijacker")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 "+marker+" x\r\n\r\n")
		_ = conn.Close()
	}))
	t.Cleanup(upstream.Close)

	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver:          "sqlite",
		DSN:             "file:TestMCPProxy_TransportErrorOmitsUpstreamBytes?mode=memory&cache=private",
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

	keyCache := cache.New[string, auth.KeyInfo]()
	mcpServer := mcp.NewServer("voidllm", "test")
	if err := mcp.RegisterVoidLLMTools(mcpServer, mcpTestDeps()); err != nil {
		t.Fatalf("register tools: %v", err)
	}
	logs := &privacyLogBuffer{}
	handler := &admin.Handler{
		Resolver:            noLookupResolver{},
		DB:                  database,
		HMACSecret:          testHMACSecret,
		EncryptionKey:       testEncryptionKey,
		KeyCache:            keyCache,
		License:             license.NewHolder(license.Verify("", true)),
		Log:                 slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		MCPServer:           mcpServer,
		MCPCallTimeout:      5 * time.Second,
		MCPAllowPrivateURLs: true,
	}
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)

	org := mustCreateTestOrg(t, database, "privacy-org")
	key := addMCPTestKey(t, keyCache, org.ID)
	s := createExternalMCPServer(t, database, "bad-upstream", upstream.URL)
	if err := database.SetOrgMCPAccess(ctx, org.ID, []string{s}); err != nil {
		t.Fatalf("SetOrgMCPAccess: %v", err)
	}

	resp := proxyPost(t, app, "bad-upstream", key, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	t.Cleanup(func() { _ = resp.Body.Close() })
	raw, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != fiber.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body %s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), marker) {
		t.Errorf("client response contains upstream marker: %s", raw)
	}
	if strings.Contains(logs.String(), marker) {
		t.Errorf("logs contain upstream marker: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "mcp proxy: transport error") {
		t.Errorf("expected the transport error log line, got: %s", logs.String())
	}
}
