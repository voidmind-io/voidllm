package admin_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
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
	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

// failingLogHandler panics with recoverytest.Marker on one message and writes every
// other record to the wrapped handler.
type failingLogHandler struct {
	slog.Handler
	failOn string
}

func (h failingLogHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.failOn {
		panic(recoverytest.Marker)
	}
	return h.Handler.Handle(ctx, r)
}

func setupRecoveryApp(t *testing.T, log *slog.Logger, server *mcp.Server) (*fiber.App, *db.DB, *cache.Cache[string, auth.KeyInfo]) {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver: "sqlite", DSN: "file:" + sanitizeTestName(t.Name()) + "?mode=memory&cache=private",
		MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open test DB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}
	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		Resolver: noLookupResolver{}, DB: database, HMACSecret: testHMACSecret,
		EncryptionKey: testEncryptionKey, KeyCache: keyCache,
		License: license.NewHolder(license.Verify("", true)), Log: log,
		MCPServer: server, CodeModeServer: server, MCPListenMaxDuration: time.Minute,
		MCPCallTimeout: 5 * time.Second, MCPStreamIdleTimeout: 5 * time.Second, MCPAllowPrivateURLs: true,
	}
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)
	return app, database, keyCache
}

// readLive sends req to app on a real listener, so that the end of the
// connection is visible, and returns what arrived and how it ended. arrived is
// called once the first event is read, so that the failure comes after it.
func readLive(t *testing.T, app *fiber.App, req *http.Request, arrived func()) (string, error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() { _ = app.Shutdown() })
	req.URL.Scheme, req.URL.Host, req.RequestURI = "http", listener.Addr().String(), ""
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body := bufio.NewReader(resp.Body)
	var got strings.Builder
	for !strings.HasSuffix(got.String(), "\n\n") {
		line, err := body.ReadString('\n')
		got.WriteString(line)
		if err != nil {
			return got.String(), err
		}
	}
	arrived()
	rest, err := io.ReadAll(body)
	return got.String() + string(rest), err
}

// checkCutOff fails unless the connection was cut before the answer ended.
func checkCutOff(t *testing.T, err error) {
	t.Helper()
	var timeout net.Error
	if err == nil || errors.As(err, &timeout) && timeout.Timeout() {
		t.Errorf("end of the answer = %v, want a cut connection", err)
	}
}

func TestMCPProxyStreamRecovers(t *testing.T) {
	arrived := make(chan struct{})
	release := sync.OnceFunc(func() { close(arrived) })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: message\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		<-arrived
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(release)

	logs := &recoverytest.Logs{}
	log := slog.New(failingLogHandler{
		Handler: logs.Logger().Handler(),
		failOn:  "mcp proxy: stream ended before completion",
	})
	app, database, keyCache := setupRecoveryApp(t, log, mcp.NewServer("voidllm", "test"))
	org := mustCreateTestOrg(t, database, "recovery-proxy")
	key := addMCPTestKey(t, keyCache, org.ID)
	id := createExternalMCPServerPinned(t, database, "recovery-server", upstream.URL, "2026-07-28")
	if err := database.SetOrgMCPAccess(context.Background(), org.ID, []string{id}); err != nil {
		t.Fatalf("SetOrgMCPAccess: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp/recovery-server",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"subscriptions/listen","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	got, err := readLive(t, app, req, release)
	// Part of the answer arrives, and it never ends like a complete one.
	if !strings.Contains(got, "event: message") {
		t.Errorf("answer = %q, want the first event", got)
	}
	checkCutOff(t, err)

	logs.Wait(t, "mcp.proxy_stream", 1)
}

func TestMCPListenResponseRecovers(t *testing.T) {
	restore := admin.SetMCPListenRevalidateIntervalForTest(10 * time.Millisecond)
	t.Cleanup(restore)

	server := mcp.NewServer("code-mode", "test")
	server.SetToolsListChangedSource(true)
	server.SetAccessChecker(func(mcp.KeyIdentity, string, *mcp.NotifiedServerScope) bool { return true })
	arrived := make(chan struct{})
	release := sync.OnceFunc(func() { close(arrived) })
	t.Cleanup(release)
	server.SetKeyValidator(func(mcp.KeyIdentity) bool {
		<-arrived
		panic(recoverytest.Marker)
	})

	logs := &recoverytest.Logs{}
	app, database, keyCache := setupRecoveryApp(t, logs.Logger(), server)
	org := mustCreateTestOrg(t, database, "recovery-listen")
	key := addMCPTestKey(t, keyCache, org.ID)

	got, err := readLive(t, app, mcpListenRequest("/api/v1/mcp", key,
		subscriptionsListenBody(1, map[string]any{"toolsListChanged": true})), release)
	if events := parseSSEEvents(t, []byte(got)); len(events) != 1 {
		t.Errorf("events = %d, want the acknowledgement only: %s", len(events), got)
	}
	checkCutOff(t, err)
	logs.Wait(t, "mcp.listen_response", 1)
}
