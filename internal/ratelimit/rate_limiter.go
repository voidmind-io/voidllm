package ratelimit

import (
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// ErrRateLimitExceeded is returned by CheckRate when a rate limit is exceeded.
var ErrRateLimitExceeded = errors.New("rate limit exceeded")

// ErrTokenRateExceeded is returned by CheckTokenRate when a tokens-per-minute
// limit is reached.
var ErrTokenRateExceeded = errors.New("token rate limit exceeded")

// counterEntry is the request counter of one scope. state holds the window
// index (minutes or days since the Unix epoch) in the upper 32 bits and the
// count of that window in the lower 32 bits, so the two always change together.
type counterEntry struct {
	state atomic.Uint64
	_     [56]byte // padded to 64 bytes so scopes do not contend; alignment is not guaranteed
}

// evictedState marks a counterEntry that EvictStale is removing. Its window
// index is never reached by a clock.
const evictedState = math.MaxUint64

// packState combines a window index and a count into a counterEntry state.
func packState(window, count uint32) uint64 {
	return uint64(window)<<32 | uint64(count)
}

// unpackState splits a counterEntry state into window index and count.
func unpackState(state uint64) (window, count uint32) {
	return uint32(state >> 32), uint32(state)
}

// windowIndex returns the number of whole windows of length d between the Unix
// epoch and now.
func windowIndex(now time.Time, d time.Duration) uint32 {
	return uint32(now.Unix() / int64(d/time.Second))
}

// windowEnd returns the instant the window with the given index and length d
// ends.
func windowEnd(window uint32, d time.Duration) time.Time {
	return time.Unix((int64(window)+1)*int64(d/time.Second), 0)
}

// outdated reports whether a counter of the window stored no longer applies at
// now, which lies in window, for windows of length d. A newer window than that
// of now still applies when it starts at most maxClockLag after now: the caller
// read the clock just before the boundary. A window further ahead was opened by
// a clock that has been corrected since. For day windows this leaves one case:
// a clock that jumped into the next day and is corrected during the last
// maxClockLag of the day stays on the next day's counter.
func outdated(stored, window uint32, now time.Time, d time.Duration) bool {
	if stored <= window {
		return stored < window
	}
	start := int64(stored) * int64(d/time.Second)
	return start-now.Unix() > int64(maxClockLag/time.Second)
}

const (
	day = 24 * time.Hour
	// maxClockLag is how far the time a caller read may lie before the start of
	// a window another caller has already opened.
	maxClockLag = time.Minute
)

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
// CAS loop. A request whose window has just been replaced by a newer one is
// counted against the newer window (see outdated). Counts are not rolled back:
// every rejected request still counts in the scopes and windows checked before
// the one that rejected it, until those windows reset. Returns
// ErrRateLimitExceeded if any limit is exceeded.
func (r *RateLimiter) CheckRate(s Scopes, l ScopeLimits) error {
	now := r.now().UTC()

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
			window, ok := r.tryIncrement(&r.minuteCounters, c.scope, now, time.Minute, c.rpm)
			if !ok {
				retry := windowEnd(window, time.Minute).Sub(now)
				// When the day budget of this scope is exhausted too, the
				// request stays blocked until the day window resets.
				if c.rpd > 0 {
					if v, ok := r.dayCounters.Load(c.scope); ok {
						state := v.(*counterEntry).state.Load()
						dayStored, count := unpackState(state)
						if state != evictedState && !outdated(dayStored, windowIndex(now, day), now, day) && count >= clampLimit(c.rpd) {
							retry = max(retry, windowEnd(dayStored, day).Sub(now))
						}
					}
				}
				return &LimitError{Err: ErrRateLimitExceeded, RetryAfter: retry}
			}
		}
		if c.rpd > 0 {
			window, ok := r.tryIncrement(&r.dayCounters, c.scope, now, day, c.rpd)
			if !ok {
				return &LimitError{Err: ErrRateLimitExceeded, RetryAfter: windowEnd(window, day).Sub(now)}
			}
		}
	}

	return nil
}

// EvictStale removes counter entries whose window is outdated. It should be
// called periodically (e.g. every 5 minutes) to reclaim memory for keys that
// are no longer active.
func (r *RateLimiter) EvictStale() {
	now := r.now().UTC()
	minuteStart := now.Truncate(time.Minute).Unix()

	evictOutdated(&r.minuteCounters, now, time.Minute)
	evictOutdated(&r.dayCounters, now, day)
	r.tokenCounters.Range(func(key, value any) bool {
		// Delete only the exact state that was seen stale; a concurrent add
		// that has replaced it leaves the entry alone.
		if w := value.(*tokenWindow); w.start < minuteStart {
			r.tokenCounters.CompareAndDelete(key, w)
		}
		return true
	})
}

// evictOutdated removes the entries of m, whose windows have length d, that are
// outdated at now. An entry is first marked with evictedState, which fails when
// an increment has rolled it over meanwhile, so no increment ends up in a
// removed entry.
func evictOutdated(m *sync.Map, now time.Time, d time.Duration) {
	window := windowIndex(now, d)
	m.Range(func(key, value any) bool {
		entry := value.(*counterEntry)
		state := entry.state.Load()
		if stored, _ := unpackState(state); outdated(stored, window, now, d) && entry.state.CompareAndSwap(state, evictedState) {
			m.CompareAndDelete(key, entry)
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

// clampLimit converts a positive limit to the range of a window count.
func clampLimit(limit int) uint32 {
	return uint32(min(uint64(limit), math.MaxUint32))
}

// tryIncrement counts one request of scope at now, in windows of length d, with
// a lock-free CAS loop, unless limit is reached. An outdated window starts over;
// otherwise the request counts against the stored window. It returns the window
// the request was judged against and whether it is allowed.
func (r *RateLimiter) tryIncrement(m *sync.Map, scope string, now time.Time, d time.Duration, limit int) (uint32, bool) {
	window := windowIndex(now, d)
	entry := r.loadOrCreate(m, scope)
	for {
		state := entry.state.Load()
		if state == evictedState {
			m.CompareAndDelete(scope, entry)
			entry = r.loadOrCreate(m, scope)
			continue
		}
		stored, count := unpackState(state)
		if outdated(stored, window, now, d) {
			stored, count = window, 0
		}
		if count >= clampLimit(limit) {
			return stored, false
		}
		if entry.state.CompareAndSwap(state, packState(stored, count+1)) {
			return stored, true
		}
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
