package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// sockPath returns a path under a fresh temp directory and sets the process
// umask to 0177 for the rest of the test, as main does at start. The temp
// directory is created first, because under that umask a new directory would
// have no search permission.
func sockPath(t *testing.T, elems ...string) string {
	t.Helper()
	dir := t.TempDir()
	old := syscall.Umask(0o177)
	t.Cleanup(func() { syscall.Umask(old) })
	return filepath.Join(append([]string{dir}, elems...)...)
}

func TestListenCreatesPrivateDirAndSocket(t *testing.T) {
	path := sockPath(t, "run", "ner.sock")
	ln, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	if ln.Addr().Network() != "unix" {
		t.Fatalf("network = %s", ln.Addr().Network())
	}
	st, err := os.Stat(filepath.Dir(path))
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("dir = %v %v", st, err)
	}
	st, err = os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("socket = %v %v", st, err)
	}
}

func TestListenRejectsUnsafePaths(t *testing.T) {
	if _, err := Listen("relative.sock"); err == nil {
		t.Error("relative path must fail")
	}
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(filepath.Join(open, "s.sock")); err == nil {
		t.Error("group/other accessible directory must fail")
	}
	priv := filepath.Join(t.TempDir(), "priv")
	if err := os.Mkdir(priv, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(priv, "s.sock")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(file); err == nil {
		t.Error("existing regular file must not be replaced")
	}
}

func TestListenReplacesStaleSocket(t *testing.T) {
	path := sockPath(t, "run", "s.sock")
	sock, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	// Drop the listener and the lock without removing the file, as a crashed
	// helper would.
	if err := sock.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := sock.lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("closing the listener must leave the file, as after a crash: %v", err)
	}
	sock2, err := Listen(path)
	if err != nil {
		t.Fatalf("stale socket must be replaced: %v", err)
	}
	if err := sock2.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSecondHelperDoesNotStealALiveSocket(t *testing.T) {
	path := sockPath(t, "run", "s.sock")
	first, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	if second, err := Listen(path); err == nil {
		_ = second.Close()
		t.Fatal("a second Listen on a live socket must fail")
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("the first helper's socket must still answer: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCloseRemovesOnlyOwnSocket(t *testing.T) {
	path := sockPath(t, "run", "s.sock")
	first, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.lock.Close(); err != nil {
		t.Fatal(err)
	}
	// Move the file away instead of deleting it, so the replacement cannot
	// reuse its inode number.
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	second, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if err := first.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the replacement socket was removed by the old owner: %v", err)
	}
	own := filepath.Join(filepath.Dir(path), "own.sock")
	sock, err := Listen(own)
	if err != nil {
		t.Fatal(err)
	}
	if err := sock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(own); !os.IsNotExist(err) {
		t.Fatalf("Close must remove the own socket, stat err = %v", err)
	}
}

func TestListenFailsClosedUnderAnOpenUmask(t *testing.T) {
	path := sockPath(t, "run", "s.sock")
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	if sock, err := Listen(path); err == nil {
		_ = sock.Close()
		t.Fatal("a socket that would not be 0600 must be refused")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("the refused socket must not stay behind: %v", err)
	}
}

func TestListenRefusesWhileTheLockIsHeld(t *testing.T) {
	path := sockPath(t, "run", "s.sock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// Another helper holds the lock but has not bound yet (or its socket
	// does not answer): probing would let us steal the path.
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if sock, err := Listen(path); err == nil {
		_ = sock.Close()
		t.Fatal("Listen must fail while another process holds the lock")
	}
}

func TestServeOverUnixSocket(t *testing.T) {
	s, _ := newTestServer(t, &fakeDetector{}, nil)
	path := sockPath(t, "run", "s.sock")
	ln, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(ln) }()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}}}
	resp, err := client.Get("http://ner/readyz")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil || resp.StatusCode != 200 {
		t.Fatalf("readyz = %d %v", resp.StatusCode, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
