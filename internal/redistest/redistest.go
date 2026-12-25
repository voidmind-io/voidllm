// Package redistest provides a miniredis that tests can take down and bring
// back without giving up its address.
//
// Closing a miniredis returns its TCP port to the system. Until Restart, or
// for the rest of a test that leaves it closed, another process or the
// miniredis of a parallel test can get that port: Restart then fails, and the
// client under test reaches a foreign server. The server here listens on a
// Unix socket in a directory of its own instead, which nobody else can take.
// While it is down, connecting to it is refused, as with a closed port.
//
// It must only be imported from _test.go files. Tests that never take Redis
// down use miniredis.RunT.
package redistest

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
)

// Server is a miniredis behind a Unix socket. The embedded Miniredis gives
// access to its data and counters. Close and Restart replace the ones of
// miniredis; Addr and the Start methods of miniredis must not be used.
// CommandCount and TotalConnectionCount start over with every Restart, and
// each start counts as one connection. Close and Restart must be called from
// one goroutine at a time.
type Server struct {
	*miniredis.Miniredis

	path     string
	listener *net.UnixListener // nil while the server is down
	accepted chan struct{}     // closed when the accept loop has ended
}

// RunT returns a running Server that is shut down when the test ends.
func RunT(t testing.TB) *Server {
	t.Helper()
	// Not t.TempDir: its path holds the test name, and the path of a Unix
	// socket is limited to about 100 bytes.
	dir, err := os.MkdirTemp("", "redis")
	if err != nil {
		t.Fatalf("redistest: create socket directory: %v", err)
	}
	s := &Server{Miniredis: miniredis.NewMiniRedis(), path: filepath.Join(dir, "s")}
	t.Cleanup(func() {
		s.Close()
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("redistest: remove socket directory: %v", err)
		}
	})
	if err := s.Restart(); err != nil {
		t.Fatalf("redistest: %v", err)
	}
	return s
}

// URL returns the Redis URL of the server. It stays the same across Close and
// Restart.
func (s *Server) URL() string { return "unix://" + s.path }

// Close takes the server down: open connections are closed and new ones are
// refused. The data is kept. Closing a server that is down does nothing.
func (s *Server) Close() {
	if s.listener == nil {
		return
	}
	// Closing a listener only fails when it is closed already.
	_ = s.listener.Close()
	<-s.accepted // no connection reaches miniredis after this
	s.listener = nil
	s.Miniredis.Close()
}

// Restart brings a Closed server back with the data it had.
func (s *Server) Restart() error {
	if s.listener != nil {
		return errors.New("redistest: server is running")
	}
	// Dial starts a miniredis that has no listener of its own, so no TCP
	// port is involved. The connection it returns is not needed.
	conn, err := s.Dial()
	if err != nil {
		return err
	}
	if err := conn.Close(); err != nil {
		return err
	}
	// The socket file of the previous run is left behind on purpose, so that
	// connecting while down is refused.
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: s.path, Net: "unix"})
	if err != nil {
		return err
	}
	l.SetUnlinkOnClose(false)
	s.listener, s.accepted = l, make(chan struct{})
	go serve(l, s.Server(), s.accepted)
	return nil
}

// serve hands the connections of l to srv until l is closed.
func serve(l net.Listener, srv *server.Server, done chan<- struct{}) {
	defer close(done)
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		srv.ServeConn(conn)
	}
}
