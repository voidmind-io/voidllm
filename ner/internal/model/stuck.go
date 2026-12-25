package model

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// watchdog times every single run of the model and reports the first one that
// takes longer than limit. A native call cannot be interrupted, so all that
// can be done about it is left to onStuck.
//
// A run starts when a worker is inside the model: waiting for a free worker
// and loading the model are not part of it. One goroutine looks at all
// workers on a timer, so a hang is found without any further request, and a
// run costs two atomic stores.
type watchdog struct {
	limit   time.Duration
	onStuck func(run, limit time.Duration)
	// clock is the time since the watching began. It reads the monotonic
	// clock, so a change of the wall clock does not matter.
	clock func() time.Duration
	slots []*runSlot
	quit  chan struct{}
	done  chan struct{}
}

// runSlot is the state of one worker.
type runSlot struct {
	// since is when the current run of the worker began, in nanoseconds of
	// watchdog.clock, or 0 while the worker is idle.
	since atomic.Int64
	// progress, when set, counts the batches the worker has finished. It is
	// for a runner whose call covers several batches: each of them is timed
	// on its own.
	progress func() uint64

	// The watching goroutine alone uses these: the run it last saw, the
	// batches finished by then and since when the current batch is running.
	seenRun, batchStart int64
	seenBatches         uint64
}

// batchCounter is implemented by a runner that makes several runs of the model
// within one call.
type batchCounter interface {
	// batches returns how many runs have finished. It is safe to call while
	// the runner works.
	batches() uint64
}

// watch wraps the runners of be so that every run of the model is timed, and
// starts watching them. It returns the function that stops the watching.
func watch(be *backend, limit time.Duration, onStuck func(run, limit time.Duration)) (stop func()) {
	start := time.Now()
	d := newWatchdog(limit, onStuck, func() time.Duration { return time.Since(start) })
	d.wrap(be)
	go d.run()
	return func() {
		close(d.quit)
		<-d.done
	}
}

func newWatchdog(limit time.Duration, onStuck func(run, limit time.Duration), clock func() time.Duration) *watchdog {
	return &watchdog{
		limit:   limit,
		onStuck: onStuck,
		clock:   clock,
		quit:    make(chan struct{}),
		done:    make(chan struct{}),
	}
}

// wrap replaces the runners of be by timed ones.
func (d *watchdog) wrap(be *backend) {
	for i, r := range be.tok {
		be.tok[i] = watchedTok{tokRunner: r, d: d, slot: d.slot(r)}
	}
	for i, r := range be.gliner {
		be.gliner[i] = watchedGLiNER{glinerRunner: r, d: d, slot: d.slot(r)}
	}
}

func (d *watchdog) slot(runner any) *runSlot {
	s := &runSlot{}
	if c, ok := runner.(batchCounter); ok {
		s.progress = c.batches
	}
	d.slots = append(d.slots, s)
	return s
}

// now is the clock in nanoseconds, never 0, which stands for an idle worker.
func (d *watchdog) now() int64 { return max(1, int64(d.clock())) }

// maxWatchInterval bounds how late a run over the limit is noticed.
const maxWatchInterval = time.Second

func (d *watchdog) run() {
	defer close(d.done)
	ticker := time.NewTicker(max(time.Millisecond, min(maxWatchInterval, d.limit/10)))
	defer ticker.Stop()
	for {
		select {
		case <-d.quit:
			return
		case <-ticker.C:
		}
		if d.scan() {
			return
		}
	}
}

// scan looks at every worker once and reports the first run over the limit to
// onStuck. It returns whether there was one.
func (d *watchdog) scan() bool {
	for _, s := range d.slots {
		if run, over := s.over(d.now, d.limit); over {
			d.onStuck(run, d.limit)
			return true
		}
	}
	return false
}

// over reports whether the run the worker is in has taken longer than limit,
// and for how long it has been going.
func (s *runSlot) over(now func() int64, limit time.Duration) (time.Duration, bool) {
	since := s.since.Load()
	if since == 0 {
		return 0, false
	}
	var batches uint64
	if s.progress != nil {
		batches = s.progress()
	}
	switch {
	case since != s.seenRun:
		s.seenRun, s.batchStart, s.seenBatches = since, since, batches
	case batches != s.seenBatches:
		s.batchStart, s.seenBatches = now(), batches
	}
	run := time.Duration(now() - s.batchStart)
	return run, run > limit
}

type watchedTok struct {
	tokRunner
	d    *watchdog
	slot *runSlot
}

func (w watchedTok) Classify(ctx context.Context, windows []string) ([][]spans.Token, error) {
	w.slot.since.Store(w.d.now())
	defer w.slot.since.Store(0)
	return w.tokRunner.Classify(ctx, windows)
}

type watchedGLiNER struct {
	glinerRunner
	d    *watchdog
	slot *runSlot
}

func (w watchedGLiNER) Extract(ctx context.Context, texts, prompts []string) ([][]glinerEntity, error) {
	w.slot.since.Store(w.d.now())
	defer w.slot.since.Store(0)
	return w.glinerRunner.Extract(ctx, texts, prompts)
}
