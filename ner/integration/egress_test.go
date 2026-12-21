//go:build cgo && ORT

package integration

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestNoEgress starts the helper in a fresh network namespace with strace
// recording every network system call. Inside the namespace any outbound
// connect fails, and the trace proves the helper does not even try: it may
// only create Unix sockets. The ORT telemetry behaviour is checked through
// the same trace and the log output.
func TestNoEgress(t *testing.T) {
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
	traceFile := t.TempDir() + "/trace.txt"
	prefix := []string{unshare, "-rn", strace, "-f", "-qq", "-e", "trace=network", "-o", traceFile}
	h := start(t, distil(t), prefix)
	found := h.detect([]string{"Frau Schwarzkopf aus München"}, nil, 0.5)
	if len(found) == 0 {
		t.Fatal("helper found nothing inside the network namespace")
	}
	h.stop()
	trace, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(trace), "\n")
	unixCalls := 0
	for _, l := range lines {
		if strings.Contains(l, "AF_INET") || strings.Contains(l, "AF_INET6") {
			t.Errorf("network call: %s", l)
		}
		if strings.Contains(l, "AF_UNIX") {
			unixCalls++
		}
	}
	if unixCalls == 0 {
		t.Fatalf("trace holds no socket calls at all, strace is not tracing: %d lines", len(lines))
	}
	t.Logf("strace recorded %d network calls, %d of them on AF_UNIX, none on AF_INET/AF_INET6", len(lines)-1, unixCalls)
	for _, l := range strings.Split(h.stderr.String(), "\n") {
		if strings.Contains(strings.ToLower(l), "telemetry") {
			t.Logf("ORT telemetry line (local only, no network call was made): %s", l)
		}
	}
}
