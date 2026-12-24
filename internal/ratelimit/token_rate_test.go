package ratelimit

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	voidredis "github.com/voidmind-io/voidllm/internal/redis"
)

// restartRedis brings mr back and waits until client reaches it again, so the
// probe a test drives next does not race the pool's reconnect against the
// short Redis call timeouts.
func restartRedis(t *testing.T, mr *miniredis.Miniredis, client *voidredis.Client) {
	t.Helper()
	if err := mr.Restart(); err != nil {
		t.Fatalf("restart miniredis: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := client.Ping(ctx)
		cancel()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("redis not reachable after restart: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// tpmNow is a point 20 seconds into a minute.
var tpmNow = time.Date(2026, 3, 10, 12, 0, 20, 0, time.UTC)

var tpmScopes = Scopes{KeyID: "k1", UserID: "u1", TeamID: "t1", OrgID: "o1"}

// tpmBackend is the token rate surface shared by both implementations.
type tpmBackend interface {
	TokenRateChecker
	TokenRateRecorder
}

// tpmHarness drives a backend and makes writes visible to later checks.
type tpmHarness struct {
	backend tpmBackend
	clock   *fakeClock
	// settle waits until asynchronous adds are visible.
	settle func()
}

func newMemoryTPM(t *testing.T) *tpmHarness {
	t.Helper()
	clock := newFakeClock(tpmNow)
	return &tpmHarness{backend: NewRateLimiterWithClock(clock.Now), clock: clock, settle: func() {}}
}

func newRedisTPM(t *testing.T) (*tpmHarness, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	mr.SetTime(tpmNow)
	client, err := voidredis.New("redis://"+mr.Addr(), "t")
	if err != nil {
		t.Fatalf("voidredis.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	clock := newFakeClock(tpmNow)
	rc := NewRedisCheckerWithClock(client, slog.New(slog.NewTextHandler(io.Discard, nil)), clock.Now)
	rc.callTimeout = 10 * time.Second
	settle := func() {}
	return &tpmHarness{backend: rc, clock: clock, settle: settle}, mr
}

func forEachTPMBackend(t *testing.T, fn func(t *testing.T, h *tpmHarness)) {
	t.Helper()
	t.Run("memory", func(t *testing.T) { fn(t, newMemoryTPM(t)) })
	t.Run("redis", func(t *testing.T) {
		h, _ := newRedisTPM(t)
		fn(t, h)
	})
}

func tpmLimits(key, user, team, org int64) ScopeLimits {
	return ScopeLimits{
		Key:  Limits{TokensPerMinute: key},
		User: Limits{TokensPerMinute: user},
		Team: Limits{TokensPerMinute: team},
		Org:  Limits{TokensPerMinute: org},
	}
}

func (h *tpmHarness) add(s Scopes, l ScopeLimits, n int64) {
	h.backend.AddTokens(s, l.TokenRateScopes(s), n)
	h.settle()
}

func TestTokenRate_RejectsAtLimitAndRollsOver(t *testing.T) {
	t.Parallel()
	forEachTPMBackend(t, func(t *testing.T, h *tpmHarness) {
		l := tpmLimits(100, 0, 0, 0)
		if err := h.backend.CheckTokenRate(tpmScopes, l); err != nil {
			t.Fatalf("empty window: %v", err)
		}
		h.add(tpmScopes, l, 99)
		if err := h.backend.CheckTokenRate(tpmScopes, l); err != nil {
			t.Fatalf("99/100: %v", err)
		}
		h.add(tpmScopes, l, 5)
		err := h.backend.CheckTokenRate(tpmScopes, l)
		if !errors.Is(err, ErrTokenRateExceeded) {
			t.Fatalf("104/100 err = %v, want ErrTokenRateExceeded", err)
		}

		h.clock.Set(tpmNow.Truncate(time.Minute).Add(time.Minute))
		if err := h.backend.CheckTokenRate(tpmScopes, l); err != nil {
			t.Fatalf("next minute: %v", err)
		}
		h.add(tpmScopes, l, 100)
		if err := h.backend.CheckTokenRate(tpmScopes, l); !errors.Is(err, ErrTokenRateExceeded) {
			t.Fatalf("next minute full: err = %v", err)
		}
	})
}

func TestTokenRate_RetryAfterIsExactToNextMinute(t *testing.T) {
	t.Parallel()
	forEachTPMBackend(t, func(t *testing.T, h *tpmHarness) {
		l := tpmLimits(10, 0, 0, 0)
		h.add(tpmScopes, l, 10)
		for _, now := range []time.Time{
			tpmNow,
			time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC),
			time.Date(2026, 3, 10, 12, 0, 59, 500_000_000, time.UTC),
		} {
			h.clock.Set(now)
			if now.Second() == 0 {
				// Window start: the counter written at :20 is of the same minute.
				h.add(tpmScopes, l, 0)
			}
			err := h.backend.CheckTokenRate(tpmScopes, l)
			got, ok := RetryAfterFromError(err)
			if !ok {
				t.Fatalf("at %v: err = %v, want LimitError", now, err)
			}
			want := now.Truncate(time.Minute).Add(time.Minute).Sub(now)
			if got != want {
				t.Errorf("at %v: RetryAfter = %v, want %v", now, got, want)
			}
		}
	})
}

func TestTokenRate_MostRestrictiveScopeWins(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		l    ScopeLimits
	}{
		{"key", tpmLimits(50, 1000, 1000, 1000)},
		{"user", tpmLimits(1000, 50, 1000, 1000)},
		{"team", tpmLimits(1000, 1000, 50, 1000)},
		{"org", tpmLimits(1000, 1000, 1000, 50)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			forEachTPMBackend(t, func(t *testing.T, h *tpmHarness) {
				h.add(tpmScopes, tc.l, 50)
				if err := h.backend.CheckTokenRate(tpmScopes, tc.l); !errors.Is(err, ErrTokenRateExceeded) {
					t.Fatalf("err = %v, want ErrTokenRateExceeded", err)
				}
			})
		})
	}
}

func TestTokenRate_SharedScopesCountAcrossKeys(t *testing.T) {
	t.Parallel()
	forEachTPMBackend(t, func(t *testing.T, h *tpmHarness) {
		l := tpmLimits(0, 0, 0, 100)
		other := Scopes{KeyID: "k2", OrgID: "o1"}
		h.add(tpmScopes, l, 60)
		h.add(other, l, 40)
		if err := h.backend.CheckTokenRate(tpmScopes, l); !errors.Is(err, ErrTokenRateExceeded) {
			t.Fatalf("org total 100/100: err = %v", err)
		}
		// A key of another org is unaffected.
		if err := h.backend.CheckTokenRate(Scopes{KeyID: "k3", OrgID: "o2"}, l); err != nil {
			t.Fatalf("other org: %v", err)
		}
	})
}

func TestTokenRate_KeyedByKeyIDNotBudgetLineage(t *testing.T) {
	t.Parallel()
	forEachTPMBackend(t, func(t *testing.T, h *tpmHarness) {
		l := tpmLimits(10, 0, 0, 0)
		old := Scopes{KeyID: "old", BudgetKeyID: "root", OrgID: "o1"}
		rotated := Scopes{KeyID: "new", BudgetKeyID: "root", OrgID: "o1"}
		h.add(old, l, 10)
		if err := h.backend.CheckTokenRate(rotated, l); err != nil {
			t.Fatalf("rotated key must have its own counter: %v", err)
		}
	})
}

func TestTokenRate_ScopesWithoutLimitAreNotCounted(t *testing.T) {
	t.Parallel()
	l := tpmLimits(0, 0, 0, 0)
	if m := l.TokenRateScopes(tpmScopes); m != 0 {
		t.Fatalf("mask = %b, want 0", m)
	}
	l = tpmLimits(5, 5, 5, 5)
	if m := l.TokenRateScopes(Scopes{KeyID: "k", OrgID: "o"}); m != ScopeKey|ScopeOrg {
		t.Fatalf("mask without user/team = %b, want key|org", m)
	}
}

func TestTokenRate_NoRedisRoundTripWithoutLimits(t *testing.T) {
	t.Parallel()
	h, mr := newRedisTPM(t)
	before := mr.CommandCount()
	if err := h.backend.CheckTokenRate(tpmScopes, tpmLimits(0, 0, 0, 0)); err != nil {
		t.Fatalf("check: %v", err)
	}
	h.backend.AddTokens(tpmScopes, tpmLimits(0, 0, 0, 0).TokenRateScopes(tpmScopes), 500)
	h.settle()
	if n := mr.CommandCount(); n != before {
		t.Errorf("redis commands after = %d, want %d (none issued)", n, before)
	}
	if keys := mr.Keys(); len(keys) != 0 {
		t.Errorf("redis keys = %v, want none", keys)
	}
}

func TestTokenRate_RedisKeyAndExpiry(t *testing.T) {
	t.Parallel()
	h, mr := newRedisTPM(t)
	l := tpmLimits(100, 0, 0, 0)
	h.add(tpmScopes, l, 7)
	key := "t:rate:tpm:key:k1:" + strconv.FormatInt(tpmNow.Unix()/60, 10)
	if got, err := mr.Get(key); err != nil || got != "7" {
		t.Fatalf("Get(%q) = %q, %v; want 7 (keys: %v)", key, got, err, mr.Keys())
	}
	if ttl := mr.TTL(key); ttl != 120*time.Second {
		t.Errorf("ttl = %v, want 120s", ttl)
	}
}

func TestTokenRate_RedisFailsOpen(t *testing.T) {
	t.Parallel()
	h, mr := newRedisTPM(t)
	mr.Close()
	if err := h.backend.CheckTokenRate(tpmScopes, tpmLimits(1, 0, 0, 0)); err != nil {
		t.Fatalf("check with Redis down: %v", err)
	}
	h.backend.AddTokens(tpmScopes, ScopeKey, 10)
	h.settle()
}

func TestTokenRate_MemoryEvictStale(t *testing.T) {
	t.Parallel()
	clock := newFakeClock(tpmNow)
	rl := NewRateLimiterWithClock(clock.Now)
	l := tpmLimits(10, 0, 0, 0)
	rl.AddTokens(tpmScopes, l.TokenRateScopes(tpmScopes), 3)
	clock.Set(tpmNow.Add(2 * time.Minute))
	rl.EvictStale()
	n := 0
	rl.tokenCounters.Range(func(_, _ any) bool { n++; return true })
	if n != 0 {
		t.Errorf("token counters after eviction = %d, want 0", n)
	}
}

// stepClock returns start for the first free calls and advances by step on
// every call after that.
func stepClock(start time.Time, free int, step time.Duration) func() time.Time {
	var mu sync.Mutex
	t, n := start, 0
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		n++
		if n > free {
			t = t.Add(step)
		}
		return t
	}
}

func TestTokenRate_CheckCrossingMinuteBoundaryAllows(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 3, 10, 12, 0, 59, 900_000_000, time.UTC)
	l := tpmLimits(10, 0, 0, 0)

	t.Run("memory", func(t *testing.T) {
		t.Parallel()
		// AddTokens reads the clock once; the check reads it once, after
		// the counters, and sees the next minute.
		clock := newFakeClock(start)
		rl := NewRateLimiterWithClock(clock.Now)
		rl.AddTokens(tpmScopes, ScopeKey, 10)
		rl.now = func() time.Time { return start.Add(200 * time.Millisecond) }
		if err := rl.CheckTokenRate(tpmScopes, l); err != nil {
			t.Fatalf("check after boundary: %v", err)
		}
		rl.now = func() time.Time { return start }
		got, ok := RetryAfterFromError(rl.CheckTokenRate(tpmScopes, l))
		if !ok || got != 100*time.Millisecond {
			t.Fatalf("RetryAfter before boundary = %v (ok=%v), want 100ms", got, ok)
		}
	})

	t.Run("redis", func(t *testing.T) {
		t.Parallel()
		h, mr := newRedisTPM(t)
		mr.SetTime(start)
		rc := h.backend.(*RedisChecker)
		rc.now = func() time.Time { return start }
		rc.AddTokens(tpmScopes, ScopeKey, 10)
		// First clock read (before the MGET) is in the old minute, the
		// second (after it) in the next one.
		rc.now = stepClock(start, 1, 200*time.Millisecond)
		if err := rc.CheckTokenRate(tpmScopes, l); err != nil {
			t.Fatalf("check crossing the boundary: %v", err)
		}
		// Both reads in the old minute: rejected with the time left.
		rc.now = stepClock(start, 2, 0)
		got, ok := RetryAfterFromError(rc.CheckTokenRate(tpmScopes, l))
		if !ok || got != 100*time.Millisecond {
			t.Fatalf("RetryAfter = %v (ok=%v), want 100ms", got, ok)
		}
	})
}

func TestTokenRate_RedisAddIsVisibleToNextCheck(t *testing.T) {
	t.Parallel()
	h, _ := newRedisTPM(t)
	l := tpmLimits(10, 0, 0, 0)
	h.backend.AddTokens(tpmScopes, l.TokenRateScopes(tpmScopes), 10)
	// No waiting: AddTokens returned, so the counter is written.
	if err := h.backend.CheckTokenRate(tpmScopes, l); !errors.Is(err, ErrTokenRateExceeded) {
		t.Fatalf("immediate check: err = %v, want ErrTokenRateExceeded", err)
	}
}

func TestTokenRate_MemoryRolloverRace(t *testing.T) {
	t.Parallel()
	clock := newFakeClock(tpmNow)
	rl := NewRateLimiterWithClock(clock.Now)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				rl.AddTokens(tpmScopes, ScopeKey, 1)
				_ = rl.CheckTokenRate(tpmScopes, tpmLimits(1_000_000, 0, 0, 0))
				if i%50 == 0 {
					rl.EvictStale()
				}
			}
		}()
	}
	wg.Wait()
	v, ok := rl.tokenCounters.Load("key:k1")
	if !ok || v.(*tokenWindow).count != 8*500 {
		t.Fatalf("count = %+v, want %d (no add lost without a rollover)", v, 8*500)
	}

	// Rollover: new minute starts over; a late add for the old minute is
	// dropped and cannot reset the newer window.
	next := tpmNow.Truncate(time.Minute).Add(time.Minute)
	clock.Set(next)
	rl.AddTokens(tpmScopes, ScopeKey, 5)
	rl.addTokens("key:k1", tpmNow.Truncate(time.Minute).Unix(), 999)
	w := func() *tokenWindow { v, _ := rl.tokenCounters.Load("key:k1"); return v.(*tokenWindow) }()
	if w.start != next.Unix() || w.count != 5 {
		t.Fatalf("window = %+v, want start %d count 5", w, next.Unix())
	}
}

func TestTokenRate_EvictStaleKeepsCurrentWindow(t *testing.T) {
	t.Parallel()
	clock := newFakeClock(tpmNow)
	rl := NewRateLimiterWithClock(clock.Now)
	rl.AddTokens(tpmScopes, ScopeKey, 3)
	rl.EvictStale()
	if _, ok := rl.tokenCounters.Load("key:k1"); !ok {
		t.Fatal("current-window counter evicted")
	}
}

func TestTokenRate_RedisOutageDegradesToLocalCounters(t *testing.T) {
	t.Parallel()
	mr := miniredis.RunT(t)
	mr.SetTime(tpmNow)
	client, err := voidredis.New("redis://"+mr.Addr(), "t")
	if err != nil {
		t.Fatalf("voidredis.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	logs := &lockedLog{}
	clock := newFakeClock(tpmNow)
	rc := NewRedisCheckerWithClock(client, slog.New(slog.NewTextHandler(logs, nil)), clock.Now)
	l := tpmLimits(100, 0, 0, 0)
	mask := l.TokenRateScopes(tpmScopes)

	mr.Close()

	// The first request after the outage starts pays the timeout once.
	if err := rc.CheckTokenRate(tpmScopes, l); err != nil {
		t.Fatalf("first check during outage: %v", err)
	}

	// Later requests do not go to Redis at all, even once it answers again:
	// the backoff has not passed on the checker's clock.
	restartRedis(t, mr, client)
	mr.SetTime(tpmNow)
	// From here on Redis is up: a slow machine must not degrade the checker
	// again.
	rc.callTimeout = 10 * time.Second
	before := mr.CommandCount()
	for i := 0; i < 100; i++ {
		_ = rc.CheckTokenRate(tpmScopes, l)
		rc.AddTokens(tpmScopes, mask, 1)
	}
	if got := mr.CommandCount(); got != before {
		t.Errorf("redis saw %d commands for 200 calls while degraded, want 0", got-before)
	}

	// Enforcement continues locally: 100 tokens were added.
	err = rc.CheckTokenRate(tpmScopes, l)
	if !errors.Is(err, ErrTokenRateExceeded) {
		t.Fatalf("local enforcement during outage: err = %v, want ErrTokenRateExceeded", err)
	}
	if got, ok := RetryAfterFromError(err); !ok || got != 40*time.Second {
		t.Errorf("RetryAfter = %v (ok=%v), want 40s", got, ok)
	}

	if n := logs.count("level=WARN"); n != 1 {
		t.Errorf("WARN lines = %d, want exactly 1 for the outage\n%s", n, logs.buf.String())
	}

	// After the backoff one request probes Redis and the checker returns to
	// it with a single recovery log.
	clock.Add(degradedBackoff + time.Second)
	next := clock.Now()
	if err := rc.CheckTokenRate(tpmScopes, l); err != nil {
		t.Fatalf("check after recovery: %v", err)
	}
	rc.AddTokens(tpmScopes, mask, 100)
	if err := rc.CheckTokenRate(tpmScopes, l); !errors.Is(err, ErrTokenRateExceeded) {
		t.Fatalf("enforcement through Redis after recovery: err = %v", err)
	}
	if n := logs.count("level=INFO"); n != 1 {
		t.Errorf("INFO lines = %d, want exactly 1 recovery log", n)
	}
	if n := logs.count("level=WARN"); n != 1 {
		t.Errorf("WARN lines after recovery = %d, want still 1", n)
	}
	key := "t:rate:tpm:key:k1:" + strconv.FormatInt(next.Unix()/60, 10)
	if got, err := mr.Get(key); err != nil || got != "100" {
		t.Errorf("Redis counter %q = %q, %v; want 100", key, got, err)
	}
}

func TestRequestRate_RedisOutageDegradesToLocalCounters(t *testing.T) {
	t.Parallel()
	mr := miniredis.RunT(t)
	client, err := voidredis.New("redis://"+mr.Addr(), "t")
	if err != nil {
		t.Fatalf("voidredis.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	logs := &lockedLog{}
	rc := NewRedisCheckerWithClock(client, slog.New(slog.NewTextHandler(logs, nil)), newFakeClock(tpmNow).Now)
	l := ScopeLimits{Key: Limits{RequestsPerMinute: 2}}
	mr.Close()
	for i := 0; i < 2; i++ {
		if err := rc.CheckRate(tpmScopes, l); err != nil {
			t.Fatalf("request %d during outage: %v", i+1, err)
		}
	}
	if err := rc.CheckRate(tpmScopes, l); !errors.Is(err, ErrRateLimitExceeded) {
		t.Fatalf("third request: err = %v, want local rate limit", err)
	}
	if n := logs.count("level=WARN"); n != 1 {
		t.Errorf("WARN lines = %d, want 1", n)
	}
}

func TestRedisOutage_TPMOnlyKeyLogsOneWarnAndNoFalseRecovery(t *testing.T) {
	t.Parallel()
	mr := miniredis.RunT(t)
	mr.SetTime(tpmNow)
	client, err := voidredis.New("redis://"+mr.Addr(), "t")
	if err != nil {
		t.Fatalf("voidredis.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	logs := &lockedLog{}
	clock := newFakeClock(tpmNow)
	rc := NewRedisCheckerWithClock(client, slog.New(slog.NewTextHandler(logs, nil)), clock.Now)
	l := tpmLimits(1_000_000, 0, 0, 0) // no request rate limit anywhere
	mask := l.TokenRateScopes(tpmScopes)
	mr.Close()

	// Steady traffic for 30 seconds of fake time, one request per second.
	for i := 0; i < 30; i++ {
		if err := rc.CheckRate(tpmScopes, l); err != nil {
			t.Fatalf("CheckRate: %v", err)
		}
		if err := rc.CheckTokenRate(tpmScopes, l); err != nil {
			t.Fatalf("CheckTokenRate: %v", err)
		}
		rc.AddTokens(tpmScopes, mask, 10)
		clock.Add(time.Second)
	}
	if n := logs.count("level=WARN"); n != 1 {
		t.Errorf("WARN lines = %d, want exactly 1\n%s", n, logs.buf.String())
	}
	if n := logs.count("level=INFO"); n != 0 {
		t.Errorf("INFO lines = %d, want 0 while Redis is down\n%s", n, logs.buf.String())
	}

	// Recovery is only reported after a Redis call succeeded.
	restartRedis(t, mr, client)
	// A slow machine must not fail the probe now that Redis is up.
	rc.callTimeout = 10 * time.Second
	mr.SetTime(clock.Now())
	clock.Add(degradedBackoff)
	if err := rc.CheckRate(tpmScopes, l); err != nil {
		t.Fatalf("CheckRate: %v", err)
	}
	if n := logs.count("level=INFO"); n != 0 {
		t.Errorf("INFO after a check that made no Redis call = %d, want 0", n)
	}
	if err := rc.CheckTokenRate(tpmScopes, l); err != nil {
		t.Fatalf("CheckTokenRate: %v", err)
	}
	if n := logs.count("level=INFO"); n != 1 {
		t.Errorf("INFO after a successful Redis call = %d, want 1", n)
	}
}

func TestTokenRate_MemoryClockJumpForwardAndBack(t *testing.T) {
	t.Parallel()

	for _, jump := range []time.Duration{time.Minute, time.Hour} {
		t.Run(jump.String(), func(t *testing.T) {
			t.Parallel()
			clock := newFakeClock(tpmNow.Add(jump))
			rl := NewRateLimiterWithClock(clock.Now)
			l := tpmLimits(10, 0, 0, 0)
			rl.AddTokens(tpmScopes, ScopeKey, 10)

			clock.Set(tpmNow)
			rl.AddTokens(tpmScopes, ScopeKey, 4)
			if err := rl.CheckTokenRate(tpmScopes, l); err != nil {
				t.Fatalf("4/10 after the correction: %v", err)
			}
			rl.AddTokens(tpmScopes, ScopeKey, 6)
			if err := rl.CheckTokenRate(tpmScopes, l); !errors.Is(err, ErrTokenRateExceeded) {
				t.Errorf("10/10 after the correction: %v, want ErrTokenRateExceeded", err)
			}
		})
	}
}

func TestTokenRate_MemoryEvictStaleAfterClockSetBack(t *testing.T) {
	t.Parallel()
	clock := newFakeClock(tpmNow.Add(time.Hour))
	rl := NewRateLimiterWithClock(clock.Now)
	rl.AddTokens(tpmScopes, ScopeKey, 3)
	clock.Set(tpmNow)
	rl.EvictStale()
	if _, ok := rl.tokenCounters.Load("key:k1"); ok {
		t.Error("counter of a window ahead of the clock not evicted")
	}
}

func TestTokenRate_MemoryPausedEvictionKeepsCurrentWindow(t *testing.T) {
	t.Parallel()
	clock := &pausedClock{real: tpmNow}
	rl := NewRateLimiterWithClock(clock.now)
	rl.AddTokens(tpmScopes, ScopeKey, 3)
	clock.pause(tpmNow.Add(-2 * time.Minute))
	rl.EvictStale()
	if _, ok := rl.tokenCounters.Load("key:k1"); !ok {
		t.Error("current-window counter evicted")
	}
}
