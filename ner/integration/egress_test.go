//go:build cgo && ORT

package integration

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// telemetryWindow is how long a ready helper has to keep running before its trace proves
// anything. ONNX Runtime ships with Microsoft's telemetry switched on: it
// queues a start event when its environment is created and its uploader first
// looks up the collector about 10 seconds later, then again every few
// seconds. A helper stopped earlier looks silent although it is not. The
// window is a timer inside the library, so it cannot be waited for by
// condition; the no-egress tests run in parallel and share it.
const telemetryWindow = 25 * time.Second

// The no-egress tests give the helper an explicit environment. It must never
// hold CI, GITHUB_ACTIONS or another variable that makes ONNX Runtime think it
// runs in a pipeline, because the runtime then switches telemetry off by
// itself, and it must never preset ORT_DISABLE_TELEMETRY to a true value: the
// helper has to do that.

// requireTracing returns unshare and strace, or skips (fails with
// NER_REQUIRE=1) the test.
func requireTracing(t *testing.T) (unshare, strace string) {
	t.Helper()
	unshare, err := exec.LookPath("unshare")
	strace, err2 := exec.LookPath("strace")
	if err != nil || err2 != nil {
		if os.Getenv("NER_REQUIRE") == "1" {
			t.Fatal("unshare and strace are required")
		}
		t.Skip("unshare or strace not installed")
	}
	if out, err := exec.Command(unshare, "-rn", "true").CombinedOutput(); err != nil {
		if os.Getenv("NER_REQUIRE") == "1" {
			t.Fatalf("unprivileged network namespaces unavailable: %v %s", err, out)
		}
		t.Skipf("unprivileged network namespaces unavailable: %v", err)
	}
	return unshare, strace
}

// waitUntil blocks until the deadline.
func waitUntil(deadline time.Time) {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	<-timer.C
}

// checkNoDeviceID fails when the runtime started to keep its telemetry device
// id below the home directory of the helper, in .cache/Microsoft. The managed
// helper runs with a umask that leaves such a directory unsearchable, so the
// id itself may be missing although the runtime tried.
func checkNoDeviceID(t *testing.T, home string) {
	t.Helper()
	_, err := os.Lstat(filepath.Join(home, ".cache", "Microsoft"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("telemetry state below the home directory: %v", err)
	}
}

// checkTrace fails on every internet socket in the trace of a stopped helper
// and on every telemetry line it printed.
func checkTrace(t *testing.T, traceFile, stderr string) {
	t.Helper()
	trace, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(trace), "\n")
	unixCalls, inetCalls := 0, 0
	for _, l := range lines {
		if strings.Contains(l, "AF_INET") {
			if inetCalls == 0 {
				t.Errorf("network call: %s", l)
			}
			inetCalls++
		}
		if strings.Contains(l, "AF_UNIX") {
			unixCalls++
		}
	}
	if inetCalls > 0 {
		t.Errorf("%d trace lines name AF_INET or AF_INET6", inetCalls)
	}
	if unixCalls == 0 {
		t.Fatalf("trace holds no socket calls at all, strace is not tracing: %d lines", len(lines))
	}
	for _, l := range strings.Split(stderr, "\n") {
		if strings.Contains(strings.ToLower(l), "telemetry") {
			t.Errorf("ONNX Runtime telemetry line: %s", l)
		}
	}
}

// TestNoEgress starts the helper as VoidLLM does in a fresh network namespace
// with strace recording every network system call. Inside the namespace any
// outbound connect fails, and the trace proves the helper does not even try:
// from start to a clean stop it only creates Unix sockets. Its environment asks
// for telemetry with ORT_DISABLE_TELEMETRY=0, and it has a writable home.
func TestNoEgress(t *testing.T) {
	t.Parallel()
	unshare, strace := requireTracing(t)
	traceFile := t.TempDir() + "/trace.txt"
	prefix := []string{unshare, "-rn", strace, "-f", "-qq", "-e", "trace=network", "-o", traceFile}
	// env sets the two for the helper alone; start gives it little else.
	home := t.TempDir()
	prefix = append(prefix, "env", "HOME="+home, "ORT_DISABLE_TELEMETRY=0")
	h := start(t, distil(t), prefix)
	ready := time.Now()
	found := h.detect([]string{"Frau Schwarzkopf aus München"}, nil, 0.5)
	if len(found) == 0 {
		t.Fatal("helper found nothing inside the network namespace")
	}
	waitUntil(ready.Add(telemetryWindow))
	h.detect([]string{"Frau Schwarzkopf aus München"}, nil, 0.5)
	h.stop()
	if h.exitErr != nil {
		t.Errorf("helper did not stop cleanly: %v", h.exitErr)
	}
	checkTrace(t, traceFile, h.stderr.String())
	checkNoDeviceID(t, home)
}
