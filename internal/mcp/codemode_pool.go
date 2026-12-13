package mcp

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/fastschema/qjs"
)

// engineConfigOnce makes the first pool of the process rebuild the engine's
// compiled module with context-driven shutdown enabled. The binding keeps one
// process-wide compiled module whose shutdown behaviour is fixed by whichever
// runtime is created first; without this, a runtime created elsewhere with
// default options could leave the time limit unable to stop a running script.
var engineConfigOnce sync.Once

// RuntimePool manages a fixed-size pool of pre-warmed QuickJS WASM runtimes
// for Code Mode script execution. Each runtime is acquired for a single
// execution and returned afterward. The pool is safe for concurrent use.
//
// The pool channel acts as a concurrency semaphore: at most size executions
// run in parallel. Every runtime gets its own empty, read-only directory as
// its WASM filesystem root; the directory is removed when the runtime is
// discarded, so nothing a script does to its filesystem outlives the run.
type RuntimePool struct {
	pool     chan *qjs.Runtime
	size     int
	memLimit int           // bytes, passed as qjs.Option.MemoryLimit
	timeout  time.Duration // wall-clock limit of one execution
	rootDir  string        // parent of the per-runtime directories

	mu   sync.Mutex
	dirs map[*qjs.Runtime]string // per-runtime filesystem root
}

// NewRuntimePool creates a pool of pre-warmed QJS runtimes. Each runtime is
// configured with the given memory limit (in megabytes) and eval timeout.
// Returns an error if the working directory or any runtime fails to initialize.
func NewRuntimePool(size int, memLimitMB int, timeout time.Duration) (*RuntimePool, error) {
	rootDir, err := os.MkdirTemp("", "voidllm-runtime-*")
	if err != nil {
		return nil, fmt.Errorf("create runtime directory: %w", err)
	}

	p := &RuntimePool{
		pool:     make(chan *qjs.Runtime, size),
		size:     size,
		memLimit: memLimitMB * 1024 * 1024,
		timeout:  timeout,
		rootDir:  rootDir,
		dirs:     make(map[*qjs.Runtime]string),
	}
	for i := 0; i < size; i++ {
		rt, err := p.newRuntime(context.Background(), i == 0)
		if err != nil {
			p.Close()
			return nil, fmt.Errorf("init runtime %d/%d: %w", i+1, size, err)
		}
		p.pool <- rt
	}
	return p, nil
}

// Timeout returns the wall-clock limit applied to one execution; zero means
// no limit.
func (p *RuntimePool) Timeout() time.Duration {
	return p.timeout
}

// newRuntime creates and configures a single QJS runtime with the pool's
// memory limit applied via qjs.Option. The provided context is
// embedded into the runtime; with CloseOnContextDone set, cancelling it
// terminates the WASM execution. Stdout and Stderr are discarded. The
// runtime's filesystem root is a fresh empty directory without write
// permission, removed again by discard.
func (p *RuntimePool) newRuntime(ctx context.Context, rebuild bool) (*qjs.Runtime, error) {
	dir, err := os.MkdirTemp(p.rootDir, "rt-*")
	if err != nil {
		return nil, fmt.Errorf("create runtime filesystem: %w", err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		removeRuntimeDir(dir)
		return nil, fmt.Errorf("restrict runtime filesystem: %w", err)
	}
	rebuildEngine := false
	if rebuild {
		engineConfigOnce.Do(func() { rebuildEngine = true })
	}
	rt, err := qjs.New(qjs.Option{
		DisableBuildCache:  rebuildEngine,
		CWD:                dir,
		Context:            ctx,
		CloseOnContextDone: true,
		MemoryLimit:        p.memLimit,
		Stdout:             io.Discard,
		Stderr:             io.Discard,
	})
	if err != nil {
		removeRuntimeDir(dir)
		return nil, err
	}
	p.mu.Lock()
	p.dirs[rt] = dir
	p.mu.Unlock()
	return rt, nil
}

// discard closes rt and removes its filesystem root. A runtime damaged by the
// script can fail to shut down cleanly; that failure is contained here and
// never reaches the caller.
func (p *RuntimePool) discard(rt *qjs.Runtime) {
	if rt == nil {
		return
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.LogAttrs(context.Background(), slog.LevelWarn, "code mode runtime shutdown failed")
			}
		}()
		rt.Close()
	}()
	p.mu.Lock()
	dir, ok := p.dirs[rt]
	delete(p.dirs, rt)
	p.mu.Unlock()
	if ok {
		removeRuntimeDir(dir)
	}
}

// Acquire retrieves a slot from the pool, blocking until one is available or
// the context is cancelled. It then creates a fresh runtime bound to the
// provided context so that context cancellation terminates WASM execution via
// wazero's CloseOnContextDone mechanism.
func (p *RuntimePool) Acquire(ctx context.Context) (*qjs.Runtime, error) {
	rt, _, err := p.acquire(ctx, 0)
	return rt, err
}

// acquire is Acquire with an optional execution limit. When limit is positive
// the returned context expires after limit, counted from the moment a slot
// was obtained, and is the one the runtime is bound to; the caller must call
// the returned cancel function when the execution ends.
func (p *RuntimePool) acquire(ctx context.Context, limit time.Duration) (*qjs.Runtime, *runContext, error) {
	// Block until a pool slot is free or the caller gives up.
	select {
	case slot := <-p.pool:
		// Discard the slot runtime: create a fresh runtime bound to the
		// caller's context so that cancellation terminates the WASM instance.
		p.discard(slot)
		rc := newRunContext(ctx, limit)
		rt, err := p.newRuntime(rc.ctx, false)
		if err != nil {
			rc.cancel()
			// Failed to create the execution runtime. Try to restore the
			// slot with a background runtime so the pool doesn't shrink.
			if replacement, replErr := p.newRuntime(context.Background(), false); replErr == nil {
				p.pool <- replacement
			}
			return nil, nil, fmt.Errorf("create execution runtime: %w", err)
		}
		return rt, rc, nil
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

// runContext is the context one execution runs under.
type runContext struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// newRunContext derives the execution context from parent, with a deadline
// when limit is positive.
func newRunContext(parent context.Context, limit time.Duration) *runContext {
	rc := &runContext{}
	if limit > 0 {
		rc.ctx, rc.cancel = context.WithTimeout(parent, limit)
	} else {
		rc.ctx, rc.cancel = context.WithCancel(parent)
	}
	return rc
}

// Release returns a pool slot after execution completes. The used runtime is
// always discarded (regardless of the healthy flag) because Code Mode never
// reuses a runtime, and a fresh replacement is placed back into the pool to
// maintain the concurrency limit. A failure while shutting the used runtime
// down is contained and does not affect the replacement.
func (p *RuntimePool) Release(rt *qjs.Runtime, _ bool) {
	p.discard(rt)
	fresh, err := p.newRuntime(context.Background(), false)
	if err != nil {
		slog.LogAttrs(context.Background(), slog.LevelWarn, "code mode runtime replacement failed")
		return
	}
	select {
	case p.pool <- fresh:
	default:
		// Pool is full (should not occur with correct Acquire/Release pairing).
		p.discard(fresh)
	}
}

// Close drains all idle runtimes from the pool and closes them, releasing
// their associated WASM resources, and removes the runtime directory. Close
// must not be called concurrently with Acquire or Release.
func (p *RuntimePool) Close() {
	close(p.pool)
	for rt := range p.pool {
		p.discard(rt)
	}
	removeRuntimeDir(p.rootDir)
}

// Available returns the number of runtimes currently idle in the pool.
// This value is a snapshot and may change immediately after being read.
func (p *RuntimePool) Available() int {
	return len(p.pool)
}

// removeRuntimeDir deletes a runtime filesystem directory; a failure is
// logged and otherwise ignored, as it leaves only an empty directory behind.
func removeRuntimeDir(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		slog.LogAttrs(context.Background(), slog.LevelWarn, "code mode runtime directory removal failed",
			slog.String("error", err.Error()))
	}
}
