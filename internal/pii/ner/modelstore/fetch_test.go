package modelstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
)

// testFiles is the content of the test model.
func testFiles() map[string][]byte {
	return map[string][]byte{
		"NOTICE.txt":      []byte("notice for the test model\n"),
		"config.json":     []byte(`{"model_type":"test"}`),
		"onnx/model.onnx": bytes.Repeat([]byte("onnx-weights-"), 4096),
	}
}

// newTestModel starts a registry for files and returns a catalog model for
// it. The model reference points at refHost.
func newTestModel(t *testing.T, refHost string, files map[string][]byte) (Model, *nertest.Registry) {
	t.Helper()
	const repo = "voidmind-io/models/test-model"
	reg := nertest.NewRegistry(t, repo, "test-model", "tokcls", files)
	m := Model{
		ID: "test-model", Ref: refHost + "/" + repo, Digest: reg.ManifestDigest, Kind: "tokcls",
		ONNXFile: "onnx/model.onnx", Labels: []string{"PERSON"}, License: "Apache-2.0", ModelSHA256: strings.Repeat("c", 64),
	}
	for _, l := range reg.Layers {
		m.Files = append(m.Files, ModelFile{Name: l.Name, SHA256: l.SHA256, Size: l.Size})
	}
	return m, reg
}

// opts returns fetch options for tests: fast retries, the test CA.
func testOpts(t *testing.T, reg *nertest.Registry) FetchOptions {
	t.Helper()
	return FetchOptions{
		CacheDir: filepath.Join(t.TempDir(), "cache"),
		Client:   newHTTPClient(reg.TLSConfig()),
		Log:      slog.New(slog.DiscardHandler),
		Attempts: 3,
		Backoff:  time.Millisecond,
	}
}

// assertCacheEmpty checks that the cache holds neither a model directory nor
// a temporary one.
func assertCacheEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read cache dir: %v", err)
	}
	var names []string
	for _, e := range entries {
		// The lock file of an entry stays behind by design.
		if !strings.HasPrefix(e.Name(), ".lock-") {
			names = append(names, e.Name())
		}
	}
	if len(names) != 0 {
		t.Fatalf("cache dir is not empty: %v", names)
	}
}

func TestResolveHappyPath(t *testing.T) {
	t.Parallel()
	files := testFiles()
	m, reg := newTestModel(t, "unused.invalid", files)
	m.Ref = reg.Host() + "/" + reg.Repo
	opts := testOpts(t, reg)

	res, err := Resolve(context.Background(), m, opts)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !res.Downloaded || res.ONNXFile != "onnx/model.onnx" || res.Kind != "tokcls" {
		t.Errorf("unexpected result %+v", res)
	}
	if want := filepath.Join(opts.CacheDir, "test-model@sha256-"+strings.TrimPrefix(m.Digest, "sha256:")); res.Dir != want {
		t.Errorf("Dir = %q, want %q", res.Dir, want)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(res.Dir, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("file %q: err=%v, content differs=%v", name, err, !bytes.Equal(got, want))
		}
	}
	entries, err := os.ReadDir(opts.CacheDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("cache dir entries = %v, err %v, want the model directory and its lock file", entries, err)
	}
	if info, err := os.Stat(opts.CacheDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("cache dir mode = %v, err %v, want 0700", info.Mode().Perm(), err)
	}
	if tokens, manifests, _ := reg.Requests(); tokens != 1 || manifests != 1 {
		t.Errorf("token calls = %d, manifest calls = %d, want 1 and 1", tokens, manifests)
	}
}

func TestResolveUsesVerifiedCacheWithoutNetwork(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	opts := testOpts(t, reg)
	if _, err := Resolve(context.Background(), m, opts); err != nil {
		t.Fatalf("first Resolve: %v", err)
	}
	_, manifestsBefore, blobsBefore := reg.Requests()

	res, err := Resolve(context.Background(), m, opts)
	if err != nil {
		t.Fatalf("second Resolve: %v", err)
	}
	if res.Downloaded {
		t.Error("second Resolve downloaded again")
	}
	if _, manifests, blobs := reg.Requests(); manifests != manifestsBefore || blobs != blobsBefore {
		t.Errorf("cache hit made registry requests: manifests %d->%d blobs %d->%d", manifestsBefore, manifests, blobsBefore, blobs)
	}
}

func TestResolveReverifiesCache(t *testing.T) {
	t.Parallel()
	files := testFiles()
	tests := []struct {
		name   string
		damage func(t *testing.T, dir string)
	}{
		{"flipped byte", func(t *testing.T, dir string) {
			p := filepath.Join(dir, "config.json")
			if err := os.Chmod(p, 0o600); err != nil {
				t.Fatal(err)
			}
			b := bytes.Clone(files["config.json"])
			b[3] ^= 0xff
			if err := os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"truncated", func(t *testing.T, dir string) {
			p := filepath.Join(dir, "onnx", "model.onnx")
			if err := os.Chmod(p, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(p, 10); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing file", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "NOTICE.txt")); err != nil {
				t.Fatal(err)
			}
		}},
		{"extra file", func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "extra.onnx_data"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink instead of file", func(t *testing.T, dir string) {
			p := filepath.Join(dir, "config.json")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/etc/hostname", p); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, reg := newTestModel(t, "unused.invalid", files)
			m.Ref = reg.Host() + "/" + reg.Repo
			opts := testOpts(t, reg)
			res, err := Resolve(context.Background(), m, opts)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			tc.damage(t, res.Dir)

			res, err = Resolve(context.Background(), m, opts)
			if err != nil {
				t.Fatalf("Resolve after damage: %v", err)
			}
			if !res.Downloaded {
				t.Error("damaged cache was used instead of fetched again")
			}
			if err := verifyDir(res.Dir, m); err != nil {
				t.Errorf("repaired directory does not verify: %v", err)
			}
		})
	}
}

func TestResolveWrongManifestDigest(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	// The registry serves a manifest that is valid but not the pinned one.
	other := bytes.Replace(reg.Manifest(), []byte(`"schemaVersion":2`), []byte(`"schemaVersion":2,"annotations":{"x":"y"}`), 1)
	reg.ManifestOverride = other
	opts := testOpts(t, reg)

	_, err := Resolve(context.Background(), m, opts)
	if !errors.Is(err, ErrIntegrity) {
		t.Fatalf("Resolve = %v, want ErrIntegrity", err)
	}
	if _, _, blobs := reg.Requests(); blobs != 0 {
		t.Errorf("blobs were requested (%d) although the manifest did not match", blobs)
	}
	assertCacheEmpty(t, opts.CacheDir)
}

func TestResolveWrongBlobDigest(t *testing.T) {
	t.Parallel()
	files := testFiles()
	m, reg := newTestModel(t, "unused.invalid", files)
	m.Ref = reg.Host() + "/" + reg.Repo
	var onnxDigest string
	for _, l := range reg.Layers {
		if l.Name == "onnx/model.onnx" {
			onnxDigest = "sha256:" + l.SHA256
		}
	}
	var served atomic.Int64
	reg.BlobHook = func(w http.ResponseWriter, _ *http.Request, digest string, _ int) bool {
		if digest != onnxDigest {
			return false
		}
		served.Add(1)
		bad := bytes.Clone(files["onnx/model.onnx"])
		bad[100] ^= 0xff
		_, _ = w.Write(bad)
		return true
	}
	opts := testOpts(t, reg)

	_, err := Resolve(context.Background(), m, opts)
	if !errors.Is(err, ErrIntegrity) {
		t.Fatalf("Resolve = %v, want ErrIntegrity", err)
	}
	if served.Load() != 1 {
		t.Errorf("tampered blob requested %d times, want 1 (integrity errors are not retried)", served.Load())
	}
	assertCacheEmpty(t, opts.CacheDir)
}

func TestResolveWrongFileHash(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	// The catalog expects another hash than the manifest layer carries.
	for i := range m.Files {
		if m.Files[i].Name == "config.json" {
			m.Files[i].SHA256 = strings.Repeat("0", 64)
		}
	}
	opts := testOpts(t, reg)

	_, err := Resolve(context.Background(), m, opts)
	if !errors.Is(err, ErrIntegrity) || !strings.Contains(err.Error(), "catalog hash") {
		t.Fatalf("Resolve = %v, want ErrIntegrity about the catalog hash", err)
	}
	if _, _, blobs := reg.Requests(); blobs > 1 {
		t.Errorf("%d blobs requested, want only the config blob at most", blobs)
	}
	assertCacheEmpty(t, opts.CacheDir)
}

func TestResolveRejectsUnknownAndDuplicateLayers(t *testing.T) {
	t.Parallel()
	files := testFiles()
	m, reg := newTestModel(t, "unused.invalid", files)
	m.Ref = reg.Host() + "/" + reg.Repo
	// A catalog without NOTICE.txt sees the layer as unknown.
	var trimmed []ModelFile
	for _, f := range m.Files {
		if f.Name != "NOTICE.txt" {
			trimmed = append(trimmed, f)
		}
	}
	m.Files = trimmed
	opts := testOpts(t, reg)
	if _, err := Resolve(context.Background(), m, opts); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("Resolve = %v, want ErrIntegrity", err)
	}
	assertCacheEmpty(t, opts.CacheDir)
}

func TestResolveOversizedFile(t *testing.T) {
	t.Parallel()
	t.Run("catalog size above the limit", func(t *testing.T) {
		t.Parallel()
		m, reg := newTestModel(t, "unused.invalid", testFiles())
		m.Ref = reg.Host() + "/" + reg.Repo
		opts := testOpts(t, reg)
		opts.MaxFileBytes = 1000
		if _, err := Resolve(context.Background(), m, opts); !errors.Is(err, ErrIntegrity) {
			t.Fatalf("Resolve = %v, want ErrIntegrity", err)
		}
		if tokens, manifests, blobs := reg.Requests(); tokens+manifests+blobs != 0 {
			t.Errorf("registry was contacted although the size limit already failed")
		}
		assertCacheEmpty(t, opts.CacheDir)
	})
	t.Run("registry sends more than the catalog size", func(t *testing.T) {
		t.Parallel()
		files := testFiles()
		m, reg := newTestModel(t, "unused.invalid", files)
		m.Ref = reg.Host() + "/" + reg.Repo
		reg.BlobHook = func(w http.ResponseWriter, _ *http.Request, digest string, _ int) bool {
			if digest != "sha256:"+layerHash(reg, "onnx/model.onnx") {
				return false
			}
			// No Content-Length: the registry streams an endless body.
			w.WriteHeader(http.StatusOK)
			chunk := bytes.Repeat([]byte("x"), 8192)
			for range 64 {
				if _, err := w.Write(chunk); err != nil {
					return true
				}
			}
			return true
		}
		opts := testOpts(t, reg)
		if _, err := Resolve(context.Background(), m, opts); !errors.Is(err, ErrIntegrity) {
			t.Fatalf("Resolve = %v, want ErrIntegrity", err)
		}
		assertCacheEmpty(t, opts.CacheDir)
	})
}

// layerHash returns the hash of a layer of reg by file name.
func layerHash(reg *nertest.Registry, name string) string {
	for _, l := range reg.Layers {
		if l.Name == name {
			return l.SHA256
		}
	}
	return ""
}

func TestResolveAbortedDownloadLeavesNothing(t *testing.T) {
	t.Parallel()
	files := testFiles()
	m, reg := newTestModel(t, "unused.invalid", files)
	m.Ref = reg.Host() + "/" + reg.Repo
	full := files["onnx/model.onnx"]
	var aborted atomic.Int64
	reg.BlobHook = func(w http.ResponseWriter, _ *http.Request, digest string, _ int) bool {
		if digest != "sha256:"+layerHash(reg, "onnx/model.onnx") {
			return false
		}
		aborted.Add(1)
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return true
		}
		_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: " + itoa(len(full)) + "\r\n\r\n")
		_, _ = rw.Write(full[:len(full)/2])
		_ = rw.Flush()
		_ = conn.Close()
		return true
	}
	opts := testOpts(t, reg)

	_, err := Resolve(context.Background(), m, opts)
	if !errors.Is(err, ErrRegistry) {
		t.Fatalf("Resolve = %v, want ErrRegistry", err)
	}
	if aborted.Load() != int64(opts.Attempts) {
		t.Errorf("blob attempts = %d, want %d", aborted.Load(), opts.Attempts)
	}
	assertCacheEmpty(t, opts.CacheDir)
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestResolveCanceledContextLeavesNothing(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	ctx, cancel := context.WithCancel(context.Background())
	reg.BlobHook = func(w http.ResponseWriter, _ *http.Request, _ string, _ int) bool {
		cancel()
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	opts := testOpts(t, reg)
	if _, err := Resolve(ctx, m, opts); err == nil {
		t.Fatal("Resolve succeeded with a canceled context")
	}
	assertCacheEmpty(t, opts.CacheDir)
}

func TestResolveRetriesServerErrors(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	reg.BlobHook = func(w http.ResponseWriter, _ *http.Request, digest string, attempt int) bool {
		if digest == "sha256:"+layerHash(reg, "config.json") && attempt == 1 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return true
		}
		return false
	}
	if _, err := Resolve(context.Background(), m, testOpts(t, reg)); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
}

func TestResolveMirrorHost(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "ghcr.io", testFiles())
	opts := testOpts(t, reg)
	opts.Registry = reg.Host()
	res, err := Resolve(context.Background(), m, opts)
	if err != nil {
		t.Fatalf("Resolve through mirror: %v", err)
	}
	if !res.Downloaded {
		t.Error("model was not downloaded")
	}
	if _, manifests, _ := reg.Requests(); manifests != 1 {
		t.Errorf("mirror saw %d manifest requests, want 1", manifests)
	}
}

func TestResolveInvalidMirrorHost(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "ghcr.io", testFiles())
	opts := testOpts(t, reg)
	for _, bad := range []string{"https://example.com", "example.com/path", "Example.COM", "a b"} {
		opts.Registry = bad
		if _, err := Resolve(context.Background(), m, opts); !errors.Is(err, ErrRegistry) {
			t.Errorf("registry %q: err = %v, want ErrRegistry", bad, err)
		}
	}
}

func TestResolveNotPublished(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Digest = ""
	opts := testOpts(t, reg)
	_, err := Resolve(context.Background(), m, opts)
	if !errors.Is(err, ErrNotPublished) || !strings.Contains(err.Error(), "model_dir") {
		t.Fatalf("Resolve = %v, want ErrNotPublished naming model_dir", err)
	}
	if _, err := os.Stat(opts.CacheDir); err == nil {
		t.Error("cache directory was created for an unpublished model")
	}
}

func TestResolveRejectsTokenRealmOnOtherHost(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	var tokenHits atomic.Int64
	evil := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tokenHits.Add(1)
		_, _ = w.Write([]byte(`{"token":"x"}`))
	}))
	defer evil.Close()
	front := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+evil.URL+`/token",service="x"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer front.Close()
	m.Ref = strings.TrimPrefix(front.URL, "https://") + "/" + reg.Repo
	opts := testOpts(t, reg)
	opts.Client = front.Client()
	if _, err := Resolve(context.Background(), m, opts); !errors.Is(err, ErrRegistry) {
		t.Fatalf("Resolve = %v, want ErrRegistry", err)
	}
	if tokenHits.Load() != 0 {
		t.Error("the client followed a token realm on another host")
	}
}

func TestResolveRefusesWritableCacheDir(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	opts := testOpts(t, reg)
	if err := os.MkdirAll(opts.CacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(opts.CacheDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(context.Background(), m, opts); !errors.Is(err, ErrStorage) {
		t.Fatalf("Resolve = %v, want ErrStorage", err)
	}
}

func TestCleanStaleTemp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old := filepath.Join(dir, tempDirPrefix+"old")
	fresh := filepath.Join(dir, tempDirPrefix+"fresh")
	for _, p := range []string{old, fresh} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * staleTempAge)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	cleanStaleTemp(dir, slog.New(slog.DiscardHandler))
	if _, err := os.Stat(old); err == nil {
		t.Error("stale temporary directory was kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh temporary directory was removed: %v", err)
	}
}

func TestMatchManifestRejectsHashMismatch(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	if _, _, err := matchManifest(m, reg.Manifest()); err != nil {
		t.Fatalf("matching manifest: %v", err)
	}
	m.Files[0].SHA256 = strings.Repeat("1", 64)
	if _, _, err := matchManifest(m, reg.Manifest()); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("matchManifest with a wrong catalog hash = %v, want ErrIntegrity", err)
	}
}

func TestVerifyDirLargeFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	content := bytes.Repeat([]byte{7}, 5<<20)
	if err := os.WriteFile(filepath.Join(dir, "model.onnx"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	m := Model{Files: []ModelFile{{Name: "model.onnx", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))}}}
	if err := verifyDir(dir, m); err != nil {
		t.Fatalf("verifyDir: %v", err)
	}
}

// Variables that turn this test binary into the client of
// TestProxyEnvironment.
const (
	proxyChildEnv = "VOIDLLM_NER_PROXY_CHILD"
	proxyModelEnv = "VOIDLLM_NER_PROXY_MODEL"
	proxyDirEnv   = "VOIDLLM_NER_PROXY_DIR"
	proxyCertEnv  = "VOIDLLM_NER_PROXY_CERT"
)

// TestProxyChild runs Resolve in a fresh process. http.ProxyFromEnvironment
// reads the environment once per process, so the proxy variables are tested
// in a child process that starts with them set.
func TestProxyChild(t *testing.T) {
	if os.Getenv(proxyChildEnv) == "" {
		t.Skip("only runs as the child of TestProxyEnvironment")
	}
	var m Model
	if err := json.Unmarshal([]byte(os.Getenv(proxyModelEnv)), &m); err != nil {
		t.Fatalf("decode model: %v", err)
	}
	cfg := trustPEM(t, os.Getenv(proxyCertEnv))
	_, err := Resolve(context.Background(), m, FetchOptions{
		CacheDir: os.Getenv(proxyDirEnv),
		Client:   newHTTPClient(cfg),
		Attempts: 1,
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
}

func TestProxyEnvironment(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "registry.test", testFiles())
	port := reg.Host()[strings.LastIndex(reg.Host(), ":")+1:]
	m.Ref = "registry.test:" + port + "/" + reg.Repo
	modelJSON, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}

	var connects atomic.Int64
	var wg sync.WaitGroup
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "connect only", http.StatusMethodNotAllowed)
			return
		}
		connects.Add(1)
		upstream, err := net.Dial("tcp", reg.Host())
		if err != nil {
			http.Error(w, "dial", http.StatusBadGateway)
			return
		}
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
		go func() { defer wg.Done(); _, _ = io.Copy(client, upstream); _ = client.Close() }()
	}))
	defer proxy.Close()
	defer wg.Wait()

	run := func(t *testing.T, env ...string) ([]byte, error) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestProxyChild$", "-test.v")
		cmd.Env = append([]string{
			"PATH=" + os.Getenv("PATH"),
			proxyChildEnv + "=1",
			proxyModelEnv + "=" + string(modelJSON),
			proxyDirEnv + "=" + filepath.Join(t.TempDir(), "cache"),
			proxyCertEnv + "=" + string(reg.CertPEM()),
		}, env...)
		return cmd.CombinedOutput()
	}

	t.Run("HTTPS_PROXY is used", func(t *testing.T) {
		before := connects.Load()
		out, err := run(t, "HTTPS_PROXY="+proxy.URL)
		if err != nil {
			t.Fatalf("child failed: %v\n%s", err, out)
		}
		if connects.Load() == before {
			t.Error("the registry was reached without the proxy")
		}
	})
	t.Run("NO_PROXY bypasses the proxy", func(t *testing.T) {
		before := connects.Load()
		// registry.test does not resolve, so a request that bypasses the
		// proxy cannot succeed; the point is that the proxy sees nothing.
		out, err := run(t, "HTTPS_PROXY="+proxy.URL, "NO_PROXY=registry.test")
		if err == nil {
			t.Fatalf("child succeeded although NO_PROXY excluded the registry\n%s", out)
		}
		if connects.Load() != before {
			t.Error("the proxy was used although NO_PROXY excluded the registry")
		}
	})
}

// trustPEM builds a client TLS config that trusts a PEM certificate.
func trustPEM(t *testing.T, certPEM string) *tls.Config {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(certPEM)) {
		t.Fatal("certificate is not valid PEM")
	}
	// The test certificate is issued for example.com.
	return &tls.Config{RootCAs: pool, ServerName: "example.com", MinVersion: tls.VersionTLS12}
}

// TestHashCheckTimeGLiNER logs how long the hash check of the large GLiNER
// model file takes. It only runs when NER_E2E_GLINER_DIR names a directory
// with the pinned files.
func TestHashCheckTimeGLiNER(t *testing.T) {
	glinerDir := os.Getenv("NER_E2E_GLINER_DIR")
	if glinerDir == "" {
		t.Skip("set NER_E2E_GLINER_DIR to time the hash check")
	}
	root, err := os.OpenRoot(glinerDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	g, err := LookupModel("gliner-multi-pii-v1")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range g.Files {
		if f.Name != g.ONNXFile {
			continue
		}
		start := time.Now()
		if err := verifyFile(root, f, make([]byte, 1<<20)); err != nil {
			t.Fatalf("verify gliner model: %v", err)
		}
		t.Logf("hash check of the GLiNER model file (%d bytes): %v", f.Size, time.Since(start))
	}
}
