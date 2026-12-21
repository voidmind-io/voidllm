package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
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

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "voidllm.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestResolveHealthPort(t *testing.T) {
	t.Setenv("VOIDLLM_CONFIG", "")
	t.Run("flag wins over the config file", func(t *testing.T) {
		cfg := writeConfig(t, "server:\n  proxy:\n    port: 9001\n")
		if got := resolveHealthPort(7000, cfg); got != 7000 {
			t.Errorf("got %d", got)
		}
	})
	t.Run("config path", func(t *testing.T) {
		cfg := writeConfig(t, "server:\n  proxy:\n    port: 9001\n")
		if got := resolveHealthPort(0, cfg); got != 9001 {
			t.Errorf("got %d", got)
		}
	})
	t.Run("VOIDLLM_CONFIG", func(t *testing.T) {
		t.Setenv("VOIDLLM_CONFIG", writeConfig(t, "server:\n  proxy:\n    port: 9002\n"))
		if got := resolveHealthPort(0, ""); got != 9002 {
			t.Errorf("got %d", got)
		}
	})
	t.Run("environment reference in the port", func(t *testing.T) {
		t.Setenv("HC_TEST_PORT", "9003")
		cfg := writeConfig(t, "server:\n  proxy:\n    port: ${HC_TEST_PORT}\n")
		if got := resolveHealthPort(0, cfg); got != 9003 {
			t.Errorf("got %d", got)
		}
	})
	t.Run("default value syntax", func(t *testing.T) {
		t.Setenv("HC_UNSET_PORT", "")
		cfg := writeConfig(t, "server:\n  proxy:\n    port: ${HC_UNSET_PORT:-9090}\n")
		if got := resolveHealthPort(0, cfg); got != 9090 {
			t.Errorf("got %d", got)
		}
	})
	t.Run("hex port like the server parses it", func(t *testing.T) {
		cfg := writeConfig(t, "server:\n  proxy:\n    port: 0x2382\n")
		if got := resolveHealthPort(0, cfg); got != 0x2382 {
			t.Errorf("got %d", got)
		}
	})
	t.Run("nothing else is validated", func(t *testing.T) {
		cfg := writeConfig(t, "settings:\n  license_file: /does/not/exist\n  encryption_key: \"\"\nserver:\n  proxy:\n    port: 9004\n")
		if got := resolveHealthPort(0, cfg); got != 9004 {
			t.Errorf("got %d", got)
		}
	})
	t.Run("fallbacks give 8080", func(t *testing.T) {
		for name, cfg := range map[string]string{
			"missing file": filepath.Join(t.TempDir(), "none.yaml"),
			"broken yaml":  writeConfig(t, "server: [\n"),
			"no port":      writeConfig(t, "server:\n  proxy: {}\n"),
			"bad port":     writeConfig(t, "server:\n  proxy:\n    port: abc\n"),
			"out of range": writeConfig(t, "server:\n  proxy:\n    port: 70000\n"),
		} {
			if got := resolveHealthPort(0, cfg); got != 8080 {
				t.Errorf("%s: got %d", name, got)
			}
		}
	})
}

func TestHealthcheckPortFlag(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("VOIDLLM_CONFIG", "")
	if err := healthcheck([]string{"-port", u.Port()}); err != nil {
		t.Fatalf("-port: %v", err)
	}
	cfg := writeConfig(t, "settings:\n  license_file: /missing\nserver:\n  proxy:\n    port: "+u.Port()+"\n")
	if err := healthcheck([]string{"-config", cfg}); err != nil {
		t.Fatalf("-config without encryption key or license: %v", err)
	}
}

func TestProbeHealthDoesNotFollowRedirects(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer redir.Close()
	if err := probeHealth(context.Background(), healthClient(), redir.URL+"/healthz"); err == nil {
		t.Fatal("a redirect must not count as healthy")
	}
}

func TestHealthcheckFailures(t *testing.T) {
	if err := healthcheck([]string{"extra"}); err == nil {
		t.Error("extra arg: want error")
	}
	if err := healthcheck([]string{"-bogus"}); err == nil {
		t.Error("bad flag: want error")
	}
	if err := healthcheck([]string{"-port", "70000"}); err == nil {
		t.Error("bad port: want error")
	}
	if err := healthcheck([]string{"-port", "1"}); err == nil {
		t.Error("nothing listening: want error")
	}
}
