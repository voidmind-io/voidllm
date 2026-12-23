package ner

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/voidmind-io/voidllm/internal/metrics"
)

// The tests of the queue run in a synctest bubble: time is fake and Wait
// returns once every goroutine is blocked.

// slotHelper stands in for a helper with room for a number of requests.
type slotHelper struct {
	mu    sync.Mutex
	free  int
	calls int
	order []int
}

// call takes a slot for hold, or is refused.
func (h *slotHelper) call(id int, hold time.Duration) func() error {
	return func() error {
		h.mu.Lock()
		h.calls++
		if h.free == 0 {
			h.mu.Unlock()
			return errBusy
		}
		h.free--
		h.order = append(h.order, id)
		h.mu.Unlock()
		time.Sleep(hold)
		h.mu.Lock()
		h.free++
		h.mu.Unlock()
		return nil
	}
}

func (h *slotHelper) setFree(n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.free = n
}

func (h *slotHelper) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls
}

func stillFine() error { return nil }

func alwaysBusy() error { return errBusy }

func waiting(q *waitQueue) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.waiters.Len()
}

// start runs one call of the queue in the background.
func start(ctx context.Context, q *waitQueue, size int, call func() error) <-chan error {
	res := make(chan error, 1)
	go func() { res <- q.do(ctx, size, stillFine, call) }()
	synctest.Wait()
	return res
}

func wantBusy(t *testing.T, res <-chan error) {
	t.Helper()
	if err := <-res; !errors.Is(err, errBusy) {
		t.Errorf("err = %v, want busy", err)
	}
}

func TestWaitQueue_AlwaysBusyEndsAtTheDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newWaitQueue()
		h := &slotHelper{}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		began := time.Now()
		wantBusy(t, start(ctx, q, 1, h.call(1, 0)))
		if got := time.Since(began); got != 2*time.Second {
			t.Errorf("ended after %v, want 2s", got)
		}
		// One request at once and then one per 40 to 60 ms.
		if n := h.count(); n < 34 || n > 51 {
			t.Errorf("requests = %d", n)
		}
		if waiting(q) != 0 || q.bytes != 0 {
			t.Errorf("left in the queue: %d calls, %d bytes", waiting(q), q.bytes)
		}
	})
}

func TestWaitQueue_OnlyTheFirstAsksOnTheTimer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newWaitQueue()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		first, later := &slotHelper{}, &slotHelper{}
		a := start(ctx, q, 1, first.call(1, 0))
		var rest []<-chan error
		for range 5 {
			rest = append(rest, start(ctx, q, 1, later.call(2, 0)))
		}
		time.Sleep(time.Second)
		if n := later.count(); n != 0 {
			t.Errorf("waiters behind the first sent %d requests", n)
		}
		wantBusy(t, a)
		for _, r := range rest {
			wantBusy(t, r)
		}
	})
}

func TestWaitQueue_FIFOAndNewCallsJoinBehind(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newWaitQueue()
		h := &slotHelper{}
		ctx := context.Background()
		var res []<-chan error
		for i := range 5 {
			res = append(res, start(ctx, q, 1, h.call(i, time.Second)))
		}
		// Room opens while others wait: a new call still takes its turn.
		h.setFree(1)
		res = append(res, start(ctx, q, 1, h.call(5, time.Second)))
		for _, r := range res {
			if err := <-r; err != nil {
				t.Errorf("err = %v", err)
			}
		}
		if want := []int{0, 1, 2, 3, 4, 5}; !slices.Equal(h.order, want) {
			t.Errorf("order = %v, want %v", h.order, want)
		}
	})
}

// A finished call wakes one waiter at once, without the timer.
func TestWaitQueue_FinishedCallWakesOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newWaitQueue()
		h := &slotHelper{free: 1}
		ctx := context.Background()
		var res []<-chan error
		for i := range 10 {
			res = append(res, start(ctx, q, 1, h.call(i, time.Second)))
		}
		began := time.Now()
		for _, r := range res {
			if err := <-r; err != nil {
				t.Errorf("err = %v", err)
			}
		}
		// Each call starts when the one before ends: no time passes between
		// them.
		if got := time.Since(began); got != 10*time.Second {
			t.Errorf("10 calls of 1s took %v", got)
		}
		// The first call, one refusal of each of the other nine and one
		// admitted request each, plus the timer of the first waiter.
		if n := h.count(); n > 10+9+10*25 {
			t.Errorf("requests = %d", n)
		}
	})
}

// A call that ends while the request of a waiter is on its way is not lost:
// the waiter asks again without waiting for its timer.
func TestWaitQueue_NoLostWakeup(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newWaitQueue()
		answer := make(chan error)
		var requests atomic.Int32
		res := start(context.Background(), q, 1, func() error {
			requests.Add(1)
			return <-answer
		})
		q.done() // ends while the first request is on its way
		began := time.Now()
		answer <- errBusy
		synctest.Wait()
		if n := requests.Load(); n != 2 {
			t.Fatalf("requests = %d, want a second one at once", n)
		}
		q.done() // and again, now for a queued waiter
		answer <- errBusy
		synctest.Wait()
		if n := requests.Load(); n != 3 {
			t.Fatalf("requests = %d, want a third one at once", n)
		}
		answer <- nil
		if err := <-res; err != nil {
			t.Errorf("err = %v", err)
		}
		if got := time.Since(began); got != 0 {
			t.Errorf("waited %v", got)
		}
	})
}

func TestWaitQueue_CallCap(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newWaitQueue()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var res []<-chan error
		for range maxWaitingCalls {
			res = append(res, start(ctx, q, 1, alwaysBusy))
		}
		if n := waiting(q); n != maxWaitingCalls {
			t.Fatalf("waiting = %d", n)
		}
		began := time.Now()
		var sent atomic.Int32
		wantBusy(t, start(ctx, q, 1, func() error { sent.Add(1); return nil }))
		if time.Since(began) != 0 || sent.Load() != 0 {
			t.Errorf("a call beyond the cap was not refused at once, requests = %d", sent.Load())
		}
		for _, r := range res {
			wantBusy(t, r)
		}
	})
}

func TestWaitQueue_ByteCap(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newWaitQueue()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		began := time.Now()
		wantBusy(t, start(ctx, q, maxWaitingBytes+1, alwaysBusy))
		if time.Since(began) != 0 {
			t.Error("a text above the cap waited")
		}
		a := start(ctx, q, maxWaitingBytes-10, alwaysBusy)
		b := start(ctx, q, 10, alwaysBusy)
		wantBusy(t, start(ctx, q, 1, alwaysBusy))
		if time.Since(began) != 0 || waiting(q) != 2 {
			t.Errorf("waiting = %d after %v", waiting(q), time.Since(began))
		}
		wantBusy(t, a)
		wantBusy(t, b)
		if q.bytes != 0 {
			t.Errorf("bytes = %d", q.bytes)
		}
	})
}

// A call that waited and runs out of time during a request says busy, so that
// no backend takes it for a failure of the helper. One that never waited keeps
// its error.
func TestWaitQueue_TimeoutAfterAWaitIsBusy(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newWaitQueue()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		hang := func() error {
			<-ctx.Done()
			return errTransport
		}
		var requests atomic.Int32
		err := q.do(ctx, 1, stillFine, func() error {
			if requests.Add(1) == 1 {
				return errBusy
			}
			return hang()
		})
		if !errors.Is(err, errBusy) {
			t.Errorf("after a wait: err = %v, want busy", err)
		}
		ctx, cancel = context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := q.do(ctx, 1, stillFine, hang); errors.Is(err, errBusy) || !errors.Is(err, errTransport) {
			t.Errorf("without a wait: err = %v, want the transport error", err)
		}
	})
}

// A waiter that gives up leaves its turn to the next one.
func TestWaitQueue_CanceledWaiterPassesOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newWaitQueue()
		h := &slotHelper{}
		gone, cancel := context.WithCancel(context.Background())
		a := start(gone, q, 1, h.call(1, 0))
		b := start(context.Background(), q, 1, h.call(2, 0))
		h.setFree(1)
		q.done()
		cancel()
		if err := <-a; err != nil && !errors.Is(err, errBusy) {
			t.Errorf("first: %v", err)
		}
		if err := <-b; err != nil {
			t.Errorf("second: %v", err)
		}
	})
}

func TestWaitQueue_CloseAndFailedCheckEndEveryWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newWaitQueue()
		ctx := context.Background()
		var res []<-chan error
		for range 8 {
			res = append(res, start(ctx, q, 1, alwaysBusy))
		}
		began := time.Now()
		q.close()
		q.close()
		for _, r := range res {
			if err := <-r; !errors.Is(err, errClosed) {
				t.Errorf("err = %v, want closed", err)
			}
		}
		if time.Since(began) != 0 {
			t.Errorf("close took %v", time.Since(began))
		}

		q = newWaitQueue()
		var gone atomic.Bool
		check := func() error {
			if gone.Load() {
				return errHelperGone
			}
			return nil
		}
		res = nil
		for range 8 {
			r := make(chan error, 1)
			go func() { r <- q.do(ctx, 1, check, alwaysBusy) }()
			synctest.Wait()
			res = append(res, r)
		}
		began = time.Now()
		gone.Store(true)
		for _, r := range res {
			if err := <-r; !errors.Is(err, errHelperGone) {
				t.Errorf("err = %v, want helper gone", err)
			}
		}
		// The first notices at its next turn and the others at once.
		if got := time.Since(began); got > retryDelay+retryJitter {
			t.Errorf("refusals took %v", got)
		}
	})
}

// A repeated call that the helper answers for real just as the deadline passes
// keeps its error: the backend has to learn of a refusal.
func TestWaitQueue_AnswerAtTheDeadlineIsKept(t *testing.T) {
	t.Parallel()
	for _, answer := range []error{errUnauthorized, ErrHelperLicenseRequired, errLoading, errWrongModel, errInvalidResponse} {
		synctest.Test(t, func(t *testing.T) {
			q := newWaitQueue()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			requests := 0
			err := q.do(ctx, 1, stillFine, func() error {
				if requests++; requests == 1 {
					return errBusy
				}
				<-ctx.Done()
				return answer
			})
			if !errors.Is(err, answer) || errors.Is(err, errBusy) {
				t.Errorf("err = %v, want %v", err, answer)
			}
		})
	}
}

// A waiter whose repeated request runs out of time leaves the room that woke it
// to the next one, without waiting for a timer.
func TestWaitQueue_TimedOutRequestWakesTheNext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newWaitQueue()
		short, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		sent := 0
		a := start(short, q, 1, func() error {
			if sent++; sent == 1 {
				return errBusy
			}
			<-short.Done()
			return errTransport
		})
		began := time.Now()
		var admitted time.Duration
		b := start(context.Background(), q, 1, func() error {
			if short.Err() == nil {
				return errBusy
			}
			admitted = time.Since(began)
			return nil
		})
		wantBusy(t, a)
		if err := <-b; err != nil {
			t.Errorf("second: %v", err)
		}
		if admitted != time.Second {
			t.Errorf("second admitted after %v, want 1s", admitted)
		}
	})
}

// Only a call that the helper took successfully after a wait counts as waited.
// Not parallel: the counter is shared.
func TestWaitQueue_CountsSuccessfulWaitsOnly(t *testing.T) {
	waited := metrics.PIINERWaitTotal.WithLabelValues(waitResultWaited)
	for _, tc := range []struct {
		answer error
		want   float64
	}{{nil, 1}, {errUnauthorized, 0}, {errTransport, 0}} {
		synctest.Test(t, func(t *testing.T) {
			q := newWaitQueue()
			before := testutil.ToFloat64(waited)
			requests := 0
			err := q.do(context.Background(), 1, stillFine, func() error {
				if requests++; requests == 1 {
					return errBusy
				}
				return tc.answer
			})
			if !errors.Is(err, tc.answer) {
				t.Errorf("err = %v, want %v", err, tc.answer)
			}
			if got := testutil.ToFloat64(waited) - before; got != tc.want {
				t.Errorf("answer %v: waited counted %v times, want %v", tc.answer, got, tc.want)
			}
		})
	}
}

// A server or proxy that never asks for the body of a large request gets it
// after expectContinueTimeout, on a socket and on a remote service.
func TestClient_BodyIsSentToAServerThatIgnoresExpect(t *testing.T) {
	t.Parallel()
	remote, err := newRemoteBackend(RemoteOptions{Socket: "/does/not/exist", ModelSHA256: testSHA}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	clients := map[string]*Client{
		"managed": newClient("/does/not/exist", "t", []string{"PERSON"}, 0.5),
		"remote":  remote.client,
	}
	for name, c := range clients {
		synctest.Test(t, func(t *testing.T) {
			here, there := net.Pipe()
			tr, ok := c.http.Transport.(*http.Transport)
			if !ok {
				t.Fatal("unexpected transport")
			}
			tr = tr.Clone()
			tr.DialContext = func(context.Context, string, string) (net.Conn, error) { return here, nil }
			c.http = &http.Client{Transport: tr}
			var held time.Duration
			go func() {
				defer func() { _ = there.Close() }()
				req, err := http.ReadRequest(bufio.NewReader(there))
				if err != nil {
					t.Errorf("read request: %v", err)
					return
				}
				began := time.Now()
				first := make([]byte, 1)
				if _, err := io.ReadFull(req.Body, first); err != nil {
					t.Errorf("read body: %v", err)
					return
				}
				held = time.Since(began)
				if _, err := io.Copy(io.Discard, req.Body); err != nil {
					t.Errorf("read body: %v", err)
					return
				}
				_, _ = io.WriteString(there, "HTTP/1.1 503 Service Unavailable\r\n"+
					"Connection: close\r\nContent-Length: 16\r\n\r\n"+`{"error":"busy"}`)
			}()
			_, _, err := c.detect(context.Background(), 0.5, []string{strings.Repeat("a", 2*expectContinueBytes)})
			if !errors.Is(err, errBusy) {
				t.Errorf("%s: err = %v, want busy", name, err)
			}
			synctest.Wait()
			if held != 250*time.Millisecond {
				t.Errorf("%s: body held back for %v, want 250ms", name, held)
			}
			c.close()
		})
	}
}
