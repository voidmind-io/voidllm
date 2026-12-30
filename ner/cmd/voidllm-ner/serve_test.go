// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/internal/recovery"
	"github.com/voidmind-io/voidllm/ner/internal/labels"
	"github.com/voidmind-io/voidllm/ner/internal/model"
	"github.com/voidmind-io/voidllm/ner/internal/spans"
	"github.com/voidmind-io/voidllm/ner/internal/state"
)

const testToken = "serve-test-token-0123456789abcdef"

// wait bounds every wait for an event. Reaching it is a failure.
const wait = 4 * time.Second

type detector struct{ closed atomic.Bool }

func (d *detector) Detect(context.Context, []string, []string, float64) ([]spans.Span, error) {
	return nil, nil
}

func (d *detector) Close() error { d.closed.Store(true); return nil }

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fixture is the setup of one serve run. Change the fields before start.
type fixture struct {
	t    *testing.T
	env  map[string]string
	args []string
	deps serveDeps
	logs *safeBuffer
	det  *detector
	// opened receives the config the model was opened with; the open waits
	// for release.
	opened  chan model.Config
	release chan struct{}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	// serve sets the umask for the whole process.
	old := syscall.Umask(0o022)
	syscall.Umask(old)
	t.Cleanup(func() { syscall.Umask(old) })

	f := &fixture{
		t:       t,
		env:     map[string]string{tokenEnv: testToken},
		logs:    &safeBuffer{},
		det:     &detector{},
		opened:  make(chan model.Config, 1),
		release: make(chan struct{}),
	}
	f.args = []string{"-data-dir", t.TempDir()}
	f.deps = serveDeps{
		lookupEnv: func(k string) string { return f.env[k] },
		open: func(ctx context.Context, cfg model.Config) (*model.Loaded, error) {
			f.opened <- cfg
			select {
			case <-f.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &model.Loaded{Detector: f.det, ID: cfg.Name + "@sha256:abc", SHA256: "abc", Labels: labels.NewSet(labels.Person)}, nil
		},
		resolve: func(_ context.Context, m modelstore.Model, o modelstore.FetchOptions) (modelstore.ResolvedModel, error) {
			return modelstore.ResolvedModel{ID: m.ID, Dir: filepath.Join(o.CacheDir, m.ID), ONNXFile: m.ONNXFile, Kind: m.Kind, ModelSHA256: m.ModelSHA256}, nil
		},
		check: func(context.Context, string, model.Device, int) error {
			return errors.New("the gpu check ran without device cuda")
		},
		modelBackoff: time.Millisecond,
		modelAlarm:   time.Hour,
		loadDrain:    time.Second,
	}
	f.deps.license.ServerURL = "http://127.0.0.1:1"
	f.deps.license.InitialDelay = time.Millisecond
	f.deps.license.ActivationDelay = time.Millisecond
	return f
}

type running struct {
	addr   net.Addr
	cancel context.CancelFunc
	done   chan error
}

func (f *fixture) start() *running {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	addr := make(chan net.Addr, 1)
	f.deps.onListen = func(a net.Addr) { addr <- a }
	r := &running{cancel: cancel, done: make(chan error, 1)}
	log := slog.New(slog.NewJSONHandler(f.logs, nil))
	go func() { r.done <- serve(ctx, f.args, f.deps, log) }()
	select {
	case r.addr = <-addr:
	case err := <-r.done:
		f.t.Fatalf("serve ended: %v", err)
	case <-time.After(wait):
		f.t.Fatal("serve did not listen")
	}
	f.t.Cleanup(func() { r.stop(f.t) })
	return r
}

func (r *running) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	select {
	case err, ok := <-r.done:
		if ok {
			if err != nil {
				t.Errorf("serve: %v", err)
			}
			close(r.done)
		}
	case <-time.After(wait):
		t.Error("serve did not stop")
	}
}

func socketClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}}}
}

func call(t *testing.T, c *http.Client, method, url, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(`{"texts":["x"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// until repeats a request until it is answered with the wanted status.
func until(t *testing.T, c *http.Client, url string, status int) string {
	t.Helper()
	deadline := time.After(wait)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		code, body := call(t, c, http.MethodGet, url, "")
		if code == status {
			return body
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("status %d %s, want %d", code, body, status)
		}
	}
}

func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ns")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func licenseKey(t *testing.T, features ...string) string {
	t.Helper()
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	return licensetest.SignTestJWT(t, priv, licensetest.NewEnterpriseClaims(features))
}

func TestServeWithoutLicense(t *testing.T) {
	f := newFixture(t)
	sock := filepath.Join(socketDir(t), "s", "ner.sock")
	f.args = append(f.args, "-socket", sock)
	r := f.start()
	c := socketClient(sock)
	if code, _ := call(t, c, http.MethodGet, "http://ner/healthz", ""); code != 200 {
		t.Errorf("healthz = %d", code)
	}
	if code, body := call(t, c, http.MethodGet, "http://ner/readyz", ""); code != 503 || body != `{"status":"license_required"}` {
		t.Errorf("readyz = %d %s", code, body)
	}
	if code, body := call(t, c, http.MethodPost, "http://ner/v1/detect", testToken); code != 403 || body != `{"error":"license_required"}` {
		t.Errorf("detect = %d %s", code, body)
	}
	if err := runHealthcheck(nil, func(k string) string { return map[string]string{"VOIDLLM_NER_SOCKET": sock}[k] }); err != nil {
		t.Errorf("healthcheck: %v", err)
	}
	// The model is loaded all the same, so a license takes effect at once.
	select {
	case cfg := <-f.opened:
		if cfg.ExpectSHA256 == "" || cfg.Name != modelstore.DefaultModelID {
			t.Errorf("config = %+v", cfg)
		}
	case <-time.After(wait):
		t.Fatal("model not opened")
	}
	close(f.release)
	r.stop(t)
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("socket left behind: %v", err)
	}
}

func TestServeLicensed(t *testing.T) {
	f := newFixture(t)
	key := licenseKey(t, license.FeatureSSOOIDC)
	f.env[licenseEnv] = key
	f.args = append(f.args, "-listen", "127.0.0.1:0")
	r := f.start()
	url := "http://" + r.addr.String()
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	if body := until(t, c, url+"/readyz", 503); body != `{"status":"loading"}` {
		t.Errorf("readyz = %s", body)
	}
	close(f.release)
	body := until(t, c, url+"/readyz", 200)
	if !strings.Contains(body, `"model":"`+modelstore.DefaultModelID+`@sha256:abc"`) {
		t.Errorf("readyz = %s", body)
	}
	if code, body := call(t, c, http.MethodPost, url+"/v1/detect", testToken); code != 200 {
		t.Errorf("detect = %d %s", code, body)
	}
	if code, _ := call(t, c, http.MethodPost, url+"/v1/detect", testToken+"x"); code != 401 {
		t.Errorf("wrong token = %d", code)
	}
	if err := runHealthcheck([]string{"-listen", r.addr.String()}, func(string) string { return "" }); err != nil {
		t.Errorf("healthcheck: %v", err)
	}
	r.stop(t)
	if !f.det.closed.Load() {
		t.Error("model not closed")
	}
	for name, secret := range map[string]string{"token": testToken, "key": key} {
		if strings.Contains(f.logs.String(), secret) {
			t.Errorf("%s was logged", name)
		}
	}
}

func TestServeTLSFromFiles(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"voidllm-ner"}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cert := write("tls.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	key := write("tls.key", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	delete(f.env, tokenEnv)
	f.env["VOIDLLM_NER_TOKEN_FILE"] = write("token", []byte(testToken+"\n"))
	f.env["VOIDLLM_NER_TLS_CERT"], f.env["VOIDLLM_NER_TLS_KEY"] = cert, key
	f.env["VOIDLLM_NER_LISTEN"] = "0.0.0.0:0"
	r := f.start()
	_, port, err := net.SplitHostPort(r.addr.String())
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool.AddCert(parsed)
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "voidllm-ner"}}}
	if code, _ := call(t, c, http.MethodGet, "https://127.0.0.1:"+port+"/healthz", ""); code != 200 {
		t.Errorf("healthz = %d", code)
	}
	env := map[string]string{"VOIDLLM_NER_LISTEN": "0.0.0.0:" + port, "VOIDLLM_NER_TLS_CERT": cert}
	if err := runHealthcheck(nil, func(k string) string { return env[k] }); err != nil {
		t.Errorf("healthcheck: %v", err)
	}
}

func TestServeRefusesToStart(t *testing.T) {
	short := strings.Repeat("a", minServeTokenLength-1)
	for name, change := range map[string]func(*fixture){
		"no token":             func(f *fixture) { delete(f.env, tokenEnv) },
		"short token":          func(f *fixture) { f.env[tokenEnv] = short },
		"token and token file": func(f *fixture) { f.args = append(f.args, "-token-file", "/dev/null") },
		"license and file": func(f *fixture) {
			f.env[licenseEnv] = "x"
			f.args = append(f.args, "-license-file", "/dev/null")
		},
		"unreadable license file": func(f *fixture) { f.args = append(f.args, "-license-file", "/") },
		"unknown model":           func(f *fixture) { f.args = append(f.args, "-model", "nope") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.args = append(f.args, "-listen", "127.0.0.1:0")
			change(f)
			ctx, cancel := context.WithTimeout(context.Background(), wait)
			defer cancel()
			err := serve(ctx, f.args, f.deps, slog.New(slog.DiscardHandler))
			if err == nil {
				t.Fatal("want error")
			}
			if strings.Contains(err.Error(), short) {
				t.Error("the error holds the token")
			}
		})
	}
}

func TestModelIsRetriedWhileProbesAnswer(t *testing.T) {
	f := newFixture(t)
	var attempts atomic.Int32
	ok := f.deps.resolve
	f.deps.resolve = func(ctx context.Context, m modelstore.Model, o modelstore.FetchOptions) (modelstore.ResolvedModel, error) {
		if o.Registry != "mirror.example:5000" || !o.SharedParents || filepath.Base(o.CacheDir) != "models" {
			t.Errorf("options = %+v", o)
		}
		if attempts.Add(1) < 3 {
			return modelstore.ResolvedModel{}, fmt.Errorf("%w: down", modelstore.ErrRegistry)
		}
		return ok(ctx, m, o)
	}
	// Every attempt after the first waits until the test has probed.
	entered, resume := make(chan int32), make(chan struct{})
	flaky := f.deps.resolve
	f.deps.resolve = func(ctx context.Context, m modelstore.Model, o modelstore.FetchOptions) (modelstore.ResolvedModel, error) {
		if n := attempts.Load(); n > 0 {
			select {
			case entered <- n:
				<-resume
			case <-ctx.Done():
				return modelstore.ResolvedModel{}, ctx.Err()
			}
		}
		return flaky(ctx, m, o)
	}
	f.env[licenseEnv] = licenseKey(t, license.FeatureSSOOIDC)
	f.args = append(f.args, "-listen", "127.0.0.1:0", "-registry", "mirror.example:5000")
	r := f.start()
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: wait}
	url := "http://" + r.addr.String()
	for retry := 1; retry <= 2; retry++ {
		select {
		case <-entered:
		case <-time.After(wait):
			t.Fatal("the model was not fetched again")
		}
		if code, _ := call(t, c, http.MethodGet, url+"/healthz", ""); code != 200 {
			t.Errorf("healthz during retry %d = %d", retry, code)
		}
		if code, body := call(t, c, http.MethodGet, url+"/readyz", ""); code != 503 || body != `{"status":"loading"}` {
			t.Errorf("readyz during retry %d = %d %s", retry, code, body)
		}
		if code, body := call(t, c, http.MethodPost, url+"/v1/detect", testToken); code != 503 || body != `{"error":"loading"}` {
			t.Errorf("detect during retry %d = %d %s", retry, code, body)
		}
		resume <- struct{}{}
	}
	select {
	case <-f.opened:
	case <-time.After(wait):
		t.Fatal("model not opened after the registry came back")
	}
	if strings.Contains(f.logs.String(), `"level":"ERROR"`) {
		t.Errorf("a short outage is not an error: %s", f.logs)
	}
}

func TestLongModelOutageIsAnError(t *testing.T) {
	f := newFixture(t)
	attempts := make(chan struct{}, 100)
	f.deps.resolve = func(context.Context, modelstore.Model, modelstore.FetchOptions) (modelstore.ResolvedModel, error) {
		select {
		case attempts <- struct{}{}:
		default:
		}
		return modelstore.ResolvedModel{}, modelstore.ErrRegistry
	}
	f.deps.modelAlarm = 0
	f.args = append(f.args, "-listen", "127.0.0.1:0")
	r := f.start()
	for range 2 {
		select {
		case <-attempts:
		case <-time.After(wait):
			t.Fatal("no retry")
		}
	}
	r.stop(t)
	if !strings.Contains(f.logs.String(), `"level":"ERROR","msg":"model is not available yet, trying again"`) {
		t.Errorf("log = %s", f.logs)
	}
}

func TestStopDuringAnUninterruptibleLoadIsClean(t *testing.T) {
	f := newFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.deps.open = func(context.Context, model.Config) (*model.Loaded, error) {
		close(entered)
		<-release
		return nil, errors.New("finished too late")
	}
	f.deps.loadDrain = 10 * time.Millisecond
	f.args = append(f.args, "-listen", "127.0.0.1:0")
	r := f.start()
	select {
	case <-entered:
	case <-time.After(wait):
		t.Fatal("model not opened")
	}
	r.stop(t) // fails the test when serve returns an error
	if !strings.Contains(f.logs.String(), "abandoning it") {
		t.Errorf("log = %s", f.logs)
	}
}

func TestStopAfterTheDownloadDoesNotOpenTheModel(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	resolve := f.deps.resolve
	f.deps.resolve = func(c context.Context, m modelstore.Model, o modelstore.FetchOptions) (modelstore.ResolvedModel, error) {
		cancel()
		return resolve(c, m, o)
	}
	f.args = append(f.args, "-listen", "127.0.0.1:0")
	if err := serve(ctx, f.args, f.deps, slog.New(slog.DiscardHandler)); err != nil {
		t.Errorf("serve: %v", err)
	}
	if len(f.opened) != 0 {
		t.Error("the model was opened after the stop")
	}
}

func TestLicenseFileIsReadAgain(t *testing.T) {
	f := newFixture(t)
	close(f.release)
	key := licenseKey(t, license.FeatureSSOOIDC)
	file := filepath.Join(t.TempDir(), "license")
	f.deps.license.CheckInterval = 5 * time.Millisecond
	f.args = append(f.args, "-listen", "127.0.0.1:0", "-license-file", file)
	r := f.start()
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: wait}
	url := "http://" + r.addr.String() + "/readyz"
	if code, body := call(t, c, http.MethodGet, url, ""); code != 503 || body != `{"status":"license_required"}` {
		t.Fatalf("readyz without the file = %d %s", code, body)
	}
	if err := os.WriteFile(file, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	until(t, c, url, 200)
	r.stop(t)
	if strings.Contains(f.logs.String(), key) {
		t.Error("the license key was logged")
	}
}

func TestRestrictDir(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o770); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	mode := func() os.FileMode {
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	if err := restrictDir(link); err == nil || mode() != 0o770 {
		t.Errorf("a symlink was followed: %v, mode %o", err, mode())
	}
	if err := restrictDir(target); err != nil || mode() != 0o700 {
		t.Errorf("restrictDir: %v, mode %o", err, mode())
	}
}

func TestPermanentModelFailureEndsServe(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"not writable": {fmt.Errorf("%w: mkdir", modelstore.ErrStorage), "can write to"},
		"wrong hash":   {modelstore.ErrIntegrity, "integrity"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.deps.resolve = func(context.Context, modelstore.Model, modelstore.FetchOptions) (modelstore.ResolvedModel, error) {
				return modelstore.ResolvedModel{}, tc.err
			}
			f.args = append(f.args, "-listen", "127.0.0.1:0")
			ctx, cancel := context.WithTimeout(context.Background(), wait)
			defer cancel()
			err := serve(ctx, f.args, f.deps, slog.New(slog.DiscardHandler))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// A model load that fails without a result ends the helper with an error.
func TestModelLoadRecovers(t *testing.T) {
	f := newFixture(t)
	f.deps.open = func(context.Context, model.Config) (*model.Loaded, error) { panic("content") }
	f.args = append(f.args, "-listen", "127.0.0.1:0")
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	logs := &safeBuffer{}
	err := serve(ctx, f.args, f.deps, slog.New(slog.NewJSONHandler(logs, nil)))
	if !errors.Is(err, recovery.ErrRecovered) {
		t.Fatalf("err = %v, want ErrRecovered", err)
	}
	got := logs.String()
	if !strings.Contains(got, `"place":"ner.model_load"`) || strings.Contains(got, "content") {
		t.Errorf("logs = %s", got)
	}
}

func TestLocalModelDirectory(t *testing.T) {
	f := newFixture(t)
	f.deps.resolve = nil // must not be called
	f.args = append(f.args, "-listen", "127.0.0.1:0", "-model-dir", "/models/m", "-onnx", "a.onnx")
	f.env["VOIDLLM_NER_EXPECT_MODEL_SHA"] = strings.Repeat("a", 64)
	f.start()
	select {
	case cfg := <-f.opened:
		if cfg.Dir != "/models/m" || cfg.ONNX != "a.onnx" || cfg.Kind != model.KindTokCls || cfg.ExpectSHA256 == "" {
			t.Errorf("config = %+v", cfg)
		}
	case <-time.After(wait):
		t.Fatal("model not opened")
	}
}

func TestServeFlags(t *testing.T) {
	none := func(string) string { return "" }
	for name, args := range map[string][]string{
		"no listener":             {},
		"two listeners":           {"-socket", "/s", "-listen", "127.0.0.1:1"},
		"plain public TCP":        {"-listen", "0.0.0.0:8443"},
		"plain host name":         {"-listen", "localhost:8443"},
		"cert without key":        {"-listen", "0.0.0.0:8443", "-tls-cert", "/c"},
		"TLS on a socket":         {"-socket", "/s", "-tls-cert", "/c", "-tls-key", "/k"},
		"two models":              {"-socket", "/s", "-model", "x", "-model-dir", "/m"},
		"catalog with onnx":       {"-socket", "/s", "-onnx", "a"},
		"catalog with chunking":   {"-socket", "/s", "-chunk-tokens", "100"},
		"registry with a scheme":  {"-socket", "/s", "-registry", "https://x"},
		"relative data dir":       {"-socket", "/s", "-data-dir", "data"},
		"no workers":              {"-socket", "/s", "-workers", "0"},
		"parent pid is not known": {"-socket", "/s", "-parent-pid", "1"},
		"extra argument":          {"-socket", "/s", "x"},
	} {
		if _, err := parseServeFlags(args, none); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	env := map[string]string{"VOIDLLM_NER_SOCKET": "/env.sock", "VOIDLLM_NER_WORKERS": "2", "VOIDLLM_NER_TIMEOUT": "7s"}
	o, err := parseServeFlags([]string{"-workers", "3"}, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if o.socket != "/env.sock" || o.cfg.Workers != 3 || o.maxInflight != 12 || o.timeout != 7*time.Second || o.dataDir != "/data" || o.modelID != modelstore.DefaultModelID {
		t.Errorf("options = %+v", o)
	}
	env["VOIDLLM_NER_WORKERS"] = "many"
	if _, err := parseServeFlags(nil, func(k string) string { return env[k] }); err == nil || !strings.Contains(err.Error(), "VOIDLLM_NER_WORKERS") {
		t.Errorf("err = %v", err)
	}
}

func TestHealthcheckFailures(t *testing.T) {
	none := func(string) string { return "" }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	ok := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer ok.Close()
	redirect := httptest.NewServer(http.RedirectHandler(ok.URL, http.StatusFound))
	defer redirect.Close()
	for name, args := range map[string][]string{
		"redirect":         {"-listen", strings.TrimPrefix(redirect.URL, "http://")},
		"nothing to check": {},
		"both":             {"-socket", "/s", "-listen", ":1"},
		"no such socket":   {"-socket", "/nonexistent.sock"},
		"not healthy":      {"-listen", strings.TrimPrefix(srv.URL, "http://")},
	} {
		if err := runHealthcheck(args, none); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestDispatch(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.DiscardHandler)
	if err := dispatch([]string{"version"}, &out, log); err != nil || out.String() != version+"\n" {
		t.Errorf("version = %q, %v", out.String(), err)
	}
	if err := dispatch([]string{"version", "extra"}, &out, log); err == nil {
		t.Error("version with an argument must fail")
	}
	// Anything else is the invocation by VoidLLM, which takes no arguments
	// without a flag name.
	if err := dispatch([]string{"unknown"}, &out, log); err == nil || !strings.Contains(err.Error(), "unexpected arguments") {
		t.Errorf("err = %v", err)
	}
	if err := dispatch(nil, &out, log); err == nil || !strings.Contains(err.Error(), "-socket and -model-dir are required") {
		t.Errorf("err = %v", err)
	}
}

func TestRegistryReasonHidesNetworkDetails(t *testing.T) {
	dial := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("proxy.internal:3128 refused")}
	if got := registryReason(fmt.Errorf("%w: %w", modelstore.ErrRegistry, dial)); strings.Contains(got, "proxy") || got == "" {
		t.Errorf("reason = %q", got)
	}
	status := fmt.Errorf("%w: status 404", modelstore.ErrRegistry)
	if got := registryReason(status); got != status.Error() {
		t.Errorf("reason = %q", got)
	}
}

// A helper stopped while it waits for the state of the one it replaces ends
// cleanly and starts nothing.
func TestServeStoppedWhileWaitingForTheState(t *testing.T) {
	for name, release := range map[string]bool{"lock still held": false, "lock released at the same moment": true} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.args = append(f.args, "-listen", "127.0.0.1:0")
			dir := f.args[1]
			old := state.Open(context.Background(), dir, slog.New(slog.DiscardHandler))
			defer func() {
				if err := old.Close(); err != nil {
					t.Error(err)
				}
			}()
			f.deps.onListen = func(net.Addr) { t.Error("served") }
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- serve(ctx, f.args, f.deps, slog.New(slog.NewJSONHandler(f.logs, nil))) }()
			tick := time.NewTicker(5 * time.Millisecond)
			defer tick.Stop()
			deadline := time.After(wait)
			for !strings.Contains(f.logs.String(), "waiting for it") {
				select {
				case <-tick.C:
				case err := <-done:
					t.Fatalf("serve ended: %v", err)
				case <-deadline:
					t.Fatal("serve did not wait for the lock")
				}
			}
			cancel()
			if release {
				if err := old.Close(); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("serve: %v", err)
				}
			case <-time.After(wait):
				t.Fatal("serve did not stop")
			}
			if len(f.opened) != 0 {
				t.Error("the model load was started")
			}
			if _, err := os.Stat(filepath.Join(dir, state.FileName)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("state was written: %v", err)
			}
		})
	}
}
