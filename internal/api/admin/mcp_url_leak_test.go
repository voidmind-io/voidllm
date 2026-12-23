package admin_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
)

// TestMCPServerURL_NotInLogsResponsesHealthOrMetrics drives the failing paths
// of a server whose URL carries a marker in user info, path and query.
func TestMCPServerURL_NotInLogsResponsesHealthOrMetrics(t *testing.T) {
	t.Parallel()

	const marker = "zzsecret"
	status := func(code int, location string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if location != "" {
				w.Header().Set("Location", location)
			}
			w.WriteHeader(code)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}

	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{Driver: "sqlite",
		DSN: "file:TestMCPServerURL_NotInLogs?mode=memory&cache=private", MaxOpenConns: 1, MaxIdleConns: 1})
	if err != nil {
		t.Fatalf("open test DB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		Resolver:            noLookupResolver{},
		DB:                  database,
		HMACSecret:          testHMACSecret,
		EncryptionKey:       testEncryptionKey,
		KeyCache:            keyCache,
		License:             license.NewHolder(license.Verify("", true)),
		Log:                 log,
		MCPServer:           mcp.NewServer("voidllm", "test"),
		MCPCallTimeout:      5 * time.Second,
		MCPAllowPrivateURLs: true,
	}
	transports := map[string]*mcp.HTTPTransport{}
	handler.ToolCache = mcp.NewToolCache(func(ctx context.Context, id string) (*mcp.ToolListing, error) {
		return transports[id].ListTools(ctx)
	}, time.Hour)
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")

	read := func(resp *http.Response) string {
		defer resp.Body.Close() //nolint:errcheck // test response
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read response: %v", err)
		}
		return string(body)
	}

	origins := map[string]string{
		"refused":      "http://127.0.0.1:1",
		"redirect":     status(http.StatusFound, "http://["+marker),
		"unauthorized": status(http.StatusUnauthorized, ""),
		"broken":       status(http.StatusInternalServerError, ""),
		"invalid":      "http://127.0.0.1:1/%zz",
	}
	wantStatus := map[string]struct{ proxy, tools, refresh int }{
		"refused":      {proxy: 502, tools: 502, refresh: 500},
		"redirect":     {proxy: 502, tools: 502, refresh: 500},
		"unauthorized": {proxy: 401, tools: 502, refresh: 500},
		"broken":       {proxy: 500, tools: 502, refresh: 500},
		"invalid":      {proxy: 502, tools: 502, refresh: 500},
	}
	var targets []health.MCPServerTarget
	for alias, origin := range origins {
		url := strings.Replace(origin, "://", "://"+marker+":"+marker+"@", 1) + "/" + marker + "?k=" + marker
		id := createExternalMCPServerPinned(t, database, alias, url, "2026-07-28")
		tr := mcp.NewHTTPTransport(url, "none", "", "", time.Second, mcp.SSRFPolicy{AllowAll: true},
			id, nil, nil, mcp.ClientInfo{}, "", time.Second)
		t.Cleanup(func() { _ = tr.Close() })
		transports[id] = tr
		targets = append(targets, health.MCPServerTarget{ID: id, Name: alias, Alias: alias})

		want := wantStatus[alias]
		proxied := proxyPost(t, app, alias, key, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		if proxied.StatusCode != want.proxy {
			t.Errorf("%s: proxy status = %d, want %d", alias, proxied.StatusCode, want.proxy)
		}
		out := read(proxied)
		for action, method := range map[string]string{"test": http.MethodPost, "tools": http.MethodGet, "refresh-tools": http.MethodPost} {
			req := httptest.NewRequest(method, "/api/v1/mcp-servers/"+id+"/"+action, nil)
			req.Header.Set("Authorization", "Bearer "+key)
			resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
			if err != nil {
				t.Fatalf("%s: %v", action, err)
			}
			status := map[string]int{"test": http.StatusOK, "tools": want.tools, "refresh-tools": want.refresh}[action]
			if resp.StatusCode != status {
				t.Errorf("%s: %s status = %d, want %d", alias, action, resp.StatusCode, status)
			}
			out += read(resp)
		}
		_, callErr := handler.CallMCPTool(ctx, &auth.KeyInfo{Role: auth.RoleSystemAdmin}, alias, "x", []byte(`{}`), false, "")
		if callErr == nil {
			t.Fatalf("%s: CallMCPTool: want error", alias)
		}
		if out += callErr.Error(); strings.Contains(out, marker) {
			t.Errorf("%s: response contains the URL: %s", alias, out)
		}
	}

	checker := health.NewMCPHealthChecker(func() []health.MCPServerTarget { return targets },
		func(id string) (*mcp.HTTPTransport, bool) { tr, ok := transports[id]; return tr, ok },
		time.Hour, log)
	stop := checker.Start()
	stop()
	for _, h := range checker.GetAllHealth() {
		if strings.Contains(h.LastError, marker) {
			t.Errorf("health error of %s contains the URL: %s", h.Alias, h.LastError)
		}
	}

	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, f := range families {
		if strings.Contains(f.String(), marker) {
			t.Errorf("metric %s contains the URL", f.GetName())
		}
	}
	if logs.Len() == 0 {
		t.Error("expected log output")
	}
	if strings.Contains(logs.String(), marker) {
		t.Errorf("logs contain the URL: %s", logs.String())
	}
}
