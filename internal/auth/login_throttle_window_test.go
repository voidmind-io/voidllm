package auth

import (
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// waitForLockWaiters yields until n goroutines inside the throttle are blocked
// on a mutex. Waiters are woken in the order they blocked, so blocking them one
// after the other fixes the order in which they run.
func waitForLockWaiters(n int) {
	buf := make([]byte, 1<<20)
	for {
		blocked := 0
		for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			header, _, _ := strings.Cut(g, "\n")
			if strings.Contains(header, "[sync.Mutex.Lock") && strings.Contains(g, "(*LoginThrottle)") {
				blocked++
			}
		}
		if blocked >= n {
			return
		}
		runtime.Gosched()
	}
}

// evictBefore runs EvictStale and then write while the entry guarded by mu is
// held, so write has looked the entry up before the eviction removes it.
func evictBefore(th *LoginThrottle, mu *sync.Mutex, write func()) {
	var wg sync.WaitGroup
	mu.Lock()
	wg.Go(th.EvictStale)
	waitForLockWaiters(1)
	wg.Go(write)
	waitForLockWaiters(2)
	mu.Unlock()
	wg.Wait()
}

// Not parallel: waitForLockWaiters looks at every goroutine of the process.
func TestEvictStale_KeepsAttemptOfWaitingCaller(t *testing.T) {
	cur := time.Date(2024, 1, 1, 12, 0, 30, 0, time.UTC)
	th := newThrottleWithClock(&cur)
	mustAllow(t, th, "1.1.1.1", "")
	v, _ := th.ipCounters.Load("1.1.1.1")
	cur = cur.Add(time.Minute)

	var err error
	evictBefore(th, &v.(*ipEntry).mu, func() { err = th.Allow("1.1.1.1", "") })

	if err != nil {
		t.Fatalf("Allow: %v", err)
	}
	v, ok := th.ipCounters.Load("1.1.1.1")
	if !ok {
		t.Fatal("attempt lost: no entry for the address")
	}
	if got := v.(*ipEntry).count; got != 1 {
		t.Errorf("count = %d, want 1", got)
	}
}

// Not parallel: waitForLockWaiters looks at every goroutine of the process.
func TestEvictStale_KeepsFailureOfWaitingCaller(t *testing.T) {
	cur := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	th := newThrottleWithClock(&cur)
	th.RecordSuccess("a@example.com")
	v, _ := th.accounts.Load("a@example.com")

	evictBefore(th, &v.(*accountEntry).mu, func() { th.RecordFailure("a@example.com") })

	v, ok := th.accounts.Load("a@example.com")
	if !ok {
		t.Fatal("failure lost: no entry for the account")
	}
	if got := v.(*accountEntry).failures; got != 1 {
		t.Errorf("failures = %d, want 1", got)
	}
}

func TestAllow_PausedCallerKeepsNewerWindow(t *testing.T) {
	t.Parallel()

	real := time.Date(2024, 1, 1, 12, 1, 0, 0, time.UTC)
	var stale time.Time
	th := NewLoginThrottleWithClock(func() time.Time {
		if at := stale; !at.IsZero() {
			stale = time.Time{}
			return at
		}
		return real
	})
	for range loginMaxAttemptsPerIPPerMinute {
		mustAllow(t, th, "1.1.1.1", "")
	}

	stale = real.Add(-time.Second)
	if err := th.Allow("1.1.1.1", ""); !errors.Is(err, ErrTooManyAttempts) {
		t.Errorf("paused caller: %v, want ErrTooManyAttempts", err)
	}
	if err := th.Allow("1.1.1.1", ""); !errors.Is(err, ErrTooManyAttempts) {
		t.Errorf("after the paused caller: %v, want ErrTooManyAttempts", err)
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
