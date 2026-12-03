package ratelimit

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// ErrRateLimitExceeded is returned by CheckRate when a rate limit is exceeded.
var ErrRateLimitExceeded = errors.New("rate limit exceeded")

// ErrTokenRateExceeded is returned by CheckTokenRate when a tokens-per-minute
// limit is reached.
var ErrTokenRateExceeded = errors.New("token rate limit exceeded")

// counterEntry holds an atomic request counter and the start of its current
// sliding window, both stored as Unix seconds. mu is held only during the
// window rollover path; the common case (same window) is entirely lock-free.
type counterEntry struct {
	count       atomic.Int64
	windowStart atomic.Int64
	mu          sync.Mutex
}

// Compile-time assertions: RateLimiter implements Checker and the token rate
// interfaces.
var (
	_ Checker           = (*RateLimiter)(nil)
	_ TokenRateChecker  = (*RateLimiter)(nil)
	_ TokenRateRecorder = (*RateLimiter)(nil)
)

// RateLimiter enforces requests-per-minute and requests-per-day limits using
// in-memory atomic counters. It never calls the database.
type RateLimiter struct {
	minuteCounters sync.Map // scope string → *counterEntry
	dayCounters    sync.Map // scope string → *counterEntry
	tokenCounters  sync.Map // scope string → *tokenWindow, immutable and replaced on every update
	now            func() time.Time
}

// NewRateLimiter constructs a RateLimiter ready for use.
func NewRateLimiter() *RateLimiter {
	return &RateLimiter{now: time.Now}
}

// NewRateLimiterWithClock constructs a RateLimiter that reads the time from
// now. It exists so tests can move through window boundaries deterministically.
func NewRateLimiterWithClock(now func() time.Time) *RateLimiter {
	return &RateLimiter{now: now}
}

// scopeLimits pairs a counter scope with the rate limits that apply to it.
type scopeLimits struct {
	scope string
	rpm   int
	rpd   int
}

// CheckRate verifies rate limits for the key, user (if non-empty), team (if
// non-empty), and org scopes, in that order. Each scope is checked against its
// own limits independently; a request must pass all scopes, so the most
// restrictive limit in the hierarchy effectively wins. The user-scope counter
// is org-bound ("user:"+OrgID+":"+UserID) because per-user limits are defined
// on the org membership. Counters are incremented atomically on success via a
// CAS loop. Scopes already incremented when a later scope fails are not rolled
// back — the over-count by 1 is self-correcting at the next window reset.
// Returns ErrRateLimitExceeded if any limit is exceeded.
func (r *RateLimiter) CheckRate(s Scopes, l ScopeLimits) error {
	now := r.now().UTC()
	minuteWindow := now.Truncate(time.Minute).Unix()
	dayWindow := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Unix()

	checks := make([]scopeLimits, 0, 4)
	checks = append(checks, scopeLimits{
		scope: "key:" + s.KeyID,
		rpm:   l.Key.RequestsPerMinute,
		rpd:   l.Key.RequestsPerDay,
	})
	if s.UserID != "" {
		checks = append(checks, scopeLimits{
			scope: "user:" + s.OrgID + ":" + s.UserID,
			rpm:   l.User.RequestsPerMinute,
			rpd:   l.User.RequestsPerDay,
		})
	}
	if s.TeamID != "" {
		checks = append(checks, scopeLimits{
			scope: "team:" + s.TeamID,
			rpm:   l.Team.RequestsPerMinute,
			rpd:   l.Team.RequestsPerDay,
		})
	}
	checks = append(checks, scopeLimits{
		scope: "org:" + s.OrgID,
		rpm:   l.Org.RequestsPerMinute,
		rpd:   l.Org.RequestsPerDay,
	})

	for _, c := range checks {
		if c.rpm > 0 {
			entry := r.loadOrCreate(&r.minuteCounters, c.scope)
			if !r.tryIncrement(entry, minuteWindow, int64(c.rpm)) {
				retry := now.Truncate(time.Minute).Add(time.Minute).Sub(now)
				// When the day budget of this scope is exhausted too, the
				// request stays blocked until the day window resets.
				if c.rpd > 0 {
					day := r.loadOrCreate(&r.dayCounters, c.scope)
					if day.windowStart.Load() == dayWindow && day.count.Load() >= int64(c.rpd) {
						retry = nextUTCMidnight(now).Sub(now)
					}
				}
				return &LimitError{Err: ErrRateLimitExceeded, RetryAfter: retry}
			}
		}
		if c.rpd > 0 {
			entry := r.loadOrCreate(&r.dayCounters, c.scope)
			if !r.tryIncrement(entry, dayWindow, int64(c.rpd)) {
				return &LimitError{Err: ErrRateLimitExceeded, RetryAfter: nextUTCMidnight(now).Sub(now)}
			}
		}
	}

	return nil
}

// EvictStale removes counter entries whose window has expired. It should be
// called periodically (e.g. every 5 minutes) to reclaim memory for keys that
// are no longer active.
func (r *RateLimiter) EvictStale() {
	now := r.now().UTC()
	minuteWindow := now.Truncate(time.Minute).Unix()
	dayWindow := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Unix()

	r.minuteCounters.Range(func(key, value any) bool {
		if value.(*counterEntry).windowStart.Load() < minuteWindow {
			r.minuteCounters.Delete(key)
		}
		return true
	})
	r.dayCounters.Range(func(key, value any) bool {
		if value.(*counterEntry).windowStart.Load() < dayWindow {
			r.dayCounters.Delete(key)
		}
		return true
	})
	r.tokenCounters.Range(func(key, value any) bool {
		// Delete only the exact state that was seen stale; a concurrent add
		// that has replaced it leaves the entry alone.
		if w := value.(*tokenWindow); w.start < minuteWindow {
			r.tokenCounters.CompareAndDelete(key, w)
		}
		return true
	})
}

// loadOrCreate retrieves an existing counterEntry for the given scope key, or
// stores and returns a newly allocated one. The sync.Map value is always a
// *counterEntry.
func (r *RateLimiter) loadOrCreate(m *sync.Map, scope string) *counterEntry {
	if v, ok := m.Load(scope); ok {
		return v.(*counterEntry)
	}
	entry := &counterEntry{}
	actual, _ := m.LoadOrStore(scope, entry)
	return actual.(*counterEntry)
}

// tryIncrement atomically checks the limit and increments the counter using a
// CAS loop. Returns true if the request is allowed, false if the limit is
// exceeded.
//
// The common path (same window) is entirely lock-free: it reads the current
// count and CAS-increments it. The rollover path takes entry.mu to ensure that
// windowStart and count are updated atomically with respect to other rollovers
// — without the lock a goroutine that wins the windowStart CAS can have its
// count.Store(1) overwritten by a second goroutine that wins the count CAS
// before the Store completes.
func (r *RateLimiter) tryIncrement(entry *counterEntry, currentWindow int64, limit int64) bool {
	for {
		stored := entry.windowStart.Load()
		if stored == currentWindow {
			// Same window — lock-free CAS increment.
			cur := entry.count.Load()
			if cur >= limit {
				return false
			}
			if entry.count.CompareAndSwap(cur, cur+1) {
				return true
			}
			// A concurrent increment raced with us; retry.
			continue
		}

		// Window has rolled over — take the lock so that windowStart and the
		// reset count are updated as a single visible transition.
		entry.mu.Lock()
		if entry.windowStart.Load() != currentWindow {
			// We are still the first to roll over inside the lock.
			entry.windowStart.Store(currentWindow)
			entry.count.Store(1)
			entry.mu.Unlock()
			return true
		}
		// Another goroutine already rolled the window while we were acquiring
		// the lock. Fall through to the same-window path.
		entry.mu.Unlock()
	}
}

// tokenScopeKeys returns the counter scope keys of the scopes in mask, with the
// limit each carries in l. Scopes outside mask or without a limit are left out.
// The scope keys are those CheckRate uses; the key scope is the request key
// itself, not the budget lineage.
func tokenScopeKeys(s Scopes, l ScopeLimits, mask ScopeMask) (keys []string, limits []int64) {
	if mask&ScopeKey != 0 {
		keys = append(keys, "key:"+s.KeyID)
		limits = append(limits, l.Key.TokensPerMinute)
	}
	if mask&ScopeUser != 0 && s.UserID != "" {
		keys = append(keys, "user:"+s.OrgID+":"+s.UserID)
		limits = append(limits, l.User.TokensPerMinute)
	}
	if mask&ScopeTeam != 0 && s.TeamID != "" {
		keys = append(keys, "team:"+s.TeamID)
		limits = append(limits, l.Team.TokensPerMinute)
	}
	if mask&ScopeOrg != 0 {
		keys = append(keys, "org:"+s.OrgID)
		limits = append(limits, l.Org.TokensPerMinute)
	}
	return keys, limits
}

// tokenWindow is the token count of one minute window. It is immutable: every
// update stores a new value, so a reader always sees a window start together
// with the count that belongs to it.
type tokenWindow struct {
	start int64 // Unix seconds of the minute
	count int64
}

// CheckTokenRate returns a *LimitError wrapping ErrTokenRateExceeded when the
// tokens counted in the current minute have reached the limit of the key, user,
// team or org scope. Only scopes with a non-zero TokensPerMinute are consulted.
// RetryAfter is the exact time to the next minute boundary. The time is
// sampled after the counters are read; a counter of a minute that has ended by
// then is not counted, so a check that crosses a boundary never rejects on the
// old minute.
func (r *RateLimiter) CheckTokenRate(s Scopes, l ScopeLimits) error {
	keys, limits := tokenScopeKeys(s, l, l.TokenRateScopes(s))
	if len(keys) == 0 {
		return nil
	}
	seen := make([]*tokenWindow, len(keys))
	for i, k := range keys {
		if v, ok := r.tokenCounters.Load(k); ok {
			seen[i] = v.(*tokenWindow)
		}
	}
	now := r.now().UTC()
	window := now.Truncate(time.Minute).Unix()
	for i, w := range seen {
		if w != nil && w.start == window && w.count >= limits[i] {
			return &LimitError{Err: ErrTokenRateExceeded, RetryAfter: nextMinute(now).Sub(now)}
		}
	}
	return nil
}

// AddTokens adds tokens to the current minute of every scope in mask. A scope
// whose counter belongs to an older minute starts over; an add for a minute
// older than the stored one (a late writer) is dropped, never resetting a
// newer window. Same-window adds are lock-free.
func (r *RateLimiter) AddTokens(s Scopes, mask ScopeMask, tokens int64) {
	if tokens <= 0 {
		return
	}
	// Only the scope keys are needed here, not the limits.
	keys, _ := tokenScopeKeys(s, ScopeLimits{}, mask)
	window := r.now().UTC().Truncate(time.Minute).Unix()
	for _, k := range keys {
		r.addTokens(k, window, tokens)
	}
}

// addTokens adds tokens to the counter of scope key for window with a CAS loop.
func (r *RateLimiter) addTokens(key string, window, tokens int64) {
	for {
		v, ok := r.tokenCounters.Load(key)
		if !ok {
			if _, loaded := r.tokenCounters.LoadOrStore(key, &tokenWindow{start: window, count: tokens}); !loaded {
				return
			}
			continue
		}
		cur := v.(*tokenWindow)
		if cur.start > window {
			return
		}
		next := &tokenWindow{start: window, count: tokens}
		if cur.start == window {
			next.count = cur.count + tokens
		}
		if r.tokenCounters.CompareAndSwap(key, cur, next) {
			return
		}
	}
}
