package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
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
	stop    sync.Once
}

// stopAudit stops the audit logger once, flushing buffered events.
func (h *trustedProxyHarness) stopAudit() { h.stop.Do(h.audit.Stop) }

// harnessOpts selects the trusted proxy settings and port layout of a harness.
type harnessOpts struct {
	trusted []string
	header  string // server.proxy_header; empty means the default
	dual    bool   // serve login on the separate admin app instead of the proxy app
}

// newTrustedProxyHarness serves the app on a loopback listener, so the TCP
// peer of every test request is 127.0.0.1. The login throttle runs on a frozen
// clock so the one-minute window never rolls over during a test.
func newTrustedProxyHarness(t *testing.T, name string, o harnessOpts) *trustedProxyHarness {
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

	header := o.header
	if header == "" {
		header = config.DefaultProxyHeader
	}
	frozen := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	secret := []byte("0123456789abcdef0123456789abcdef")
	a := &Application{
		cfg: &config.Config{Server: config.ServerConfig{
			Proxy:          config.ProxyConfig{Port: 8080, MaxRequestBody: 1 << 20},
			TrustedProxies: o.trusted,
			ProxyHeader:    header,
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
			LoginThrottle: auth.NewLoginThrottleWithClock(func() time.Time { return frozen }),
			AuditLogger:   auditLogger,
		},
	}
	if o.dual {
		a.cfg.Server.Admin.Port = 8443
	}
	a.setupRoutes()
	app := a.proxyApp
	if o.dual {
		app = a.adminApp
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	go func() { _ = app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() {
		_ = a.proxyApp.Shutdown()
		if a.adminApp != nil {
			_ = a.adminApp.Shutdown()
		}
	})

	h := &trustedProxyHarness{baseURL: "http://" + ln.Addr().String(), db: database, audit: auditLogger}
	t.Cleanup(h.stopAudit)
	return h
}

// login posts a failing login for a unique email, sending forwardedFor as
// X-Forwarded-For when non-empty, and returns the status code.
func (h *trustedProxyHarness) login(t *testing.T, n int, forwardedFor string) int {
	t.Helper()
	return h.loginWithHeader(t, n, "X-Forwarded-For", forwardedFor)
}

// loginWithHeader is login with a configurable forwarded header name.
func (h *trustedProxyHarness) loginWithHeader(t *testing.T, n int, header, forwardedFor string) int {
	t.Helper()
	body := fmt.Sprintf(`{"email":"nobody%d@example.com","password":"wrong"}`, n)
	req, err := http.NewRequest(http.MethodPost, h.baseURL+"/api/v1/auth/login", strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if forwardedFor != "" {
		req.Header.Set(header, forwardedFor)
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
	h.stopAudit()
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

// burst sends count failing logins using headerFor(i) and fails unless every
// one is answered 401.
func (h *trustedProxyHarness) burst(t *testing.T, count int, headerFor func(i int) string) {
	t.Helper()
	for i := 1; i <= count; i++ {
		if got := h.login(t, i, headerFor(i)); got != http.StatusUnauthorized {
			t.Fatalf("login %d: status = %d, want 401", i, got)
		}
	}
}

func TestTrustedProxies_DistinctForwardedIPsAreNotThrottledTogether(t *testing.T) {
	t.Parallel()
	for _, dual := range []bool{false, true} {
		t.Run(fmt.Sprintf("dual=%v", dual), func(t *testing.T) {
			t.Parallel()
			h := newTrustedProxyHarness(t, fmt.Sprintf("tp_distinct_%v", dual), harnessOpts{trusted: []string{"loopback"}, dual: dual})

			h.burst(t, 11, func(i int) string { return fmt.Sprintf("203.0.113.%d", i) })
			if got := h.login(t, 12, "203.0.113.200"); got != http.StatusUnauthorized {
				t.Fatalf("12th login from a new address: status = %d, want 401", got)
			}

			ips := h.auditIPs(t)
			if ips["203.0.113.200"] != 1 || ips["203.0.113.1"] != 1 || ips["127.0.0.1"] != 0 {
				t.Errorf("audit ip addresses = %v, want the forwarded client addresses", ips)
			}
		})
	}
}

func TestTrustedProxies_EmptyIgnoresForwardedHeader(t *testing.T) {
	t.Parallel()
	for _, dual := range []bool{false, true} {
		t.Run(fmt.Sprintf("dual=%v", dual), func(t *testing.T) {
			t.Parallel()
			h := newTrustedProxyHarness(t, fmt.Sprintf("tp_empty_%v", dual), harnessOpts{dual: dual})

			h.burst(t, 10, func(i int) string { return fmt.Sprintf("203.0.113.%d", i) })
			if got := h.login(t, 11, "203.0.113.200"); got != http.StatusTooManyRequests {
				t.Fatalf("11th login: status = %d, want 429 (all requests share the peer address)", got)
			}
			if ips := h.auditIPs(t); len(ips) != 1 || ips["127.0.0.1"] == 0 {
				t.Errorf("audit ip addresses = %v, want only the TCP peer", ips)
			}
		})
	}
}

func TestTrustedProxies_UntrustedPeerHeaderIsIgnored(t *testing.T) {
	t.Parallel()
	h := newTrustedProxyHarness(t, "tp_untrusted_peer", harnessOpts{trusted: []string{"10.0.0.0/8"}})

	h.burst(t, 10, func(i int) string { return fmt.Sprintf("203.0.113.%d", i) })
	if got := h.login(t, 11, "203.0.113.200"); got != http.StatusTooManyRequests {
		t.Fatalf("11th login: status = %d, want 429 (peer 127.0.0.1 is not a trusted proxy)", got)
	}
	if ips := h.auditIPs(t); len(ips) != 1 || ips["127.0.0.1"] == 0 {
		t.Errorf("audit ip addresses = %v, want only the TCP peer", ips)
	}
}

func TestTrustedProxies_SpoofedLeftmostEntryIsIgnored(t *testing.T) {
	t.Parallel()
	h := newTrustedProxyHarness(t, "tp_spoof", harnessOpts{trusted: []string{"loopback", "10.0.0.0/8"}})

	// The proxy chain appends the real client (198.51.100.7) and an internal
	// hop (10.0.0.2); the client controls only the left-most entry.
	h.burst(t, 10, func(i int) string { return fmt.Sprintf("192.0.2.%d, 198.51.100.7, 10.0.0.2", i) })
	if got := h.login(t, 11, "192.0.2.99, 198.51.100.7, 10.0.0.2"); got != http.StatusTooManyRequests {
		t.Fatalf("11th login with a new spoofed entry: status = %d, want 429", got)
	}
	if ips := h.auditIPs(t); len(ips) != 1 || ips["198.51.100.7"] == 0 {
		t.Errorf("audit ip addresses = %v, want only the rightmost untrusted address 198.51.100.7", ips)
	}
}

// TestTrustedProxies_ClientInsideTrustedRangeIsSkipped documents the limit of
// range based trust: every address inside a trusted range is skipped, so a real
// client that sits in that range is treated like a proxy and the next entry to
// its left, which the client controls, is used. This is why the docs advise
// listing only the exact proxy addresses.
func TestTrustedProxies_ClientInsideTrustedRangeIsSkipped(t *testing.T) {
	t.Parallel()
	h := newTrustedProxyHarness(t, "tp_inside_range", harnessOpts{trusted: []string{"loopback", "10.0.0.0/8"}})

	// 10.0.0.5 is the real client, inside the trusted range. The proxy appended
	// it; 203.0.113.77 is whatever the client chose to send itself.
	h.burst(t, 11, func(i int) string { return fmt.Sprintf("203.0.113.%d, 10.0.0.5", i) })

	ips := h.auditIPs(t)
	if ips["203.0.113.1"] != 1 || ips["10.0.0.5"] != 0 {
		t.Errorf("audit ip addresses = %v, want the client-supplied left entry and not the in-range client", ips)
	}
}

func TestTrustedProxies_CustomHeader(t *testing.T) {
	t.Parallel()
	h := newTrustedProxyHarness(t, "tp_custom_header", harnessOpts{trusted: []string{"loopback"}, header: "X-Real-IP"})

	for i := 1; i <= 11; i++ {
		if got := h.loginWithHeader(t, i, "X-Real-IP", fmt.Sprintf("203.0.113.%d", i)); got != http.StatusUnauthorized {
			t.Fatalf("login %d: status = %d, want 401", i, got)
		}
	}
	// X-Forwarded-For must not be consulted when another header is configured:
	// those requests all share the peer address bucket.
	for i := 20; i < 30; i++ {
		if got := h.login(t, i, fmt.Sprintf("203.0.113.%d", i)); got != http.StatusUnauthorized {
			t.Fatalf("login %d: status = %d, want 401", i, got)
		}
	}
	if got := h.login(t, 30, "203.0.113.250"); got != http.StatusTooManyRequests {
		t.Fatalf("11th login with only X-Forwarded-For: status = %d, want 429", got)
	}
}

func TestTrustedProxies_IPv6SpellingsShareOneBucket(t *testing.T) {
	t.Parallel()
	h := newTrustedProxyHarness(t, "tp_ipv6", harnessOpts{trusted: []string{"loopback"}})

	spellings := []string{"2001:db8::5", "2001:0db8:0:0:0:0:0:5", "2001:DB8::5", "2001:db8:0::5"}
	h.burst(t, 10, func(i int) string { return spellings[i%len(spellings)] + ", ::1" })
	if got := h.login(t, 11, "2001:0DB8:0000:0000:0000:0000:0000:0005, ::1"); got != http.StatusTooManyRequests {
		t.Fatalf("11th login: status = %d, want 429 (one client, many spellings)", got)
	}
	ips := h.auditIPs(t)
	if len(ips) != 1 || ips["2001:db8::5"] == 0 {
		t.Errorf("audit ip addresses = %v, want one canonical 2001:db8::5", ips)
	}
}
