package harden

import (
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestDisableCoreDumps(t *testing.T) {
	if err := DisableCoreDumps(); err != nil {
		t.Fatalf("DisableCoreDumps: %v", err)
	}
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &lim); err != nil {
		t.Fatalf("Getrlimit: %v", err)
	}
	if lim.Cur != 0 || lim.Max != 0 {
		t.Fatalf("core limit = %d/%d, want 0/0", lim.Cur, lim.Max)
	}
}

func TestWatchParent(t *testing.T) {
	var mu sync.Mutex
	ppid := 4242
	get := func() int {
		mu.Lock()
		defer mu.Unlock()
		return ppid
	}
	gone := make(chan struct{}, 1)
	stop := WatchParent(get(), time.Millisecond, get, func() { gone <- struct{}{} })
	defer stop()
	select {
	case <-gone:
		t.Fatal("reported the parent gone while it is alive")
	case <-time.After(30 * time.Millisecond):
	}
	mu.Lock()
	ppid = 1
	mu.Unlock()
	select {
	case <-gone:
	case <-time.After(2 * time.Second):
		t.Fatal("a reparented process was not noticed")
	}
}

func TestWatchParentStop(t *testing.T) {
	var calls atomic.Int32
	var ppid atomic.Int32
	ppid.Store(7)
	stop := WatchParent(7, time.Millisecond, func() int { return int(ppid.Load()) }, func() { calls.Add(1) })
	stop()
	stop()
	ppid.Store(1)
	time.Sleep(20 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatal("onGone called after stop")
	}
}

func TestWatchParentChecksAtOnce(t *testing.T) {
	gone := make(chan struct{}, 1)
	// The expected parent differs from the real one: the first check, not the
	// first tick of a long interval, must notice.
	stop := WatchParent(1234, time.Hour, func() int { return 99 }, func() { gone <- struct{}{} })
	defer stop()
	select {
	case <-gone:
	case <-time.After(2 * time.Second):
		t.Fatal("a wrong parent id was not noticed at the first check")
	}
	alive := make(chan struct{}, 1)
	stop2 := WatchParent(99, time.Hour, func() int { return 99 }, func() { alive <- struct{}{} })
	defer stop2()
	select {
	case <-alive:
		t.Fatal("the right parent id was reported gone")
	case <-time.After(50 * time.Millisecond):
	}
}
