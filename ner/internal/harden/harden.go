// Package harden applies process-level protections of the helper.
package harden

import (
	"fmt"
	"sync"
	"syscall"
	"time"
)

// DisableCoreDumps sets RLIMIT_CORE to zero for the process, so a crash never
// writes memory (which holds request text) to disk.
func DisableCoreDumps() error {
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 0, Max: 0}); err != nil {
		return fmt.Errorf("set core limit: %w", err)
	}
	return nil
}

// WatchParent calls onGone once when the parent process id is not initial:
// at the first check, which happens at once, and then every interval. It
// means which means the parent died and the process was reparented. It
// covers systems without a parent death signal (Linux has one, set by the
// parent when it starts the helper). getppid is os.Getppid in production. The
// returned function stops the watcher; it is safe to call more than once.
func WatchParent(initial int, interval time.Duration, getppid func() int, onGone func()) (stop func()) {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		if getppid() != initial {
			select {
			case <-done:
			default:
				onGone()
			}
			return
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if getppid() != initial {
					onGone()
					return
				}
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}
