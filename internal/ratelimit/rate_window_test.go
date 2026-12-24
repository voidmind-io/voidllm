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

func TestCheckRate_LateCallerDoesNotResetNewerWindow(t *testing.T) {
	t.Parallel()

	for _, tc := range windowLimits {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			boundary := time.Date(2026, 3, 11, 0, 0, 0, 0, time.UTC)
			now := boundary
			rl := NewRateLimiterWithClock(func() time.Time { return now })
			s := Scopes{KeyID: "k", OrgID: "o"}
			for i := range 19 {
				if err := rl.CheckRate(s, tc.limits); err != nil {
					t.Fatalf("request %d: %v", i+1, err)
				}
			}

			// A late caller takes the last slot of the newer window.
			now = boundary.Add(-time.Millisecond)
			if err := rl.CheckRate(s, tc.limits); err != nil {
				t.Fatalf("late caller with a free slot: %v", err)
			}
			err := rl.CheckRate(s, tc.limits)
			var limitErr *LimitError
			if !errors.As(err, &limitErr) {
				t.Fatalf("late caller on a full window: error = %v, want *LimitError", err)
			}
			if want := tc.window + time.Millisecond; limitErr.RetryAfter != want {
				t.Errorf("RetryAfter = %v, want %v", limitErr.RetryAfter, want)
			}

			now = boundary
			if err := rl.CheckRate(s, tc.limits); !errors.Is(err, ErrRateLimitExceeded) {
				t.Errorf("after the late caller: error = %v, want ErrRateLimitExceeded", err)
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

	jumps := map[string]time.Duration{"minute": time.Hour, "day": 24 * time.Hour}
	for _, tc := range windowLimits {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := newWindowClock()
			rl := NewRateLimiterWithClock(clock.now)
			s := Scopes{KeyID: "k", OrgID: "o"}

			clock.advance(jumps[tc.name])
			for i := range 20 {
				if err := rl.CheckRate(s, tc.limits); err != nil {
					t.Fatalf("request %d with the jumped clock: %v", i+1, err)
				}
			}
			clock.advance(-jumps[tc.name])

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

func TestEvictStale_FutureEntries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		ahead    time.Duration
		minute   bool
		dayEntry bool
	}{
		{name: "one minute ahead is kept", ahead: time.Minute, minute: true, dayEntry: true},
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

			if _, ok := rl.minuteCounters.Load("key:k"); ok != tc.minute {
				t.Errorf("minute entry present = %v, want %v", ok, tc.minute)
			}
			if _, ok := rl.dayCounters.Load("key:k"); ok != tc.dayEntry {
				t.Errorf("day entry present = %v, want %v", ok, tc.dayEntry)
			}
		})
	}
}

func TestCheckRate_RetryAfterWithMinuteAndDayLimitReached(t *testing.T) {
	t.Parallel()

	midnight := time.Date(2026, 3, 11, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		// fill is when the limits are used up, reject when the rejected
		// request reads the clock.
		fill, reject time.Time
		limits       Limits
		// openNextMinute uses up the minute after midnight without touching
		// the day counter.
		openNextMinute bool
		want           time.Duration
	}{
		{
			name:   "day ends later",
			fill:   midnight.Add(-12 * time.Hour),
			reject: midnight.Add(-12 * time.Hour),
			limits: Limits{RequestsPerMinute: 1, RequestsPerDay: 1},
			want:   12 * time.Hour,
		},
		{
			// The late caller meets the minute of the new day, while the day
			// counter is still the full one of the day before.
			name:           "minute ends later",
			fill:           midnight.Add(-time.Second),
			reject:         midnight.Add(-time.Millisecond),
			limits:         Limits{RequestsPerMinute: 1, RequestsPerDay: 1},
			openNextMinute: true,
			want:           time.Minute + time.Millisecond,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := tc.fill
			rl := NewRateLimiterWithClock(func() time.Time { return now })
			s := Scopes{KeyID: "k", OrgID: "o"}
			l := ScopeLimits{Key: tc.limits}
			if err := rl.CheckRate(s, l); err != nil {
				t.Fatalf("CheckRate() error = %v, want nil", err)
			}
			if tc.openNextMinute {
				now = midnight
				minuteOnly := ScopeLimits{Key: Limits{RequestsPerMinute: 1}}
				if err := rl.CheckRate(s, minuteOnly); err != nil {
					t.Fatalf("CheckRate() in the next minute: %v", err)
				}
			}

			now = tc.reject
			err := rl.CheckRate(s, l)
			var limitErr *LimitError
			if !errors.As(err, &limitErr) {
				t.Fatalf("CheckRate() error = %v, want *LimitError", err)
			}
			if limitErr.RetryAfter != tc.want {
				t.Errorf("RetryAfter = %v, want %v", limitErr.RetryAfter, tc.want)
			}
		})
	}
}
