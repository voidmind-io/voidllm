package model

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// hangRunner is a runner of either kind whose model never returns, until the
// test releases it.
type hangRunner struct{ entered, release chan struct{} }

func newHangRunner() *hangRunner {
	return &hangRunner{entered: make(chan struct{}, 8), release: make(chan struct{})}
}

func (h *hangRunner) hang() {
	h.entered <- struct{}{}
	<-h.release
}

func (h *hangRunner) Cost(string) int { return 1 }

func (h *hangRunner) Classify(_ context.Context, windows []string) ([][]spans.Token, error) {
	h.hang()
	return make([][]spans.Token, len(windows)), nil
}

func (h *hangRunner) Extract(_ context.Context, texts, _ []string) ([][]glinerEntity, error) {
	h.hang()
	return make([][]glinerEntity, len(texts)), nil
}

// openHanging opens a model of the given kind over a runner that hangs.
func openHanging(t *testing.T, kind Kind, h *hangRunner, cfg Config) *Loaded {
	t.Helper()
	cfg.Dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(cfg.Dir, "m.onnx"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Kind, cfg.Workers, cfg.Threads, cfg.ChunkTokens, cfg.OverlapTokens = kind, 1, 1, 400, 64
	l, err := openWith(context.Background(), cfg, func(context.Context, Config, string) (*backend, error) {
		be := &backend{native: []string{"B-PER"}, close: func() error { return nil }}
		if kind == KindTokCls {
			be.tok = []tokRunner{h}
		} else {
			be.gliner = []glinerRunner{h}
		}
		return be, nil
	})
	if err != nil {
		t.Fatalf("openWith: %v", err)
	}
	return l
}

func TestStuckRunIsReported(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{KindTokCls, KindGLiNER} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			const limit = 30 * time.Millisecond
			reported := make(chan time.Duration, 2)
			h := newHangRunner()
			l := openHanging(t, kind, h, Config{StuckTimeout: limit, OnStuck: func(run, l time.Duration) {
				if l != limit {
					t.Errorf("limit = %v", l)
				}
				reported <- run
			}})
			done := make(chan error, 1)
			go func() {
				_, err := l.Detector.Detect(context.Background(), []string{"Anna"}, []string{"PERSON"}, 0.5)
				done <- err
			}()
			// No further request is needed for the hang to be found.
			select {
			case run := <-reported:
				if run <= limit {
					t.Errorf("run = %v, want over %v", run, limit)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("the hanging run was not reported")
			}
			close(h.release)
			if err := <-done; err != nil {
				t.Errorf("Detect: %v", err)
			}
			// Close ends the watching and waits for it.
			if err := l.Detector.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
			if len(reported) != 0 {
				t.Error("the run was reported twice")
			}
		})
	}
}

// batchRunner counts its finished batches like the GLiNER pipeline does.
type batchRunner struct {
	*hangRunner
	done atomic.Uint64
}

func (b *batchRunner) batches() uint64 { return b.done.Load() }

// manualDog returns a watchdog over one runner whose clock and scans the test
// drives itself.
func manualDog(r glinerRunner, limit time.Duration) (d *watchdog, be *backend, clock *atomic.Int64, reported *[]time.Duration) {
	clock, reported = new(atomic.Int64), new([]time.Duration)
	d = newWatchdog(limit, func(run, _ time.Duration) { *reported = append(*reported, run) },
		func() time.Duration { return time.Duration(clock.Load()) })
	be = &backend{gliner: []glinerRunner{r}}
	d.wrap(be)
	return d, be, clock, reported
}

// start runs one call of the watched runner and waits until it is inside.
func start(t *testing.T, be *backend, h *hangRunner) (finish func()) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := be.gliner[0].Extract(context.Background(), []string{"a"}, nil)
		done <- err
	}()
	<-h.entered
	return func() {
		h.release <- struct{}{}
		if err := <-done; err != nil {
			t.Errorf("Extract: %v", err)
		}
	}
}

func TestProgressingBatchesAreNotStuck(t *testing.T) {
	t.Parallel()
	r := &batchRunner{hangRunner: newHangRunner()}
	d, be, clock, reported := manualDog(r, time.Minute)
	finish := start(t, be, r.hangRunner)
	// One call of 50 batches of 50 s each: far over the limit as a whole.
	for range 50 {
		if d.scan() {
			t.Fatalf("reported while progressing: %v", *reported)
		}
		clock.Add(int64(50 * time.Second))
		r.done.Add(1)
	}
	if d.scan() {
		t.Fatalf("reported after the last batch: %v", *reported)
	}
	// The next batch hangs: it is timed from the last finished one.
	clock.Add(int64(time.Minute))
	if d.scan() {
		t.Fatal("reported at the limit")
	}
	clock.Add(int64(time.Second))
	if !d.scan() {
		t.Fatal("a hanging batch after finished ones was not reported")
	}
	finish()
}

func TestEveryRunIsTimedOnItsOwn(t *testing.T) {
	t.Parallel()
	h := newHangRunner()
	d, be, clock, reported := manualDog(h, time.Minute)
	// Many runs in a row, each below the limit, and idle time between them.
	for range 20 {
		finish := start(t, be, h)
		d.scan()
		clock.Add(int64(59 * time.Second))
		d.scan()
		finish()
		clock.Add(int64(time.Hour))
		d.scan()
	}
	if len(*reported) != 0 {
		t.Fatalf("reported %v", *reported)
	}
}

// Waiting for a free worker and loading the model are not part of a run.
func TestOnlyTheRunItselfIsTimed(t *testing.T) {
	t.Parallel()
	h := newHangRunner()
	d, be, clock, reported := manualDog(h, time.Minute)
	// The clock has run for an hour of loading.
	clock.Store(int64(time.Hour))
	workers := newPool(be.gliner)
	first, err := workers.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		next, err := workers.acquire(context.Background())
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := next.Extract(context.Background(), nil, nil); err != nil {
			t.Error(err)
		}
	}()
	// An hour of waiting for the worker, which is idle.
	clock.Add(int64(time.Hour))
	if d.scan() {
		t.Fatalf("reported %v", *reported)
	}
	workers.release(first)
	<-h.entered
	if d.scan() {
		t.Fatalf("the wait for the worker was timed: %v", *reported)
	}
	h.release <- struct{}{}
	<-waited
}

func TestNoLimitTimesNothing(t *testing.T) {
	t.Parallel()
	h := newHangRunner()
	l := openHanging(t, KindTokCls, h, Config{})
	d, ok := l.Detector.(*TokCls)
	if !ok {
		t.Fatalf("detector = %T", l.Detector)
	}
	r, err := d.workers.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, watched := r.(watchedTok); watched {
		t.Error("watched without a limit")
	}
	d.workers.release(r)
}
