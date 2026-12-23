package ner

import (
	"container/list"
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/voidmind-io/voidllm/internal/metrics"
)

// Bounds of the calls that wait for a busy helper. Beyond either of them a
// call is refused at once.
const (
	maxWaitingCalls = 64
	maxWaitingBytes = 64 << 20
)

// The first waiter asks a busy helper again after retryDelay plus up to
// retryJitter: a remote service can be shared by several VoidLLM instances,
// whose finished calls this one does not see.
const (
	retryDelay  = 40 * time.Millisecond
	retryJitter = 20 * time.Millisecond
)

// Metric label values of the waiting calls.
const (
	waitResultWaited   = "waited"
	waitResultTimedOut = "timed_out"
	waitResultFull     = "full"
)

// errHelperGone refuses a call whose helper stopped or changed while it
// waited.
var errHelperGone = errors.New("helper not ready or changed while waiting")

// waitQueue holds the calls that a busy helper has no room for, in the order
// of their arrival. Each finished call wakes one of them. The first sleeping
// waiter also asks again on a timer. It is safe for concurrent use.
type waitQueue struct {
	// closed ends every wait; close closes it.
	closed    chan struct{}
	closeOnce sync.Once

	// mu guards the fields below and waiter.asleep and waiter.seen.
	mu      sync.Mutex
	waiters list.List // of *waiter
	bytes   int
	// finished counts the calls the helper had room for, so that a waiter can
	// tell that one ended while its own request was still on the way.
	finished uint64
}

// waiter is one call in a waitQueue. It keeps its place until it is done, also
// while it asks the helper again.
type waiter struct {
	elem *list.Element
	size int
	// wake tells a sleeping waiter to ask the helper again.
	wake chan struct{}
	// first tells a sleeping waiter that it may have become the first one.
	first  chan struct{}
	asleep bool
	// seen is finished as it was before the latest request of this waiter.
	seen uint64
}

func newWaitQueue() *waitQueue { return &waitQueue{closed: make(chan struct{})} }

// close wakes every waiter; none of them asks the helper again.
func (q *waitQueue) close() {
	q.closeOnce.Do(func() { close(q.closed) })
}

// do runs call, which sends size bytes of text to the helper, and repeats it
// while it returns errBusy, until ctx ends. check is asked after every wait
// and ends it with its error. A call that arrives while others wait joins
// behind them.
//
// A call that waited and runs out of time returns errBusy, also when the time
// ran out during a repeated request: the wait used it up, so it says nothing
// about the helper. An answer of the helper is returned as it is, however late.
func (q *waitQueue) do(ctx context.Context, size int, check, call func() error) error {
	q.mu.Lock()
	queued := q.waiters.Len() > 0
	seen := q.finished
	q.mu.Unlock()
	if !queued {
		err := call()
		if !errors.Is(err, errBusy) {
			q.done()
			return err
		}
	}
	if ctx.Err() != nil {
		return errBusy
	}
	w := q.join(size, seen)
	if w == nil {
		metrics.PIINERWaitTotal.WithLabelValues(waitResultFull).Inc()
		return errBusy
	}
	defer q.leave(w)
	for {
		if err := q.sleep(ctx, w); err != nil {
			return q.expired(ctx, err)
		}
		if err := check(); err != nil {
			// The others have to learn the same without waiting for a timer.
			q.wakeNext()
			return err
		}
		q.mu.Lock()
		w.seen = q.finished
		q.mu.Unlock()
		err := call()
		if errors.Is(err, errBusy) {
			q.rest(w)
			continue
		}
		// A loading answer matches errTransport too, but it is an answer.
		if errors.Is(err, errTransport) && !errors.Is(err, errLoading) && ctx.Err() != nil {
			// The room that woke this waiter is free again.
			q.wakeNext()
			return q.expired(ctx, ctx.Err())
		}
		if err == nil {
			metrics.PIINERWaitTotal.WithLabelValues(waitResultWaited).Inc()
		}
		q.done()
		return err
	}
}

// expired returns the error of a wait that ended with err.
func (q *waitQueue) expired(ctx context.Context, err error) error {
	if errors.Is(err, errClosed) {
		return err
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		metrics.PIINERWaitTotal.WithLabelValues(waitResultTimedOut).Inc()
	}
	return errBusy
}

// join appends a sleeping waiter, or returns nil when the queue is full.
func (q *waitQueue) join(size int, seen uint64) *waiter {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.waiters.Len() >= maxWaitingCalls || size > maxWaitingBytes-q.bytes {
		return nil
	}
	w := &waiter{size: size, seen: seen, wake: make(chan struct{}, 1), first: make(chan struct{}, 1)}
	w.elem = q.waiters.PushBack(w)
	q.bytes += size
	q.restLocked(w)
	return w
}

// rest puts a waiter whose request was refused back to sleep, in its old
// place.
func (q *waitQueue) rest(w *waiter) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.restLocked(w)
}

func (q *waitQueue) restLocked(w *waiter) {
	w.asleep = true
	// A call ended while the refused request was on its way: the room it left
	// is taken at once.
	if w.seen != q.finished && q.firstLocked() == w {
		w.seen = q.finished
		q.wakeLocked()
	}
}

// leave removes a waiter. A wake it did not use goes to the next one.
func (q *waitQueue) leave(w *waiter) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waiters.Remove(w.elem)
	q.bytes -= w.size
	w.asleep = false
	if len(w.wake) > 0 {
		q.wakeLocked()
	}
	q.promoteLocked()
}

// done records a call the helper had room for and wakes the next waiter.
func (q *waitQueue) done() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.finished++
	q.wakeLocked()
}

// wakeNext wakes the next waiter.
func (q *waitQueue) wakeNext() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.wakeLocked()
}

// wakeLocked wakes the first sleeping waiter.
func (q *waitQueue) wakeLocked() {
	if w := q.firstLocked(); w != nil {
		w.asleep = false
		w.wake <- struct{}{}
		q.promoteLocked()
	}
}

// promoteLocked tells the first sleeping waiter to look at its place again.
func (q *waitQueue) promoteLocked() {
	if w := q.firstLocked(); w != nil {
		select {
		case w.first <- struct{}{}:
		default:
		}
	}
}

// firstLocked returns the first sleeping waiter, or nil.
func (q *waitQueue) firstLocked() *waiter {
	for e := q.waiters.Front(); e != nil; e = e.Next() {
		if w, ok := e.Value.(*waiter); ok && w.asleep {
			return w
		}
	}
	return nil
}

// sleep blocks until w should ask the helper again. It returns errClosed when
// the queue is closed and the error of ctx when ctx ends.
func (q *waitQueue) sleep(ctx context.Context, w *waiter) error {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var tick <-chan time.Time // set while the timer of the first waiter runs
	for {
		q.mu.Lock()
		first := q.firstLocked() == w
		q.mu.Unlock()
		switch {
		case !first:
			timer.Stop()
			tick = nil
		case tick == nil:
			timer.Reset(retryDelay + rand.N(retryJitter))
			tick = timer.C
		}
		select {
		case <-w.wake:
		case <-w.first:
			continue
		case <-tick:
			tick = nil
			q.mu.Lock()
			// An earlier waiter went back to sleep meanwhile.
			if w.asleep && q.firstLocked() != w {
				q.mu.Unlock()
				continue
			}
			w.asleep = false
			select {
			case <-w.wake:
			default:
			}
			q.promoteLocked()
			q.mu.Unlock()
		case <-q.closed:
			return errClosed
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			// The room that woke this waiter is left to the next one.
			q.wakeNext()
			return err
		}
		return nil
	}
}

// callWaiting is callOne for a helper that may be busy: it waits for room in
// the queue of the Service, at most until ctx ends. A wait ends as a refusal
// when the Service is closed, the license is gone or client is no longer the
// helper of the backend.
func (s *Service) callWaiting(ctx context.Context, client *Client, sha string, minScore float64, texts []string) ([][]Span, error) {
	size := 0
	for _, t := range texts {
		size += len(t)
	}
	var spans [][]Span
	err := s.queue.do(ctx, size, func() error { return s.stillServes(client) }, func() error {
		var err error
		spans, err = s.callOne(ctx, client, sha, minScore, texts)
		return err
	})
	if err != nil {
		return nil, err
	}
	return spans, nil
}

// stillServes returns why a call that waited must not be sent to client any
// more, or nil.
func (s *Service) stillServes(client *Client) error {
	if s.closed.Load() {
		return errClosed
	}
	if !s.licensed() {
		return ErrLicenseRequired
	}
	if now, _, ok := s.b.current(); ok && now == client {
		return nil
	}
	if helper, _ := s.b.snapshot(); helper == StateHelperLicenseRequired {
		return ErrHelperLicenseRequired
	}
	return errHelperGone
}
