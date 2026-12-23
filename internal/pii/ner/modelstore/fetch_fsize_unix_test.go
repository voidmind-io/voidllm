//go:build unix

package modelstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// fsizeChildEnv turns this test binary into a process with a tiny file size
// limit, in which every large write fails like a full disk.
const fsizeChildEnv = "VOIDLLM_NER_FSIZE_CHILD"

func TestFullDiskChild(t *testing.T) {
	if os.Getenv(fsizeChildEnv) == "" {
		t.Skip("only runs as the child of TestLocalWriteErrorIsTerminal")
	}
	signal.Ignore(syscall.SIGXFSZ)
	var m Model
	if err := json.Unmarshal([]byte(os.Getenv(proxyModelEnv)), &m); err != nil {
		t.Fatal(err)
	}
	var orig syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &orig); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 4096, Max: orig.Max}); err != nil {
		t.Fatal(err)
	}
	// The limit is lifted again before the test binary exits, so that a
	// coverage report written at exit does not fail like a full disk.
	defer func() {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &orig); err != nil {
			t.Error(err)
		}
	}()
	_, err := Resolve(context.Background(), m, FetchOptions{
		CacheDir: os.Getenv(proxyDirEnv),
		Client:   newHTTPClient(trustPEM(t, os.Getenv(proxyCertEnv))),
		Attempts: 4, Backoff: time.Millisecond,
	})
	switch {
	case errors.Is(err, ErrStorage) && !errors.Is(err, ErrRegistry):
		return
	default:
		t.Fatalf("Resolve = %v, want a terminal ErrStorage", err)
	}
}

func TestLocalWriteErrorIsTerminal(t *testing.T) {
	t.Parallel()
	m, reg := newTestModel(t, "unused.invalid", testFiles())
	m.Ref = reg.Host() + "/" + reg.Repo
	modelJSON, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestFullDiskChild$", "-test.v")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		fsizeChildEnv + "=1", proxyChildEnv + "=1",
		proxyModelEnv + "=" + string(modelJSON),
		proxyDirEnv + "=" + filepath.Join(t.TempDir(), "cache"),
		proxyCertEnv + "=" + string(reg.CertPEM()),
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if _, _, blobs := reg.Requests(); blobs > 4 {
		t.Errorf("%d blob requests: the write error was retried", blobs)
	}
}
