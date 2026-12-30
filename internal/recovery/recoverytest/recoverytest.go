// Package recoverytest injects panics into background work and checks what is
// logged about them. It is used by tests only.
package recoverytest

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// Marker is the panic value of an injected panic. It stands for content and
// must never reach a log.
const Marker = "marker-7f3a9c"

// Logs is a goroutine-safe log sink.
type Logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write implements io.Writer.
func (l *Logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// String returns everything logged so far.
func (l *Logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// Logger returns a logger that writes into l.
func (l *Logs) Logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// CaptureDefault makes a new sink the default logger until the test ends. The
// test must not run in parallel with others.
func CaptureDefault(t testing.TB) *Logs {
	l := &Logs{}
	prev := slog.Default()
	slog.SetDefault(l.Logger())
	t.Cleanup(func() { slog.SetDefault(prev) })
	return l
}

// Wait waits until n recoveries of place are logged and checks that no log
// entry holds Marker.
func (l *Logs) Wait(t testing.TB, place string, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for strings.Count(l.String(), `"place":"`+place+`"`) < n {
		if time.Now().After(deadline) {
			t.Fatalf("want %d recoveries of %s: %s", n, place, l.String())
		}
		time.Sleep(time.Millisecond)
	}
	if strings.Contains(l.String(), Marker) {
		t.Errorf("panic value in logs: %s", l.String())
	}
}

// Transport is an http.RoundTripper that panics with Marker.
type Transport struct{}

// RoundTrip implements http.RoundTripper.
func (Transport) RoundTrip(*http.Request) (*http.Response, error) { panic(Marker) }
