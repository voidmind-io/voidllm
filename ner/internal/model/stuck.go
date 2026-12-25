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
// run costs one small allocation and an atomic store at its start and end.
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

// activeRun is one call into the model. Every call has its own value, so two
// runs are never taken for one another, also when both began at the same time
// of the clock.
type activeRun struct {
	// since is when the run began, in nanoseconds of watchdog.clock.
	since int64
	// batches is the number of batches the worker had finished then.
	batches uint64
}

// runSlot is the state of one worker.
type runSlot struct {
	// active is the current run of the worker, nil while it is idle.
	active atomic.Pointer[activeRun]
	// progress, when set, counts the batches the worker has finished. It is
	// for a runner whose call covers several batches: each of them is timed
	// on its own.
	progress func() uint64

	// The watching goroutine alone uses these: the run it last saw, the
	// batches finished by then and since when the current batch is running.
	seenRun     *activeRun
	seenBatches uint64
	batchStart  int64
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

// now is the clock in nanoseconds.
func (d *watchdog) now() int64 { return int64(d.clock()) }

// maxWatchInterval is the longest time between two scans.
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

// begin records that the worker of s entered the model.
func (d *watchdog) begin(s *runSlot) {
	s.active.Store(&activeRun{since: d.now(), batches: s.finished()})
}

// finished is the number of batches the worker has finished, 0 for a runner
// that does not count them.
func (s *runSlot) finished() uint64 {
	if s.progress == nil {
		return 0
	}
	return s.progress()
}

// over reports whether the batch the worker is in has taken longer than limit,
// and for how long it has been going.
//
// The first batch of a run is timed from the start of the run. A later one is
// timed from the scan that saw the one before finished, which is after it
// really began: a batch is never taken to be older than it is, and a hang in
// a later batch is found up to almost two scan intervals late, one until its
// start is seen and one until the scan after the limit.
func (s *runSlot) over(now func() int64, limit time.Duration) (time.Duration, bool) {
	r := s.active.Load()
	if r == nil {
		return 0, false
	}
	if r != s.seenRun {
		s.seenRun, s.batchStart, s.seenBatches = r, r.since, r.batches
	}
	batches := s.finished()
	at := now()
	if batches != s.seenBatches {
		s.batchStart, s.seenBatches = at, batches
	}
	run := time.Duration(at - s.batchStart)
	if run <= limit {
		return 0, false
	}
	// The run or the batch may have ended since it was read. Only one that is
	// still the same after the time was taken has really lasted that long.
	if s.active.Load() != r || s.finished() != batches {
		return 0, false
	}
	return run, true
}

type watchedTok struct {
	tokRunner
	d    *watchdog
	slot *runSlot
}

func (w watchedTok) Classify(ctx context.Context, windows []string) ([][]spans.Token, error) {
	w.d.begin(w.slot)
	defer w.slot.active.Store(nil)
	return w.tokRunner.Classify(ctx, windows)
}

type watchedGLiNER struct {
	glinerRunner
	d    *watchdog
	slot *runSlot
}

func (w watchedGLiNER) Extract(ctx context.Context, texts, prompts []string) ([][]glinerEntity, error) {
	w.d.begin(w.slot)
	defer w.slot.active.Store(nil)
	return w.glinerRunner.Extract(ctx, texts, prompts)
}
