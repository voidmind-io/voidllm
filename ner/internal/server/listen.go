package server

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

// Listen binds a Unix socket at path. The parent directory must be owned by
// the current user and closed to everyone else (mode 0700); it is created
// with that mode when missing. A stale socket file is replaced, any other
// file at path is an error. The socket itself gets mode 0600.
func Listen(path string) (net.Listener, error) {
	if path == "" || !filepath.IsAbs(path) {
		return nil, errors.New("socket path must be absolute")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create socket directory: %w", err)
	}
	st, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("stat socket directory: %w", err)
	}
	if !st.IsDir() {
		return nil, errors.New("socket parent is not a directory")
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("socket directory must not be accessible by group or others (mode 0700)")
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || int(sys.Uid) != os.Geteuid() {
		return nil, errors.New("socket directory must be owned by the current user")
	}
	if prev, err := os.Lstat(path); err == nil {
		if prev.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("socket path exists and is not a socket")
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove stale socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat socket: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(fmt.Errorf("chmod socket: %w", err), ln.Close())
	}
	return ln, nil
}
