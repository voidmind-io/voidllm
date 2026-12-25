package ner

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func writeBusy(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"error":"busy"}`)
}

// recordingBackend keeps what was reported to the backend.
type recordingBackend struct {
	*staticBackend
	mu       sync.Mutex
	reported []error
}

func (b *recordingBackend) reportFailure(_ *Client, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reported = append(b.reported, err)
}

// eventuallyWaiting blocks until a call of svc waits for the helper.
func eventuallyWaiting(t *testing.T, svc *Service) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for waiting(svc.queue) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no call is waiting")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestService_BusyThenFree(t *testing.T) {
	t.Parallel()
	var refused atomic.Int32
	h := &helperStub{handler: func(w http.ResponseWriter, req detectRequest) {
		if refused.Add(1) <= 3 {
			writeBusy(w)
			return
		}
		personFinder(w, req)
	}}
	b := &recordingBackend{staticBackend: startStub(t, h)}
	svc := newService(b, ServiceOptions{Timeout: 30 * time.Second})
	got, err := svc.Detect(context.Background(), "org", []string{"Anna was here"})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(got) != 1 || len(got[0]) != 1 {
		t.Errorf("spans = %v", got)
	}
	if h.calls.Load() != 4 || len(b.reported) != 0 {
		t.Errorf("calls = %d, reported = %v", h.calls.Load(), b.reported)
	}
}

// A helper that stays busy refuses the request at its deadline, and the
// backend hears of nothing but busy: no probe, no restart.
func TestService_AlwaysBusyRefuses(t *testing.T) {
	t.Parallel()
	h := &helperStub{handler: func(w http.ResponseWriter, _ detectRequest) { writeBusy(w) }}
	b := &recordingBackend{staticBackend: startStub(t, h)}
	svc := newService(b, ServiceOptions{Timeout: time.Second})
	_, err := svc.Detect(context.Background(), "org", []string{"Anna was here"})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	for _, r := range b.reported {
		// On a runner so slow that the first request alone used up the time,
		// the error is that of a call that never waited.
		if h.calls.Load() > 1 && !errors.Is(r, errBusy) {
			t.Errorf("reported %v", r)
		}
	}
}

// One request split into four calls succeeds on a helper with four slots of
// which others hold some.
func TestService_SplitRequestOnABusyHelper(t *testing.T) {
	t.Parallel()
	slots := make(chan struct{}, 4)
	for range 3 {
		slots <- struct{}{}
	}
	var refused atomic.Int32
	h := &helperStub{handler: func(w http.ResponseWriter, req detectRequest) {
		select {
		case slots <- struct{}{}:
		default:
			// Room for all opens once a call of this request was refused.
			if refused.Add(1) == 1 {
				for range 3 {
					<-slots
				}
			}
			writeBusy(w)
			return
		}
		time.Sleep(10 * time.Millisecond)
		personFinder(w, req)
		<-slots
	}}
	svc := newService(startStub(t, h), ServiceOptions{Timeout: 30 * time.Second})
	texts := make([]string, 6*maxTextsPerCall)
	for i := range texts {
		texts[i] = "Anna " + strings.Repeat("x", 1+i%7) + " " + string(rune('A'+i%26)) + strings.Repeat("y", i/26)
	}
	got, err := svc.Detect(context.Background(), "org", texts)
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	for i, spans := range got {
		if len(spans) != 1 {
			t.Fatalf("text %d: spans = %v", i, spans)
		}
	}
}

func TestService_RefusesWhatChangedWhileWaiting(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(t *testing.T, svc *Service, b *staticBackend, licensed *atomic.Bool)
		want   error
	}{
		{
			name:   "license lost",
			change: func(_ *testing.T, _ *Service, _ *staticBackend, l *atomic.Bool) { l.Store(false) },
			want:   ErrLicenseRequired,
		},
		{
			name:   "helper down",
			change: func(_ *testing.T, _ *Service, b *staticBackend, _ *atomic.Bool) { b.down.Store(true) },
			want:   errHelperGone,
		},
		{
			name: "closed",
			change: func(t *testing.T, svc *Service, _ *staticBackend, _ *atomic.Bool) {
				if err := svc.Close(context.Background()); err != nil {
					t.Errorf("close: %v", err)
				}
			},
			want: errClosed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := &helperStub{handler: func(w http.ResponseWriter, _ detectRequest) { writeBusy(w) }}
			b := startStub(t, h)
			// The timeout is far away: only the change ends the wait.
			svc := newService(b, ServiceOptions{Timeout: 10 * time.Minute})
			var licensed atomic.Bool
			licensed.Store(true)
			svc.entitled = licensed.Load
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			res := make(chan error, 1)
			go func() {
				_, err := svc.Detect(ctx, "org", []string{"Anna was here"})
				res <- err
			}()
			eventuallyWaiting(t, svc)
			tt.change(t, svc, b, &licensed)
			select {
			case err := <-res:
				if !errors.Is(err, ErrUnavailable) || !errors.Is(err, tt.want) {
					t.Errorf("err = %v, want %v", err, tt.want)
				}
			case <-time.After(time.Minute):
				t.Fatal("still waiting")
			}
		})
	}
}

// A busy helper answers before it reads the body. A large body must not turn
// that answer into a transport error, which would neither wait nor spare the
// helper a probe.
func TestClient_BusyAnswerToALargeBody(t *testing.T) {
	t.Parallel()
	var expect sync.Map
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expect.Store(r.ContentLength > expectContinueBytes, r.Header.Get("Expect"))
		writeBusy(w)
	})
	sock := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)
	remote, err := newRemoteBackend(RemoteOptions{URL: ts.URL, ModelSHA256: testSHA}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	remote.client.http.Transport.(*http.Transport).TLSClientConfig = ts.Client().Transport.(*http.Transport).TLSClientConfig.Clone()

	for name, c := range map[string]*Client{"unix": newClient(sock, "t", []string{"PERSON"}, 0.5), "tls": remote.client} {
		for _, size := range []int{1 << 10, 2 << 20} {
			for range 5 {
				_, _, err := c.detect(context.Background(), 0.5, []string{strings.Repeat("a", size)})
				if !errors.Is(err, errBusy) {
					t.Fatalf("%s, %d bytes: err = %v, want busy", name, size, err)
				}
			}
		}
		c.close()
	}
	for large, want := range map[bool]string{false: "", true: "100-continue"} {
		if got, _ := expect.Load(large); got != want {
			t.Errorf("large=%v: Expect = %q, want %q", large, got, want)
		}
	}
}

// The body of a large request still arrives when the helper takes it.
func TestClient_LargeBodyIsSent(t *testing.T) {
	t.Parallel()
	h := &helperStub{handler: personFinder}
	b := startStub(t, h)
	text := "Anna " + strings.Repeat("a", 2<<20)
	_, spans, err := b.client.detect(context.Background(), 0.5, []string{text})
	if err != nil || len(spans) != 1 || len(spans[0]) != 1 {
		t.Fatalf("spans = %v, err = %v", spans, err)
	}
}

// A wait on a managed helper raises no suspicion, also when the repeated
// request runs out of time: a suspicion would probe it and could restart it.
// No loop runs here, so a suspicion stays in the channel.
func TestService_WaitRaisesNoSuspicionOfManagedHelper(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	release := make(chan struct{})
	h := &helperStub{handler: func(w http.ResponseWriter, _ detectRequest) {
		if requests.Add(1) == 1 {
			writeBusy(w)
			return
		}
		<-release
	}}
	stub := startStub(t, h)
	// After startStub, so that it runs before the server is closed.
	t.Cleanup(func() { close(release) })
	sup := &Supervisor{}
	inst := &instance{client: stub.client, sha: testSHA, suspect: make(chan struct{}, 1)}
	sup.cur.Store(inst)
	svc := newService(sup, ServiceOptions{Timeout: 2 * time.Second})
	if _, err := svc.Detect(context.Background(), "org", []string{"Anna was here"}); !errors.Is(err, errBusy) {
		t.Errorf("err = %v, want busy", err)
	}
	if requests.Load() != 2 || len(inst.suspect) != 0 {
		t.Errorf("requests = %d, suspicions = %d", requests.Load(), len(inst.suspect))
	}
}

// A helper, or a proxy in front of it, may close the connection right after its
// busy answer. Without Expect: 100-continue about every second large request
// then fails on the write and loses the answer.
func TestClient_BusyAnswerThenClose(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("unix", filepath.Join(shortDir(t), "s.sock"))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
					return
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 503 Service Unavailable\r\n"+
					"Connection: close\r\nContent-Length: 16\r\n\r\n"+`{"error":"busy"}`)
			}()
		}
	}()
	c := newClient(ln.Addr().String(), "t", []string{"PERSON"}, 0.5)
	t.Cleanup(c.close)
	text := strings.Repeat("a", 2<<20)
	for i := range 10 {
		if _, _, err := c.detect(context.Background(), 0.5, []string{text}); !errors.Is(err, errBusy) {
			t.Fatalf("request %d: err = %v, want busy", i, err)
		}
	}
}
