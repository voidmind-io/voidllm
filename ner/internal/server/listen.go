package server

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// staleProbeTimeout bounds the connect attempt that tells a live socket from
// a stale one.
const staleProbeTimeout = time.Second

// Socket is a listening Unix socket that remembers which file it created, so
// it only ever removes its own.
type Socket struct {
	net.Listener
	path     string
	dev, ino uint64
}

// Listen binds a Unix socket at path. The parent directory must be owned by
// the current user and closed to everyone else (mode 0700); it is created
// with that mode when missing. The socket is created under umask 0177, so it
// never exists with broader rights than 0600.
//
// An existing socket file is replaced only when nothing answers on it. When a
// running helper answers, Listen fails and leaves its socket alone. Any other
// file at path is an error.
func Listen(path string) (*Socket, error) {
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
	if err := clearStale(path); err != nil {
		return nil, err
	}
	old := syscall.Umask(0o177)
	ln, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	ul, ok := ln.(*net.UnixListener)
	if !ok {
		return nil, errors.Join(errors.New("listener is not a unix listener"), ln.Close())
	}
	// The default would unlink whatever file is at path when the listener
	// closes, even one that another helper created in the meantime.
	ul.SetUnlinkOnClose(false)
	own, err := os.Lstat(path)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("stat new socket: %w", err), ln.Close())
	}
	dev, ino, ok := identity(own)
	if !ok {
		return nil, errors.Join(errors.New("cannot identify the new socket"), ln.Close())
	}
	return &Socket{Listener: ln, path: path, dev: dev, ino: ino}, nil
}

// clearStale removes a leftover socket file, but refuses when a running
// process still answers on it.
func clearStale(path string) error {
	prev, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat socket: %w", err)
	}
	if prev.Mode()&os.ModeSocket == 0 {
		return errors.New("socket path exists and is not a socket")
	}
	conn, err := net.DialTimeout("unix", path, staleProbeTimeout)
	if err == nil {
		return errors.Join(errors.New("another process is already listening on the socket"), conn.Close())
	}
	if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("probe existing socket: %w", err)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale socket: %w", err)
	}
	return nil
}

func identity(fi os.FileInfo) (dev, ino uint64, ok bool) {
	sys, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return uint64(sys.Dev), uint64(sys.Ino), true //nolint:unconvert // field widths differ by platform
}

// Close stops listening and removes the socket file if it is still the one
// this Socket created.
func (s *Socket) Close() error {
	return errors.Join(s.Listener.Close(), s.Remove())
}

// Remove deletes the socket file when it is the one this Socket created. A
// missing file, or a file that another process created at the same path, is
// left alone.
func (s *Socket) Remove() error {
	fi, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat socket: %w", err)
	}
	if dev, ino, ok := identity(fi); !ok || dev != s.dev || ino != s.ino {
		return nil
	}
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove socket: %w", err)
	}
	return nil
}
