package ner

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
)

func TestResolveRefusesCacheUnderWritableParent(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	base := t.TempDir()
	open := filepath.Join(base, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	opts := testOpts(t, reg)
	opts.CacheDir = filepath.Join(open, "cache")
	if _, err := Resolve(context.Background(), m, opts); !errors.Is(err, ErrStorage) {
		t.Fatalf("cache below a world writable directory: err = %v, want ErrStorage", err)
	}
	// A symlink to such a place is resolved first and refused the same way.
	link := filepath.Join(base, "link")
	if err := os.Symlink(open, link); err != nil {
		t.Fatal(err)
	}
	opts.CacheDir = filepath.Join(link, "cache2")
	if _, err := Resolve(context.Background(), m, opts); !errors.Is(err, ErrStorage) {
		t.Fatalf("cache behind a symlink into a writable directory: err = %v, want ErrStorage", err)
	}
}

func TestResolveAllowsPrivateCacheUnderStickyDir(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	opts := testOpts(t, reg)
	// t.TempDir is below the sticky, world writable temp directory.
	if _, err := Resolve(context.Background(), m, opts); err != nil {
		t.Fatalf("private cache below a sticky directory: %v", err)
	}
	// With a mode other than 0700 the sticky exception does not apply.
	opts.CacheDir = filepath.Join(t.TempDir(), "loose")
	if err := os.Mkdir(opts.CacheDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(opts.CacheDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(context.Background(), m, opts); !errors.Is(err, ErrStorage) {
		t.Fatalf("0750 cache below a sticky directory: err = %v, want ErrStorage", err)
	}
}

func TestResolveReplacesSymlinkedModelDir(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	opts := testOpts(t, reg)
	res, err := Resolve(context.Background(), m, opts)
	if err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.RemoveAll(res.Dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, res.Dir); err != nil {
		t.Fatal(err)
	}
	if err := verifyDir(res.Dir, m); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("verifyDir on a symlink = %v, want ErrIntegrity", err)
	}
	res, err = Resolve(context.Background(), m, opts)
	if err != nil || !res.Downloaded {
		t.Fatalf("Resolve after the swap: %+v, %v", res, err)
	}
	if li, err := os.Lstat(res.Dir); err != nil || !li.IsDir() {
		t.Fatalf("model dir is not a real directory: %v", err)
	}
}

func TestVerifyDirRejectsUnexpectedDirectories(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	opts := testOpts(t, reg)
	res, err := Resolve(context.Background(), m, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(res.Dir, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := verifyDir(res.Dir, m); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("verifyDir with an empty extra directory = %v, want ErrIntegrity", err)
	}
}

func TestResolveRedirectDropsAuthorization(t *testing.T) {
	t.Parallel()
	files := testFiles()
	m, reg := newTestModel(t, "unused.invalid", files)
	m.Ref = reg.Host() + "/" + reg.Repo
	onnx := "sha256:" + layerHash(reg, "onnx/model.onnx")

	var cdnAuth atomic.Value
	var cdnHits atomic.Int64
	tamper := atomic.Bool{}
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnHits.Add(1)
		cdnAuth.Store(r.Header.Get("Authorization"))
		body := reg.Blob(onnx)
		if tamper.Load() {
			body = append([]byte(nil), body...)
			body[7] ^= 0xff
		}
		_, _ = w.Write(body)
	}))
	defer cdn.Close()
	reg.BlobHook = func(w http.ResponseWriter, r *http.Request, digest string, _ int) bool {
		if digest != onnx {
			return false
		}
		http.Redirect(w, r, cdn.URL+"/blob", http.StatusTemporaryRedirect)
		return true
	}

	opts := testOpts(t, reg)
	if _, err := Resolve(context.Background(), m, opts); err != nil {
		t.Fatalf("Resolve through a redirect: %v", err)
	}
	if cdnHits.Load() != 1 {
		t.Fatalf("cdn hits = %d, want 1", cdnHits.Load())
	}
	if got, _ := cdnAuth.Load().(string); got != "" {
		t.Errorf("the cdn received an Authorization header")
	}

	// The digest check still applies to what the other host serves.
	tamper.Store(true)
	opts = testOpts(t, reg)
	if _, err := Resolve(context.Background(), m, opts); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("Resolve with a tampered cdn blob = %v, want ErrIntegrity", err)
	}
	assertCacheEmpty(t, opts.CacheDir)
}

func TestRedirectPolicyDropsAuthorizationForSubdomainAndPort(t *testing.T) {
	t.Parallel()
	c := newHTTPClient(nil)
	first, err := http.NewRequest(http.MethodGet, "https://registry.example.com/v2/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	for target, wantKept := range map[string]bool{
		"https://registry.example.com/blob":     true,
		"https://cdn.registry.example.com/blob": false,
		"https://registry.example.com:8443/b":   false,
		"https://other.example.net/blob":        false,
	} {
		next, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		next.Header.Set("Authorization", "Bearer x")
		if err := c.CheckRedirect(next, []*http.Request{first}); err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		if kept := next.Header.Get("Authorization") != ""; kept != wantKept {
			t.Errorf("%s: header kept = %v, want %v", target, kept, wantKept)
		}
	}
	plain, _ := http.NewRequest(http.MethodGet, "http://registry.example.com/x", nil)
	if err := c.CheckRedirect(plain, []*http.Request{first}); err == nil {
		t.Error("redirect to http was allowed")
	}
}

func TestResolveStalledRegistryTimesOut(t *testing.T) {
	t.Parallel()
	stall := func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
		return true
	}
	tests := []struct {
		name string
		set  func(*nertest.Registry)
	}{
		{"manifest body", func(r *nertest.Registry) { r.ManifestHook = stall }},
		{"token", func(r *nertest.Registry) { r.TokenHook = stall }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, reg := newTestModel(t, "unused.invalid", testFiles())
			m.Ref = reg.Host() + "/" + reg.Repo
			tc.set(reg)
			opts := testOpts(t, reg)
			opts.Attempts = 2
			opts.OpTimeout = 150 * time.Millisecond
			done := make(chan error, 1)
			go func() {
				_, err := Resolve(context.Background(), m, opts)
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, ErrRegistry) {
					t.Fatalf("Resolve = %v, want ErrRegistry", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Resolve hung on a stalled registry")
			}
			assertCacheEmpty(t, opts.CacheDir)
		})
	}
}

func TestResolveConcurrentResolversShareOneDownload(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	opts := testOpts(t, reg)
	var wg sync.WaitGroup
	var downloads atomic.Int64
	errs := make(chan error, 6)
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := Resolve(context.Background(), m, opts)
			if err != nil {
				errs <- err
				return
			}
			if res.Downloaded {
				downloads.Add(1)
			}
			if err := verifyDir(res.Dir, m); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Resolve: %v", err)
	}
	if downloads.Load() != 1 {
		t.Errorf("%d resolvers downloaded, want exactly 1", downloads.Load())
	}
	if _, manifests, _ := reg.Requests(); manifests != 1 {
		t.Errorf("manifest requests = %d, want 1", manifests)
	}
}

func TestResolveReauthenticatesWhenTokenExpires(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	onnx := "sha256:" + layerHash(reg, "onnx/model.onnx")
	reg.BlobHook = func(w http.ResponseWriter, r *http.Request, digest string, attempt int) bool {
		if digest == onnx && attempt == 1 {
			reg.Unauthorized(w, r)
			return true
		}
		return false
	}
	if _, err := Resolve(context.Background(), m, testOpts(t, reg)); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if tokens, _, _ := reg.Requests(); tokens != 2 {
		t.Errorf("token requests = %d, want 2 (initial and after the expiry)", tokens)
	}
}

func TestResolveAcceptsUnquotedAndMultipleChallenges(t *testing.T) {
	t.Parallel()
	for name, challenge := range map[string][]string{
		"unquoted parameters":    {`Bearer realm=https://{HOST}/token,service=test`},
		"basic first, same line": {`Basic realm="x", Bearer realm="https://{HOST}/token",service="test"`},
		"separate header lines":  {`Basic realm="registry"`, `Bearer realm="https://{HOST}/token",service="test"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, reg := newTestModel(t, "unused.invalid", testFiles())
			m.Ref = reg.Host() + "/" + reg.Repo
			reg.Challenge = challenge
			if _, err := Resolve(context.Background(), m, testOpts(t, reg)); err != nil {
				t.Fatalf("Resolve: %v", err)
			}
		})
	}
}

func TestParseChallengesNoBearer(t *testing.T) {
	t.Parallel()
	got := parseChallenges([]string{`Basic realm="x"`})
	if len(got) != 1 || got[0].scheme != "Basic" || got[0].params["realm"] != "x" {
		t.Fatalf("parseChallenges = %+v", got)
	}
	c := &registryClient{host: "h", repo: "r", opTimeout: time.Second}
	if err := c.authenticate(context.Background(), []string{`Basic realm="x"`}); !errors.Is(err, ErrRegistry) {
		t.Fatalf("authenticate without Bearer = %v, want ErrRegistry", err)
	}
}

func TestManifestAcceptHeaderIncludesDockerType(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	var accept atomic.Value
	reg.ManifestHook = func(_ http.ResponseWriter, r *http.Request) bool {
		accept.Store(r.Header.Get("Accept"))
		return false
	}
	if _, err := Resolve(context.Background(), m, testOpts(t, reg)); err != nil {
		t.Fatal(err)
	}
	got, _ := accept.Load().(string)
	if !strings.Contains(got, mediaTypeManifest) || !strings.Contains(got, "application/vnd.docker.distribution.manifest.v2+json") {
		t.Errorf("Accept = %q", got)
	}
}

func TestValidRegistryPort(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]bool{
		"ghcr.io": true, "harbor.local:443": true, "a:1": true, "a:65535": true,
		"a:0": false, "a:65536": false, "a:99999": false, "a:": false,
	} {
		if got := ValidRegistry(host); got != want {
			t.Errorf("ValidRegistry(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestNewHTTPClientMinTLS12(t *testing.T) {
	t.Parallel()
	for _, in := range []*tls.Config{nil, {MinVersion: tls.VersionTLS10}} {
		tr, ok := newHTTPClient(in).Transport.(*http.Transport)
		if !ok || tr.TLSClientConfig.MinVersion < tls.VersionTLS12 {
			t.Errorf("min TLS version is below 1.2 for %v", in)
		}
	}
}

func TestCatalogReturnsDeepCopies(t *testing.T) {
	t.Parallel()
	a, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	wantFile, wantLabel := a[0].Files[0].Name, a[0].Labels[0]
	a[0].Files[0].Name = "changed"
	a[0].Labels[0] = "CHANGED"
	a[0].Digest = "changed"
	b, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if b[0].Files[0].Name != wantFile || b[0].Labels[0] != wantLabel || b[0].Digest == "changed" {
		t.Error("a change to a returned catalog is visible to the next caller")
	}
}

func TestRedirectKeepsAuthorizationDroppedOnLaterHops(t *testing.T) {
	t.Parallel()
	c := newHTTPClient(nil)
	first, _ := http.NewRequest(http.MethodGet, "https://registry.example.com/v2/x", nil)
	hop, _ := http.NewRequest(http.MethodGet, "https://cdn.example.net/b", nil)
	back, _ := http.NewRequest(http.MethodGet, "https://registry.example.com/back", nil)
	back.Header.Set("Authorization", "Bearer x")
	if err := c.CheckRedirect(back, []*http.Request{first, hop}); err != nil {
		t.Fatal(err)
	}
	if back.Header.Get("Authorization") != "" {
		t.Error("Authorization was sent again on a hop back to the registry host")
	}
}

func TestAuthenticateTriesBearerChallengesInOrder(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	reg.Challenge = []string{
		`Bearer realm="https://evil.example.net/token",service="x"`,
		`Bearer realm="https://{HOST}/token",service="test"`,
	}
	if _, err := Resolve(context.Background(), m, testOpts(t, reg)); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
}

func TestSupervisorStartAfterStopCreatesNoSocketDir(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "sock")
	s := NewSupervisor(SupervisorOptions{Binary: fakeHelper, SocketDir: dir, ModelDir: "/m", ModelKind: "tokcls"}, slog.New(slog.DiscardHandler))
	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); !errors.Is(err, errStopped) {
		t.Fatalf("Start after Stop = %v, want errStopped", err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("socket directory was created")
	}
}
