//go:build cgo && ORT

package integration

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// serveEnv is the whole environment of a serve mode helper under test.
func serveEnv(extra ...string) []string {
	return append([]string{"PATH=" + os.Getenv("PATH"), "VOIDLLM_NER_TOKEN=" + token}, extra...)
}

// startServe starts the command in its own process group, stops it at the end of the
// test and returns it.
func startServe(t *testing.T, env []string, args ...string) *helper {
	t.Helper()
	stderr := &lockedBuffer{}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = env
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &helper{t: t, cmd: cmd, stderr: stderr}
	t.Cleanup(h.stop)
	return h
}

// awaitLog waits until the helper logged msg.
func awaitLog(t *testing.T, stderr *lockedBuffer, msg string, limit time.Duration) {
	t.Helper()
	deadline := time.After(limit)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		scanner := bufio.NewScanner(strings.NewReader(stderr.String()))
		for scanner.Scan() {
			if strings.Contains(scanner.Text(), msg) {
				return
			}
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("no log line %q: %s", msg, stderr.String())
		}
	}
}

// TestNoEgressServe runs serve mode without a license on a local model in a
// fresh network namespace and records every network system call until a clean
// stop: it serves a Unix socket, loads the model and does not try to reach
// anything. Its environment asks for telemetry with ORT_DISABLE_TELEMETRY=0,
// as a chart or an operator could, and the helper has to override it.
func TestNoEgressServe(t *testing.T) {
	t.Parallel()
	unshare, strace := requireTracing(t)
	m, ort := distil(t), need(t, "NER_ORT_DIR")
	dir, err := os.MkdirTemp("", "ner-serve-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Log(err)
		}
	})
	socket := filepath.Join(dir, "s", "ner.sock")
	trace := filepath.Join(dir, "trace.txt")
	// HOME is writable as in a container, where the runtime could keep its
	// telemetry queue.
	h := startServe(t, serveEnv("HOME="+dir, "ORT_DISABLE_TELEMETRY=0"),
		unshare, "-rn", strace, "-f", "-qq", "-e", "trace=network", "-o", trace,
		binary, "serve", "-socket", socket, "-data-dir", dir, "-model-dir", m.dir, "-onnx", m.onnx,
		"-ort-dir", ort, "-workers", "1", "-threads", "2")
	awaitLog(t, h.stderr, "model loaded", 3*time.Minute)
	ready := time.Now()
	h.client = &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}
	status, body := h.post("Bearer "+token, detectBody{Texts: []string{"Frau Schwarzkopf"}})
	if status != http.StatusForbidden || string(body) != `{"error":"license_required"}` {
		t.Errorf("detect without license = %d %s", status, body)
	}
	waitUntil(ready.Add(telemetryWindow))
	h.stop()
	if h.exitErr != nil {
		t.Errorf("helper did not stop cleanly: %v", h.exitErr)
	}
	checkTrace(t, trace, h.stderr.String())
	checkNoDeviceID(t, dir)
}

// TestServeDownloadGoesToTheRegistryOnly points the proxy of the helper at a
// recorder: the only connection it asks for is the configured registry.
func TestServeDownloadGoesToTheRegistryOnly(t *testing.T) {
	asked := make(chan string, 100)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case asked <- r.Method + " " + r.Host:
		default:
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	dir := t.TempDir()
	h := startServe(t, serveEnv("HTTPS_PROXY="+proxy.URL, "HTTP_PROXY="+proxy.URL),
		binary, "serve", "-listen", "127.0.0.1:0", "-data-dir", dir, "-registry", "mirror.invalid")
	select {
	case got := <-asked:
		if got != "CONNECT mirror.invalid:443" {
			t.Errorf("the helper asked for %q", got)
		}
	case <-time.After(time.Minute):
		t.Fatal("no download attempt")
	}
	// Everything the helper asks for until it has exited counts.
	h.stop()
	proxy.Close()
	for len(asked) > 0 {
		if got := <-asked; got != "CONNECT mirror.invalid:443" {
			t.Errorf("the helper asked for %q", got)
		}
	}
}
