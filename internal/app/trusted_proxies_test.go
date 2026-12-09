package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// trustedProxyHarness is a real fiber app listening on 127.0.0.1 with a login
// throttle and an audit logger, so tests can observe the client address the
// way production handlers do.
type trustedProxyHarness struct {
	baseURL string
	db      *db.DB
	audit   *audit.Logger
}

// newTrustedProxyHarness serves the proxy app on a loopback listener, so the
// TCP peer of every test request is 127.0.0.1.
func newTrustedProxyHarness(t *testing.T, name string, trusted []string) *trustedProxyHarness {
	t.Helper()
	ctx := context.Background()
	silent := slog.New(slog.NewTextHandler(io.Discard, nil))

	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver:          "sqlite",
		DSN:             "file:" + name + "?mode=memory&cache=private",
		MaxOpenConns:    1,
		MaxIdleConns:    1,
		ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.RunMigrations(ctx, database.SQL(), db.SQLiteDialect{}, silent); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}

	reg, err := proxy.NewRegistry([]config.ModelConfig{{Name: "m", Provider: "vllm", BaseURL: "http://127.0.0.1:1"}})
	if err != nil {
		t.Fatalf("proxy.NewRegistry: %v", err)
	}
	auditLogger := audit.NewLogger(database, config.AuditConfig{}, silent)
	auditLogger.Start()

	secret := []byte("0123456789abcdef0123456789abcdef")
	a := &Application{
		cfg: &config.Config{Server: config.ServerConfig{
			Proxy:          config.ProxyConfig{Port: 8080, MaxRequestBody: 1 << 20},
			TrustedProxies: trusted,
			ProxyHeader:    config.DefaultProxyHeader,
		}},
		log:          silent,
		keyCache:     cache.New[string, auth.KeyInfo](),
		hmacSecret:   secret,
		proxyHandler: proxy.NewProxyHandler(reg, silent),
		auditLogger:  auditLogger,
		adminHandler: &admin.Handler{
			Log:           silent,
			DB:            database,
			HMACSecret:    secret,
			LoginThrottle: auth.NewLoginThrottle(),
			AuditLogger:   auditLogger,
		},
	}
	a.setupRoutes()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	go func() { _ = a.proxyApp.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() { _ = a.proxyApp.Shutdown() })

	return &trustedProxyHarness{baseURL: "http://" + ln.Addr().String(), db: database, audit: auditLogger}
}

// login posts a failing login for a unique email, sending forwardedFor as
// X-Forwarded-For when non-empty, and returns the status code.
func (h *trustedProxyHarness) login(t *testing.T, n int, forwardedFor string) int {
	t.Helper()
	body := fmt.Sprintf(`{"email":"nobody%d@example.com","password":"wrong"}`, n)
	req, err := http.NewRequest(http.MethodPost, h.baseURL+"/api/v1/auth/login", strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if forwardedFor != "" {
		req.Header.Set("X-Forwarded-For", forwardedFor)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("login request: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// auditIPs flushes the audit logger and returns the distinct IP addresses of
// all recorded failed logins.
func (h *trustedProxyHarness) auditIPs(t *testing.T) map[string]int {
	t.Helper()
	h.audit.Stop()
	rows, err := h.db.SQL().QueryContext(context.Background(), "SELECT ip_address FROM audit_logs WHERE action = 'login_failed'")
	if err != nil {
		t.Fatalf("query audit_logs: %v", err)
	}
	defer rows.Close()
	ips := make(map[string]int)
	for rows.Next() {
		var ip string
		if err := rows.Scan(&ip); err != nil {
			t.Fatalf("scan: %v", err)
		}
		ips[ip]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return ips
}

func TestTrustedProxies_DistinctForwardedIPsAreNotThrottledTogether(t *testing.T) {
	t.Parallel()
	h := newTrustedProxyHarness(t, "tp_distinct", []string{"loopback"})

	for i := 1; i <= 11; i++ {
		if got := h.login(t, i, fmt.Sprintf("203.0.113.%d", i)); got != http.StatusUnauthorized {
			t.Fatalf("login %d: status = %d, want 401", i, got)
		}
	}
	if got := h.login(t, 12, "203.0.113.200"); got != http.StatusUnauthorized {
		t.Fatalf("12th login from a new address: status = %d, want 401", got)
	}

	ips := h.auditIPs(t)
	if ips["203.0.113.200"] != 1 || ips["203.0.113.1"] != 1 {
		t.Errorf("audit ip addresses = %v, want the forwarded client addresses", ips)
	}
	if ips["127.0.0.1"] != 0 {
		t.Errorf("audit recorded the proxy address: %v", ips)
	}
}

func TestTrustedProxies_EmptyIgnoresForwardedHeader(t *testing.T) {
	t.Parallel()
	h := newTrustedProxyHarness(t, "tp_empty", nil)

	for i := 1; i <= 10; i++ {
		if got := h.login(t, i, fmt.Sprintf("203.0.113.%d", i)); got != http.StatusUnauthorized {
			t.Fatalf("login %d: status = %d, want 401", i, got)
		}
	}
	if got := h.login(t, 11, "203.0.113.200"); got != http.StatusTooManyRequests {
		t.Fatalf("11th login: status = %d, want 429 (all requests share the peer address)", got)
	}

	ips := h.auditIPs(t)
	if len(ips) != 1 || ips["127.0.0.1"] == 0 {
		t.Errorf("audit ip addresses = %v, want only the TCP peer", ips)
	}
}

func TestTrustedProxies_SpoofedLeftmostEntryIsIgnored(t *testing.T) {
	t.Parallel()
	h := newTrustedProxyHarness(t, "tp_spoof", []string{"loopback", "10.0.0.0/8"})

	// The proxy chain appends the real client (198.51.100.7) and an internal
	// hop (10.0.0.2); the client controls only the left-most entry.
	for i := 1; i <= 10; i++ {
		xff := fmt.Sprintf("192.0.2.%d, 198.51.100.7, 10.0.0.2", i)
		if got := h.login(t, i, xff); got != http.StatusUnauthorized {
			t.Fatalf("login %d: status = %d, want 401", i, got)
		}
	}
	if got := h.login(t, 11, "192.0.2.99, 198.51.100.7, 10.0.0.2"); got != http.StatusTooManyRequests {
		t.Fatalf("11th login with a new spoofed entry: status = %d, want 429", got)
	}

	ips := h.auditIPs(t)
	if len(ips) != 1 || ips["198.51.100.7"] == 0 {
		t.Errorf("audit ip addresses = %v, want only the rightmost untrusted address 198.51.100.7", ips)
	}
}
