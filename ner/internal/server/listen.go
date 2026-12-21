package server

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// Socket is a listening Unix socket that remembers which file it created, so
// it only ever removes its own, and that holds the lock which makes it the only
// helper allowed to bind the path.
type Socket struct {
	net.Listener
	path     string
	dev, ino uint64
	lock     *os.File
	once     sync.Once
	closeErr error
}

// Listen binds a Unix socket at path. The parent directory must be owned by
// the current user and closed to everyone else (mode 0700); it is created
// with that mode when missing.
//
// Listen first takes an exclusive flock on <path>.lock and holds it until the
// Socket is closed or the process exits, so two helpers cannot both decide
// that a socket is stale. Whoever holds the lock may remove a leftover socket
// file and bind; a second helper fails. The lock file itself is never removed
// (removing it would reopen the race). Any other file at path is an error.
//
// The process umask must be 0177 (main sets it once at start). Listen checks
// that the new socket really has mode 0600 and fails closed otherwise.
func Listen(path string) (*Socket, error) {
	if path == "" || !filepath.IsAbs(path) {
		return nil, errors.New("socket path must be absolute")
	}
	dir := filepath.Dir(path)
	if err := makePrivateDir(dir); err != nil {
		return nil, err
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
	lock, err := acquireLock(path + ".lock")
	if err != nil {
		return nil, err
	}
	sock, err := bind(path, lock)
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return sock, nil
}

// makePrivateDir creates dir with mode 0700 when it is missing. Its parent
// must exist. The explicit chmod is needed because the umask would otherwise
// strip the search bit from the new directory.
func makePrivateDir(dir string) error {
	err := os.Mkdir(dir, 0o700)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("create socket directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("set socket directory mode: %w", err)
	}
	return nil
}

// acquireLock opens the lock file without following symlinks and takes an
// exclusive, non-blocking flock on it.
func acquireLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(fmt.Errorf("another helper already holds the socket lock: %w", err), f.Close())
	}
	return f, nil
}

// bind removes a stale socket file and binds a new one. The caller holds the
// lock.
func bind(path string, lock *os.File) (*Socket, error) {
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
	ul, ok := ln.(*net.UnixListener)
	if !ok {
		return nil, errors.Join(errors.New("listener is not a unix listener"), ln.Close())
	}
	// The default would unlink whatever file is at path when the listener
	// closes; Socket.Remove does that, and only for its own file.
	ul.SetUnlinkOnClose(false)
	own, err := os.Lstat(path)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("stat new socket: %w", err), ln.Close())
	}
	dev, ino, ok := identity(own)
	if !ok {
		return nil, errors.Join(errors.New("cannot identify the new socket"), ln.Close(), os.Remove(path))
	}
	if own.Mode().Perm() != 0o600 {
		return nil, errors.Join(errors.New("socket was not created with mode 0600; the process umask must be 0177"), ln.Close(), os.Remove(path))
	}
	return &Socket{Listener: ln, path: path, dev: dev, ino: ino, lock: lock}, nil
}

func identity(fi os.FileInfo) (dev, ino uint64, ok bool) {
	sys, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return uint64(sys.Dev), uint64(sys.Ino), true //nolint:unconvert // field widths differ by platform
}

// Close stops listening, removes the socket file if it is still the one this
// Socket created, and only then releases the lock. It is safe to call more
// than once; later calls return the first result. Hand the embedded Listener,
// not the Socket, to http.Server.Serve, so that the HTTP shutdown does not
// release the lock before the process is done.
func (s *Socket) Close() error {
	s.once.Do(func() {
		lerr := s.Listener.Close()
		if errors.Is(lerr, net.ErrClosed) {
			lerr = nil // the HTTP server may have closed it already
		}
		s.closeErr = errors.Join(lerr, s.Remove(), s.lock.Close())
	})
	return s.closeErr
}

// Remove deletes the socket file when it is the one this Socket created. A
// missing file, or a file that another process created at the same path, is
// left alone. The lock stays held until Close or process exit.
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
