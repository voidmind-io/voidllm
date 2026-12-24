package auth

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// evictWhile runs EvictStale over and over while n goroutines call fn once each.
func evictWhile(th *LoginThrottle, n int, fn func()) {
	var callers, evictor sync.WaitGroup
	var done atomic.Bool
	start := make(chan struct{})
	evictor.Go(func() {
		<-start
		for !done.Load() {
			th.EvictStale()
		}
	})
	for range n {
		callers.Go(func() {
			<-start
			fn()
		})
	}
	close(start)
	callers.Wait()
	done.Store(true)
	evictor.Wait()
}

func TestEvictStale_ConcurrentLosesNoAttempt(t *testing.T) {
	t.Parallel()

	cur := time.Date(2024, 1, 1, 12, 0, 30, 0, time.UTC)
	th := newThrottleWithClock(&cur)
	for round := range 1000 {
		// The entry of the previous round is stale here.
		cur = cur.Add(time.Minute)
		var passed atomic.Int64
		evictWhile(th, 2*loginMaxAttemptsPerIPPerMinute, func() {
			if th.Allow("1.1.1.1", "") == nil {
				passed.Add(1)
			}
		})
		if got := passed.Load(); got != loginMaxAttemptsPerIPPerMinute {
			t.Fatalf("round %d: passed = %d, want %d", round, got, loginMaxAttemptsPerIPPerMinute)
		}
	}
}

func TestEvictStale_ConcurrentLosesNoFailure(t *testing.T) {
	t.Parallel()

	cur := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	th := newThrottleWithClock(&cur)
	for round := range 1000 {
		// An entry without failures is one EvictStale removes.
		th.RecordSuccess("a@example.com")
		evictWhile(th, loginLockoutThreshold, func() { th.RecordFailure("a@example.com") })
		if err := th.Allow("1.1.1.1", "a@example.com"); !errors.Is(err, ErrTooManyAttempts) {
			t.Fatalf("round %d: %v, want ErrTooManyAttempts", round, err)
		}
		// Each round starts below the per-address limit again.
		cur = cur.Add(time.Minute)
	}
}

func TestEvictStale_MarksRemovedEntries(t *testing.T) {
	t.Parallel()

	cur := time.Date(2024, 1, 1, 12, 0, 30, 0, time.UTC)
	th := newThrottleWithClock(&cur)
	mustAllow(t, th, "1.1.1.1", "a@example.com")
	oldIP := th.loadOrCreateIP("1.1.1.1")
	oldAccount := th.loadOrCreateAccount("a@example.com")

	cur = cur.Add(time.Minute)
	th.EvictStale()
	if !oldIP.evicted || !oldAccount.evicted {
		t.Fatalf("evicted = %v (address), %v (account), want both", oldIP.evicted, oldAccount.evicted)
	}

	mustAllow(t, th, "1.1.1.1", "")
	th.RecordFailure("a@example.com")
	if e := th.loadOrCreateIP("1.1.1.1"); e == oldIP || e.count != 1 {
		t.Errorf("address entry reused = %v, count = %d, want a new one with 1", e == oldIP, e.count)
	}
	if e := th.loadOrCreateAccount("a@example.com"); e == oldAccount || e.failures != 1 {
		t.Errorf("account entry reused = %v, failures = %d, want a new one with 1", e == oldAccount, e.failures)
	}
}

// A time read under the entry lock cannot be older than the one that opened the
// stored window, so a slow caller never resets a newer window.
func TestAllow_ReadsClockUnderEntryLocks(t *testing.T) {
	t.Parallel()

	now := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	var th *LoginThrottle
	var held []bool
	th = NewLoginThrottleWithClock(func() time.Time {
		ip := th.loadOrCreateIP("1.1.1.1")
		account := th.loadOrCreateAccount("a@example.com")
		ipHeld, accountHeld := !ip.mu.TryLock(), !account.mu.TryLock()
		if !ipHeld {
			ip.mu.Unlock()
		}
		if !accountHeld {
			account.mu.Unlock()
		}
		held = append(held, ipHeld || accountHeld)
		return now
	})
	// The clock is only read for an account that has a lockout.
	th.loadOrCreateAccount("a@example.com").lockedUntil = now.Add(time.Minute)
	if err := th.Allow("1.1.1.1", "a@example.com"); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("Allow: %v, want ErrTooManyAttempts", err)
	}

	if len(held) != 2 || !held[0] || !held[1] {
		t.Errorf("entry lock held per clock reading = %v, want [true true]", held)
	}
}

func TestEvictStale_ClockSetBackRemovesAddressEntry(t *testing.T) {
	t.Parallel()

	start := time.Date(2024, 1, 1, 12, 0, 30, 0, time.UTC)
	cur := start.Add(time.Hour)
	th := newThrottleWithClock(&cur)
	mustAllow(t, th, "1.1.1.1", "")

	cur = start
	th.EvictStale()
	if n := th.TrackedIPs(); n != 0 {
		t.Errorf("tracked addresses = %d, want 0", n)
	}
}

func TestAllow_ClockSetBackStartsOver(t *testing.T) {
	t.Parallel()

	start := time.Date(2024, 1, 1, 12, 0, 30, 0, time.UTC)
	cur := start.Add(time.Hour)
	th := newThrottleWithClock(&cur)
	for range loginMaxAttemptsPerIPPerMinute {
		mustAllow(t, th, "1.1.1.1", "")
	}

	cur = start
	for range loginMaxAttemptsPerIPPerMinute {
		mustAllow(t, th, "1.1.1.1", "")
	}
	if err := th.Allow("1.1.1.1", ""); !errors.Is(err, ErrTooManyAttempts) {
		t.Errorf("over the limit: %v, want ErrTooManyAttempts", err)
	}
}
