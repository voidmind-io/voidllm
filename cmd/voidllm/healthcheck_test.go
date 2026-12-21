package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestProbeHealth(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ok.Close()
	if err := probeHealth(context.Background(), ok.Client(), ok.URL+"/healthz"); err != nil {
		t.Fatalf("healthy server: %v", err)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer bad.Close()
	if err := probeHealth(context.Background(), bad.Client(), bad.URL+"/healthz"); err == nil {
		t.Fatal("503 must be unhealthy")
	}

	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := probeHealth(ctx, slow.Client(), slow.URL+"/healthz"); err == nil {
		t.Fatal("timeout must be unhealthy")
	}
}

func TestHealthURL(t *testing.T) {
	if got := healthURL(9090); got != "http://127.0.0.1:9090/healthz" {
		t.Errorf("healthURL = %q", got)
	}
}

func TestHealthcheckResolvesPortFromConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := strconv.Atoi(u.Port()); err != nil {
		t.Fatal(err)
	}
	// The probe targets 127.0.0.1; httptest listens there.
	cfgPath := filepath.Join(t.TempDir(), "voidllm.yaml")
	body := "server:\n  proxy:\n    port: " + u.Port() + "\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VOIDLLM_ENCRYPTION_KEY", strings.Repeat("a", 32))
	if err := healthcheck([]string{"-config", cfgPath}); err != nil {
		t.Fatalf("healthcheck: %v", err)
	}
}

func TestHealthcheckFailures(t *testing.T) {
	if err := healthcheck([]string{"-config", filepath.Join(t.TempDir(), "missing.yaml")}); err == nil {
		t.Error("missing config: want error")
	}
	if err := healthcheck([]string{"extra"}); err == nil {
		t.Error("extra arg: want error")
	}
	if err := healthcheck([]string{"-bogus"}); err == nil {
		t.Error("bad flag: want error")
	}
}
