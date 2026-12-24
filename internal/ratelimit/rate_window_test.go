package ratelimit

import (
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// windowClock is a settable clock that is safe for concurrent use.
type windowClock struct{ nanos atomic.Int64 }

func newWindowClock() *windowClock {
	c := &windowClock{}
	c.nanos.Store(time.Date(2026, 3, 10, 12, 0, 30, 0, time.UTC).UnixNano())
	return c
}

func (c *windowClock) now() time.Time          { return time.Unix(0, c.nanos.Load()).UTC() }
func (c *windowClock) advance(d time.Duration) { c.nanos.Add(int64(d)) }

// concurrentChecks runs n CheckRate calls released at the same moment and
// returns how many passed.
func concurrentChecks(rl *RateLimiter, s Scopes, l ScopeLimits, n int) int {
	var (
		passed atomic.Int64
		wg     sync.WaitGroup
	)
	start := make(chan struct{})
	for range n {
		wg.Go(func() {
			<-start
			if rl.CheckRate(s, l) == nil {
				passed.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()
	return int(passed.Load())
}

// windowLimits are the request limits the window tests run with.
var windowLimits = []struct {
	name   string
	window time.Duration
	limits ScopeLimits
}{
	{"minute", time.Minute, ScopeLimits{Key: Limits{RequestsPerMinute: 20}}},
	{"day", 24 * time.Hour, ScopeLimits{Key: Limits{RequestsPerDay: 20}}},
}

func TestCheckRate_ConcurrentRolloverFromFullWindow(t *testing.T) {
	t.Parallel()

	for _, tc := range windowLimits {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := newWindowClock()
			rl := NewRateLimiterWithClock(clock.now)
			s := Scopes{KeyID: "k", OrgID: "o"}
			// The first round creates the entry, every later one rolls over a
			// full window.
			for round := range 300 {
				if got := concurrentChecks(rl, s, tc.limits, 60); got != 20 {
					t.Fatalf("round %d: passed = %d, want 20", round, got)
				}
				clock.advance(tc.window)
			}
		})
	}
}

// The old window is nearly empty here, so a count lost during the rollover
// shows as more requests passing than the limit allows.
func TestCheckRate_ConcurrentRolloverFromBarelyUsedWindow(t *testing.T) {
	t.Parallel()

	for _, tc := range windowLimits {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := newWindowClock()
			rl := NewRateLimiterWithClock(clock.now)
			s := Scopes{KeyID: "k", OrgID: "o"}
			for round := range 300 {
				if err := rl.CheckRate(s, tc.limits); err != nil {
					t.Fatalf("round %d: first request: %v", round, err)
				}
				clock.advance(tc.window)
				if got := concurrentChecks(rl, s, tc.limits, 60); got != 20 {
					t.Fatalf("round %d: passed = %d, want 20", round, got)
				}
				clock.advance(tc.window)
			}
		})
	}
}

func TestCheckRate_NoWrongRejectionAfterRollover(t *testing.T) {
	t.Parallel()

	for _, tc := range windowLimits {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := newWindowClock()
			rl := NewRateLimiterWithClock(clock.now)
			s := Scopes{KeyID: "k", OrgID: "o"}
			for round := range 1000 {
				if got := concurrentChecks(rl, s, tc.limits, 20); got != 20 {
					t.Fatalf("round %d: passed = %d, want 20", round, got)
				}
				clock.advance(tc.window)
			}
		})
	}
}

// pausedClock reads real, except for the one reading after pause: a caller that
// read the clock and was then held up.
type pausedClock struct {
	real  time.Time
	stale time.Time
}

func (c *pausedClock) pause(at time.Time) { c.stale = at }

func (c *pausedClock) now() time.Time {
	if at := c.stale; !at.IsZero() {
		c.stale = time.Time{}
		return at
	}
	return c.real
}

func TestCheckRate_PausedCallerCountsInNewerWindow(t *testing.T) {
	t.Parallel()

	for _, tc := range windowLimits {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			boundary := time.Date(2026, 3, 11, 0, 0, 0, 0, time.UTC)
			clock := &pausedClock{real: boundary}
			rl := NewRateLimiterWithClock(clock.now)
			s := Scopes{KeyID: "k", OrgID: "o"}
			for i := range 19 {
				if err := rl.CheckRate(s, tc.limits); err != nil {
					t.Fatalf("request %d: %v", i+1, err)
				}
			}

			// The paused caller takes the last slot of the newer window.
			clock.pause(boundary.Add(-2 * tc.window))
			if err := rl.CheckRate(s, tc.limits); err != nil {
				t.Fatalf("paused caller with a free slot: %v", err)
			}
			clock.pause(boundary.Add(-2 * tc.window))
			err := rl.CheckRate(s, tc.limits)
			var limitErr *LimitError
			if !errors.As(err, &limitErr) {
				t.Fatalf("paused caller on a full window: error = %v, want *LimitError", err)
			}
			if limitErr.RetryAfter != tc.window {
				t.Errorf("RetryAfter = %v, want %v", limitErr.RetryAfter, tc.window)
			}

			if err := rl.CheckRate(s, tc.limits); !errors.Is(err, ErrRateLimitExceeded) {
				t.Errorf("after the paused caller: error = %v, want ErrRateLimitExceeded", err)
			}
		})
	}
}

// A newer clock reading in the minute window also applies to the day window of
// the same request.
func TestCheckRate_PausedCallerUsesOneTimeForBothWindows(t *testing.T) {
	t.Parallel()

	midnight := time.Date(2026, 3, 11, 0, 0, 0, 0, time.UTC)
	clock := &pausedClock{real: midnight}
	rl := NewRateLimiterWithClock(clock.now)
	s := Scopes{KeyID: "k", OrgID: "o"}
	if err := rl.CheckRate(s, ScopeLimits{Key: Limits{RequestsPerMinute: 5}}); err != nil {
		t.Fatalf("CheckRate() error = %v, want nil", err)
	}

	clock.pause(midnight.Add(-2 * time.Minute))
	if err := rl.CheckRate(s, ScopeLimits{Key: Limits{RequestsPerMinute: 5, RequestsPerDay: 5}}); err != nil {
		t.Fatalf("paused caller: CheckRate() error = %v, want nil", err)
	}

	v, ok := rl.dayCounters.Load("key:k")
	if !ok {
		t.Fatal("day counter missing")
	}
	if got, _ := unpackState(v.(*counterEntry).state.Load()); got != windowIndex(midnight, day) {
		t.Errorf("day window = %d, want %d", got, windowIndex(midnight, day))
	}
}

func TestEvictStale_PausedEvictionKeepsCurrentWindow(t *testing.T) {
	t.Parallel()

	for _, tc := range windowLimits {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			boundary := time.Date(2026, 3, 11, 0, 0, 0, 0, time.UTC)
			clock := &pausedClock{real: boundary}
			rl := NewRateLimiterWithClock(clock.now)
			s := Scopes{KeyID: "k", OrgID: "o"}
			for i := range 20 {
				if err := rl.CheckRate(s, tc.limits); err != nil {
					t.Fatalf("request %d: %v", i+1, err)
				}
			}

			clock.pause(boundary.Add(-2 * tc.window))
			rl.EvictStale()

			if err := rl.CheckRate(s, tc.limits); !errors.Is(err, ErrRateLimitExceeded) {
				t.Errorf("after eviction: error = %v, want ErrRateLimitExceeded", err)
			}
		})
	}
}

func TestEvictStale_ConcurrentRolloverLosesNoRequest(t *testing.T) {
	t.Parallel()

	clock := newWindowClock()
	rl := NewRateLimiterWithClock(clock.now)
	l := ScopeLimits{Key: Limits{RequestsPerMinute: 5}}
	s := Scopes{KeyID: "k", OrgID: "o"}
	for round := range 1000 {
		// The entry of the previous round is stale here.
		var wg sync.WaitGroup
		wg.Go(rl.EvictStale)
		passed := concurrentChecks(rl, s, l, 5)
		wg.Wait()
		passed += concurrentChecks(rl, s, l, 5)
		if passed != 5 {
			t.Fatalf("round %d: passed = %d, want 5", round, passed)
		}
		clock.advance(time.Minute)
	}
}

func TestCheckRate_EvictedEntryIsReplaced(t *testing.T) {
	t.Parallel()

	rl := newFixedRateLimiter()
	evicted := &counterEntry{}
	evicted.state.Store(evictedState)
	rl.minuteCounters.Store("key:k", evicted)
	s := Scopes{KeyID: "k", OrgID: "o"}
	l := ScopeLimits{Key: Limits{RequestsPerMinute: 1}}

	if err := rl.CheckRate(s, l); err != nil {
		t.Fatalf("first CheckRate() error = %v, want nil", err)
	}
	if err := rl.CheckRate(s, l); !errors.Is(err, ErrRateLimitExceeded) {
		t.Errorf("second CheckRate() error = %v, want ErrRateLimitExceeded", err)
	}
}

func TestCheckRate_LimitAboveCountRangeIsClamped(t *testing.T) {
	t.Parallel()

	if math.MaxInt == math.MaxInt32 {
		t.Skip("int cannot exceed the count range")
	}
	rl := newFixedRateLimiter()
	limit := uint64(math.MaxUint32) + 1
	s := Scopes{KeyID: "k", OrgID: "o"}
	l := ScopeLimits{Key: Limits{RequestsPerMinute: int(limit)}}
	// A limit truncated to 32 bits would be 0 and reject.
	if err := rl.CheckRate(s, l); err != nil {
		t.Fatalf("CheckRate() error = %v, want nil", err)
	}
}

func TestCheckRate_ClockJumpForwardAndBack(t *testing.T) {
	t.Parallel()

	starts := map[string]time.Time{
		"mid-day":            time.Date(2026, 3, 10, 12, 0, 30, 0, time.UTC),
		"last minute of day": time.Date(2026, 3, 10, 23, 59, 30, 0, time.UTC),
	}
	for _, tc := range windowLimits {
		for startName, start := range starts {
			for _, jump := range []time.Duration{tc.window, 60 * tc.window} {
				t.Run(tc.name+"/"+startName+"/"+jump.String(), func(t *testing.T) {
					t.Parallel()
					now := start.Add(jump)
					rl := NewRateLimiterWithClock(func() time.Time { return now })
					s := Scopes{KeyID: "k", OrgID: "o"}
					for i := range 20 {
						if err := rl.CheckRate(s, tc.limits); err != nil {
							t.Fatalf("request %d with the jumped clock: %v", i+1, err)
						}
					}

					now = start
					for i := range 20 {
						if err := rl.CheckRate(s, tc.limits); err != nil {
							t.Fatalf("request %d after the correction: %v", i+1, err)
						}
					}
					err := rl.CheckRate(s, tc.limits)
					var limitErr *LimitError
					if !errors.As(err, &limitErr) {
						t.Fatalf("over the limit: error = %v, want *LimitError", err)
					}
					if limitErr.RetryAfter > tc.window {
						t.Errorf("RetryAfter = %v, want at most %v", limitErr.RetryAfter, tc.window)
					}
				})
			}
		}
	}
}

func TestEvictStale_FutureEntries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		ahead    time.Duration
		dayEntry bool
	}{
		{name: "one minute ahead", ahead: time.Minute, dayEntry: true},
		{name: "one hour ahead", ahead: time.Hour, dayEntry: true},
		{name: "one day ahead", ahead: 24 * time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := newWindowClock()
			rl := NewRateLimiterWithClock(clock.now)
			l := ScopeLimits{Key: Limits{RequestsPerMinute: 1, RequestsPerDay: 1}}

			clock.advance(tc.ahead)
			if err := rl.CheckRate(Scopes{KeyID: "k", OrgID: "o"}, l); err != nil {
				t.Fatalf("CheckRate() error = %v, want nil", err)
			}
			clock.advance(-tc.ahead)
			rl.EvictStale()

			if _, ok := rl.minuteCounters.Load("key:k"); ok {
				t.Error("minute entry of a future window still present")
			}
			if _, ok := rl.dayCounters.Load("key:k"); ok != tc.dayEntry {
				t.Errorf("day entry present = %v, want %v", ok, tc.dayEntry)
			}
		})
	}
}

func TestCheckRate_RetryAfterWithMinuteAndDayLimitReached(t *testing.T) {
	t.Parallel()

	noon := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	rl := NewRateLimiterWithClock(func() time.Time { return noon })
	s := Scopes{KeyID: "k", OrgID: "o"}
	l := ScopeLimits{Key: Limits{RequestsPerMinute: 1, RequestsPerDay: 1}}
	if err := rl.CheckRate(s, l); err != nil {
		t.Fatalf("CheckRate() error = %v, want nil", err)
	}
	retryAfter := func() time.Duration {
		t.Helper()
		err := rl.CheckRate(s, l)
		var limitErr *LimitError
		if !errors.As(err, &limitErr) {
			t.Fatalf("CheckRate() error = %v, want *LimitError", err)
		}
		return limitErr.RetryAfter
	}

	if got := retryAfter(); got != 12*time.Hour {
		t.Errorf("both limits reached: RetryAfter = %v, want %v", got, 12*time.Hour)
	}

	// A full day window ahead of the clock does not block.
	v, ok := rl.dayCounters.Load("key:k")
	if !ok {
		t.Fatal("day counter missing")
	}
	v.(*counterEntry).state.Store(packState(windowIndex(noon, day)+1, 1))
	if got := retryAfter(); got != time.Minute {
		t.Errorf("day window ahead: RetryAfter = %v, want %v", got, time.Minute)
	}
}
