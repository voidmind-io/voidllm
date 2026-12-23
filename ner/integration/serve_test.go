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
// test and returns its stderr and a function that stops it earlier.
func startServe(t *testing.T, env []string, args ...string) (*lockedBuffer, func()) {
	t.Helper()
	stderr := &lockedBuffer{}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = env
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &helper{t: t, cmd: cmd}
	t.Cleanup(h.stop)
	return stderr, h.stop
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
// fresh network namespace and records every network system call: it serves a
// Unix socket, loads the model and does not try to reach anything.
func TestNoEgressServe(t *testing.T) {
	unshare, err := exec.LookPath("unshare")
	strace, err2 := exec.LookPath("strace")
	if err != nil || err2 != nil || exec.Command(unshare, "-rn", "true").Run() != nil {
		if os.Getenv("NER_REQUIRE") == "1" {
			t.Fatal("unshare, strace and unprivileged network namespaces are required")
		}
		t.Skip("unshare, strace or network namespaces unavailable")
	}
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
	stderr, _ := startServe(t, serveEnv(),
		unshare, "-rn", strace, "-f", "-qq", "-e", "trace=network", "-o", trace,
		binary, "serve", "-socket", socket, "-data-dir", dir, "-model-dir", m.dir, "-onnx", m.onnx,
		"-ort-dir", ort, "-workers", "1", "-threads", "2")
	awaitLog(t, stderr, "model loaded", 3*time.Minute)

	h := &helper{t: t, stderr: stderr, client: &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}}
	status, body := h.post("Bearer "+token, detectBody{Texts: []string{"Frau Schwarzkopf"}})
	if status != http.StatusForbidden || string(body) != `{"error":"license_required"}` {
		t.Errorf("detect without license = %d %s", status, body)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "AF_UNIX") {
		t.Fatal("strace is not tracing")
	}
	if strings.Contains(string(data), "AF_INET") {
		t.Errorf("network calls: %s", data)
	}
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
	_, stop := startServe(t, serveEnv("HTTPS_PROXY="+proxy.URL, "HTTP_PROXY="+proxy.URL),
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
	stop()
	proxy.Close()
	for len(asked) > 0 {
		if got := <-asked; got != "CONNECT mirror.invalid:443" {
			t.Errorf("the helper asked for %q", got)
		}
	}
}
