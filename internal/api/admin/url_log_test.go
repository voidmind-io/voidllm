package admin_test

// url_log_test.go verifies that log lines written for a failing test-connection
// request or MCP alias lookup carry no credential and no unverified input.

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestTestConnection_LogsOnlySchemeAndHost(t *testing.T) {
	t.Parallel()

	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Fewer bytes than announced, so that reading the body fails.
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("{"))
	}))
	t.Cleanup(ok.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// net/http quotes an unparsable Location header in its error.
		w.Header().Set("Location", "http://[zzsecret")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	tests := []struct {
		name    string
		server  string
		extra   map[string]any
		message string
		noQuery bool
	}{
		{name: "request build", server: deadURL, message: "build request failed", noQuery: true,
			extra: map[string]any{"provider": "azure", "azure_deployment": "%zz"}},
		{name: "request", server: deadURL, message: "request failed"},
		{name: "redirect location", server: redirect.URL, message: "request failed"},
		{name: "response read", server: ok.URL, message: "read response failed"},
	}

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer
			app, _, keyCache := setupModelTestApp(t,
				"file:TestTestConnection_LogsOnlySchemeAndHost"+string(rune('a'+i))+"?mode=memory&cache=private",
				slog.New(slog.NewTextHandler(&logs, nil)))
			key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")

			baseURL := strings.Replace(tc.server, "://", "://zzsecretuser:zzsecretpass@", 1) + "/zzsecretpath/v1"
			// A query swallows the appended endpoint path, and an invalid escape
			// in a query does not fail the request build.
			if !tc.noQuery {
				baseURL += "?key=zzsecretquery"
			}
			body := map[string]any{"provider": "openai", "base_url": baseURL}
			for k, v := range tc.extra {
				body[k] = v
			}
			req := httptest.NewRequest(http.MethodPost, modelTestConnectionURL(), bodyJSON(t, body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key)

			resp, err := app.Test(req, fiber.TestConfig{Timeout: 15 * testTimeout})
			if err != nil {
				t.Fatalf("app.Test: %v", err)
			}
			if err := resp.Body.Close(); err != nil {
				t.Errorf("close body: %v", err)
			}

			out := logs.String()
			if !strings.Contains(out, "test-connection: "+tc.message) {
				t.Errorf("log lacks %q: %s", tc.message, out)
			}
			if !strings.Contains(out, "url="+tc.server+" ") {
				t.Errorf("log lacks url=%s: %s", tc.server, out)
			}
			if strings.Contains(out, "zz") {
				t.Errorf("log contains a part of the URL: %s", out)
			}
		})
	}
}

func TestMCPProxy_FailedLookupLogsNoAlias(t *testing.T) {
	t.Parallel()

	database, err := db.Open(t.Context(), config.DatabaseConfig{
		Driver:          "sqlite",
		DSN:             "file:TestMCPProxy_FailedLookupLogsNoAlias?mode=memory&cache=private",
		MaxOpenConns:    1,
		MaxIdleConns:    1,
		ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open test DB: %v", err)
	}
	// Every query on a closed database fails with an error other than
	// ErrNotFound.
	if err := database.Close(); err != nil {
		t.Fatalf("close test DB: %v", err)
	}

	var logs bytes.Buffer
	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		MCPServer:  mcp.NewServer("voidllm", "test"),
		DB:         database,
		HMACSecret: testHMACSecret,
		KeyCache:   keyCache,
		License:    license.NewHolder(license.Verify("", true)),
		Log:        slog.New(slog.NewTextHandler(&logs, nil)),
	}
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)
	key := addTestKey(t, keyCache, auth.RoleMember, "org-lookup-test")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp/zzaliasmarker", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", resp.StatusCode)
	}

	out := logs.String()
	if !strings.Contains(out, "mcp proxy: lookup server") {
		t.Errorf("log lacks the lookup error: %s", out)
	}
	if strings.Contains(out, "zzaliasmarker") {
		t.Errorf("log contains the alias: %s", out)
	}
}
