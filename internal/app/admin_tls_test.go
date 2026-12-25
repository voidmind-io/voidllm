package app

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// syncBuf is a bytes.Buffer that is safe for concurrent writes and reads. The
// zero value is ready to use.
type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p to the buffer.
func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns everything written so far.
func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

const (
	// serverWaitLimit bounds every wait for a server or a log line.
	serverWaitLimit = 4 * time.Second
	// serverPollInterval is the pause between two attempts of such a wait.
	serverPollInterval = 10 * time.Millisecond
	// portAttempts is how often the servers are started on new ports when
	// another process took a chosen port first.
	portAttempts = 5
)

// logRecords decodes the JSON log lines in buf whose message is msg.
func logRecords(t *testing.T, buf *syncBuf, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(buf.String()) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}

// newTLSTestApp builds an Application with routes set up and no database. Its
// JSON log goes to the returned buffer.
func newTLSTestApp(t *testing.T, proxyPort, adminPort int, tlsCfg config.TLSConfig) (*Application, *syncBuf) {
	t.Helper()
	buf := &syncBuf{}
	logger := slog.New(slog.NewJSONHandler(buf, nil))
	silent := slog.New(slog.NewTextHandler(io.Discard, nil))

	reg, err := proxy.NewRegistry(nil)
	if err != nil {
		t.Fatalf("proxy.NewRegistry: %v", err)
	}
	a := &Application{
		cfg: &config.Config{Server: config.ServerConfig{
			Proxy: config.ProxyConfig{Port: proxyPort},
			Admin: config.AdminConfig{Port: adminPort, TLS: tlsCfg},
		}},
		log:          logger,
		keyCache:     cache.New[string, auth.KeyInfo](),
		hmacSecret:   []byte("admin-tls-test-hmac-secret-32byte"),
		proxyHandler: proxy.NewProxyHandler(reg, silent),
		adminHandler: &admin.Handler{Log: silent},
	}
	a.setupRoutes()
	return a, buf
}

// freePorts returns two different TCP ports that were free a moment ago.
func freePorts(t *testing.T) (int, int) {
	t.Helper()
	var ports [2]int
	for i := range ports {
		ln, err := net.Listen("tcp4", ":0")
		if err != nil {
			t.Fatalf("find free port: %v", err)
		}
		// Held until both are chosen, so that they cannot be equal.
		defer func() {
			if err := ln.Close(); err != nil {
				t.Errorf("close port probe: %v", err)
			}
		}()
		ports[i] = ln.Addr().(*net.TCPAddr).Port
	}
	return ports[0], ports[1]
}

// writeTestCert writes a self-signed certificate for 127.0.0.1 and its key
// into a temporary directory. The returned pool trusts that certificate.
func writeTestCert(t *testing.T) (config.TLSConfig, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})

	dir := t.TempDir()
	cfg := config.TLSConfig{
		Enabled: true,
		Cert:    filepath.Join(dir, "tls.crt"),
		Key:     filepath.Join(dir, "tls.key"),
	}
	if err := os.WriteFile(cfg.Cert, certPEM, 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(cfg.Key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		t.Fatal("certificate not added to pool")
	}
	return cfg, pool
}

// testClient returns an HTTP client without connection reuse that trusts pool.
func testClient(pool *x509.CertPool) *http.Client {
	return &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		},
	}
}

// getStatus requests url and returns the response status code.
func getStatus(t *testing.T, client *http.Client, url string) (int, error) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		return 0, err
	}
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close response body: %v", err)
	}
	return resp.StatusCode, nil
}

// waitFor calls done until it returns true, failing the test after
// serverWaitLimit.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(serverWaitLimit)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(serverPollInterval)
	}
}

// runningServers describes the servers started by startTLSServers.
type runningServers struct {
	logs      *syncBuf
	proxyAddr string // 127.0.0.1:port
	adminAddr string // 127.0.0.1:port
}

// startTLSServers runs startListening in dual-port mode. It returns once each
// server either answers requests or has logged why it stopped. A server counts
// as started only after its own listen hook ran, so that a foreign process on
// the same port is never mistaken for it; if a port was taken, both servers are
// started again on new ports.
func startTLSServers(t *testing.T, tlsCfg config.TLSConfig, pool *x509.CertPool) runningServers {
	t.Helper()
	client := testClient(pool)
	adminScheme := "http"
	if tlsCfg.Enabled {
		adminScheme = "https"
	}

	for range portAttempts {
		proxyPort, adminPort := freePorts(t)
		a, logs := newTLSTestApp(t, proxyPort, adminPort, tlsCfg)
		s := runningServers{
			logs:      logs,
			proxyAddr: net.JoinHostPort("127.0.0.1", strconv.Itoa(proxyPort)),
			adminAddr: net.JoinHostPort("127.0.0.1", strconv.Itoa(adminPort)),
		}

		servers := []struct {
			app     *fiber.App
			url     string
			stopped string
			bound   chan struct{}
		}{
			{a.proxyApp, "http://" + s.proxyAddr, "proxy server stopped", make(chan struct{})},
			{a.adminApp, adminScheme + "://" + s.adminAddr, "admin server stopped", make(chan struct{})},
		}
		for _, srv := range servers {
			srv.app.Hooks().OnListen(func(fiber.ListenData) error {
				close(srv.bound)
				return nil
			})
			t.Cleanup(func() {
				if err := srv.app.ShutdownWithTimeout(2 * time.Second); err != nil {
					t.Errorf("shutdown %s: %v", srv.url, err)
				}
			})
		}

		a.startListening()

		for _, srv := range servers {
			waitFor(t, srv.url, func() bool {
				select {
				case <-srv.bound:
					// Answering proves the server is serving, so a later
					// shutdown will stop it.
					status, err := getStatus(t, client, srv.url+"/healthz")
					return err == nil && status == http.StatusOK
				default:
					return len(logRecords(t, logs, srv.stopped)) > 0
				}
			})
		}

		if !strings.Contains(logs.String(), "address already in use") {
			return s
		}
	}
	t.Fatalf("no free ports after %d attempts", portAttempts)
	return runningServers{}
}

// assertPlainHTTPRefused checks that a plain HTTP request to a TLS port either
// fails or gets the answer of Go's TLS server to plain HTTP.
func assertPlainHTTPRefused(t *testing.T, client *http.Client, url string) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		return
	}
	body, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Errorf("close response body: %v", closeErr)
	}
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	const goAnswer = "Client sent an HTTP request to an HTTPS server.\n"
	if resp.StatusCode != http.StatusBadRequest || string(body) != goAnswer {
		t.Errorf("plain HTTP on admin TLS port: status = %d, body = %q, want failure", resp.StatusCode, body)
	}
}

// assertStartLine checks the TLS state reported by the start line.
func assertStartLine(t *testing.T, logs *syncBuf, wantTLS bool) {
	t.Helper()
	recs := logRecords(t, logs, "starting servers")
	if len(recs) != 1 {
		t.Fatalf("start lines = %d, want 1: %s", len(recs), logs.String())
	}
	if got, ok := recs[0]["admin_tls"].(bool); !ok || got != wantTLS {
		t.Errorf("admin_tls = %v, want %v", recs[0]["admin_tls"], wantTLS)
	}
}

func TestStartListening_AdminTLSEnabled(t *testing.T) {
	t.Parallel()

	tlsCfg, pool := writeTestCert(t)
	s := startTLSServers(t, tlsCfg, pool)
	client := testClient(pool)
	assertStartLine(t, s.logs, true)

	status, err := getStatus(t, client, "https://"+s.adminAddr+"/healthz")
	if err != nil || status != http.StatusOK {
		t.Errorf("HTTPS on admin port: status = %d, err = %v, want 200", status, err)
	}
	assertPlainHTTPRefused(t, client, "http://"+s.adminAddr+"/healthz")
	status, err = getStatus(t, client, "http://"+s.proxyAddr+"/healthz")
	if err != nil || status != http.StatusOK {
		t.Errorf("plain HTTP on proxy port: status = %d, err = %v, want 200", status, err)
	}
}

func TestStartListening_AdminTLSDisabled(t *testing.T) {
	t.Parallel()

	s := startTLSServers(t, config.TLSConfig{}, nil)
	assertStartLine(t, s.logs, false)

	status, err := getStatus(t, testClient(nil), "http://"+s.adminAddr+"/healthz")
	if err != nil || status != http.StatusOK {
		t.Errorf("plain HTTP on admin port: status = %d, err = %v, want 200", status, err)
	}

	// Verification is off so that only the handshake itself can fail.
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", s.adminAddr, &tls.Config{InsecureSkipVerify: true})
	if err == nil {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close connection: %v", closeErr)
		}
		t.Error("TLS handshake with the plain admin port succeeded, want failure")
	}
}

func TestStartListening_AdminTLSCertificateMissing(t *testing.T) {
	t.Parallel()

	tlsCfg, _ := writeTestCert(t)
	if err := os.Remove(tlsCfg.Cert); err != nil {
		t.Fatalf("remove certificate: %v", err)
	}
	// startTLSServers returns after the admin server logged its failure and the
	// proxy server answered.
	s := startTLSServers(t, tlsCfg, nil)

	recs := logRecords(t, s.logs, "admin server stopped")
	if len(recs) != 1 {
		t.Fatalf("error lines = %d, want 1: %s", len(recs), s.logs.String())
	}
	rec := recs[0]
	for key, want := range map[string]any{
		"level": slog.LevelError.String(),
		"tls":   true,
		"cert":  tlsCfg.Cert,
		"key":   tlsCfg.Key,
	} {
		if rec[key] != want {
			t.Errorf("%s = %v, want %v", key, rec[key], want)
		}
	}
	if msg, ok := rec["error"].(string); !ok || msg == "" {
		t.Errorf("error = %v, want the error text", rec["error"])
	}

	// Verification is off so that a certificate error cannot pass for a closed
	// port.
	insecure := testClient(nil)
	insecure.Transport = &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
	}
	for _, scheme := range []string{"https", "http"} {
		if status, err := getStatus(t, insecure, scheme+"://"+s.adminAddr+"/healthz"); err == nil {
			t.Errorf("%s on admin port: status = %d, want no answer", scheme, status)
		}
	}

	status, err := getStatus(t, testClient(nil), "http://"+s.proxyAddr+"/healthz")
	if err != nil || status != http.StatusOK {
		t.Errorf("plain HTTP on proxy port: status = %d, err = %v, want 200", status, err)
	}
}

func TestSetupRoutes_AdminTLSWarning(t *testing.T) {
	t.Parallel()

	const message = "admin TLS configured but ignored in single-port mode"
	tests := []struct {
		name      string
		adminPort int
		enabled   bool
		wantWarn  bool
	}{
		{name: "single port, admin port unset", adminPort: 0, enabled: true, wantWarn: true},
		{name: "single port, same port", adminPort: 18080, enabled: true, wantWarn: true},
		{name: "single port, TLS disabled", adminPort: 0, enabled: false},
		{name: "separate ports, TLS enabled", adminPort: 18443, enabled: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Nothing listens here, so fixed port numbers are safe.
			_, logs := newTLSTestApp(t, 18080, tc.adminPort, config.TLSConfig{
				Enabled: tc.enabled, Cert: "tls.crt", Key: "tls.key",
			})

			recs := logRecords(t, logs, message)
			if !tc.wantWarn {
				// Not a single warning, whatever its text.
				if strings.Contains(logs.String(), `"level":"WARN"`) {
					t.Errorf("want no warning: %s", logs.String())
				}
				return
			}
			if len(recs) != 1 {
				t.Fatalf("warnings = %d, want 1: %s", len(recs), logs.String())
			}
			for key, want := range map[string]any{
				"level":      slog.LevelWarn.String(),
				"admin_port": float64(tc.adminPort),
				"proxy_port": float64(18080),
			} {
				if recs[0][key] != want {
					t.Errorf("%s = %v, want %v", key, recs[0][key], want)
				}
			}
		})
	}
}
