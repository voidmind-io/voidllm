// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package server

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writePair writes a self signed certificate for 127.0.0.1 and returns a pool
// that trusts it.
func writePair(t *testing.T, certFile, keyFile, name string) *x509.CertPool {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		IsCA:         true,

		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	writeFile(t, keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return pool
}

// writeFile replaces a file the way a mounted secret is replaced: by rename.
func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path+".new", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

func dial(addr string, pool *x509.CertPool, maxVersion uint16) (*tls.Conn, error) {
	return tls.Dial("tcp", addr, &tls.Config{RootCAs: pool, MaxVersion: maxVersion, ServerName: "127.0.0.1"})
}

// healthz sends one request over an open connection.
func healthz(t *testing.T, conn net.Conn, r *bufio.Reader) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "https://127.0.0.1/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(r, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil || resp.StatusCode != 200 {
		t.Fatalf("status %d, %v", resp.StatusCode, err)
	}
}

func TestTLSAndReload(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	first := writePair(t, certFile, keyFile, "first")
	ln, err := ListenTCP("127.0.0.1:0", certFile, keyFile, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	s, _ := newTestServer(t, &fakeDetector{}, nil)
	done := make(chan error, 1)
	go func() { done <- s.Serve(ln) }()
	t.Cleanup(func() {
		if err := s.Shutdown(t.Context()); err != nil {
			t.Log(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	addr := ln.Addr().String()

	mustDial := func(pool *x509.CertPool) *tls.Conn {
		t.Helper()
		c, err := dial(addr, pool, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	open := mustDial(first)
	reader := bufio.NewReader(open)
	healthz(t, open, reader)

	if c, err := dial(addr, x509.NewCertPool(), 0); err == nil {
		_ = c.Close()
		t.Error("an unknown certificate must not be trusted")
	}
	if c, err := dial(addr, first, tls.VersionTLS11); err == nil {
		_ = c.Close()
		t.Error("TLS 1.1 must be refused")
	}

	// A half written rotation: the key does not match, the old pair stays.
	other := t.TempDir()
	writePair(t, filepath.Join(other, "c"), filepath.Join(other, "k"), "other")
	bad, err := os.ReadFile(filepath.Join(other, "k"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, keyFile, bad)
	c := mustDial(first)
	healthz(t, c, bufio.NewReader(c))
	writeFile(t, certFile, []byte("not a certificate"))
	c = mustDial(first)
	healthz(t, c, bufio.NewReader(c))

	second := writePair(t, certFile, keyFile, "second")
	c = mustDial(second)
	healthz(t, c, bufio.NewReader(c))
	if got := c.ConnectionState().PeerCertificates[0].Subject.CommonName; got != "second" {
		t.Errorf("certificate = %q", got)
	}
	if old, err := dial(addr, first, 0); err == nil {
		_ = old.Close()
		t.Error("the replaced certificate is still served")
	}
	// The connection from before the change is untouched.
	healthz(t, open, reader)
}

func TestListenerRules(t *testing.T) {
	for _, tc := range []struct {
		addr string
		tls  bool
		ok   bool
	}{
		{"127.0.0.1:1", false, true},
		{"127.9.9.9:1", false, true},
		{"[::1]:1", false, true},
		{"0.0.0.0:1", false, false},
		{":1", false, false},
		{"localhost:1", false, false},
		{"192.168.0.2:1", false, false},
		{"0.0.0.0:1", true, true},
		{":1", true, true},
		{"no-port", true, false},
	} {
		if err := CheckTCPAddress(tc.addr, tc.tls); (err == nil) != tc.ok {
			t.Errorf("%s tls=%v: %v", tc.addr, tc.tls, err)
		}
	}
	log := slog.New(slog.DiscardHandler)
	if _, err := ListenTCP("127.0.0.1:0", "/nonexistent", "", log); err == nil {
		t.Error("certificate without key must fail")
	}
	if _, err := ListenTCP("127.0.0.1:0", "/nonexistent", "/nonexistent", log); err == nil {
		t.Error("missing files must fail")
	}
}

// The socket directory of a sidecar is a private directory inside a shared
// volume that everyone can write to.
func TestListenBelowASharedDirectory(t *testing.T) {
	path := sockPath(t, "private", "ner.sock")
	shared := filepath.Dir(filepath.Dir(path))
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	s, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}
