package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// testServer is an httptest.Server whose handlers' request contexts also end
// when the server is closed, not only when the client's disconnect is
// noticed.
//
// Go's HTTP/1 server only notices a vanished client (and so cancels
// r.Context()) once its background read has started, which can be missed when
// a client cancels while the request is still being received. A handler
// blocking on r.Context().Done() alone could then never return, and
// httptest.Server.Close — which waits for every active handler — would hang
// until the package timeout. Close releases such handlers first.
type testServer struct {
	*httptest.Server
	shutdown     chan struct{}
	shutdownOnce sync.Once
}

// newShutdownServer starts an httptest.Server running h, with every request's
// context additionally cancelled on Close. It is a drop-in replacement for
// httptest.NewServer; t.Cleanup closes it if the test does not.
func newShutdownServer(t testing.TB, h http.Handler) *testServer {
	t.Helper()
	return startShutdownServer(t, h, false)
}

// newShutdownTLSServer is newShutdownServer serving HTTPS; its Client method
// returns a client that trusts the server's certificate.
func newShutdownTLSServer(t testing.TB, h http.Handler) *testServer {
	t.Helper()
	return startShutdownServer(t, h, true)
}

func startShutdownServer(t testing.TB, h http.Handler, useTLS bool) *testServer {
	t.Helper()
	ts := &testServer{shutdown: make(chan struct{})}
	ts.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go func() {
			select {
			case <-ts.shutdown:
				cancel()
			case <-ctx.Done():
			}
		}()
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	if useTLS {
		ts.Server.StartTLS()
	} else {
		ts.Server.Start()
	}
	t.Cleanup(ts.Close)
	return ts
}

// Close releases every handler still blocked on its request context, then
// closes the underlying server. Safe to call more than once.
func (ts *testServer) Close() {
	ts.shutdownOnce.Do(func() { close(ts.shutdown) })
	ts.Server.Close()
}
