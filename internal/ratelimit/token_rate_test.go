package ratelimit

import (
	"errors"
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	voidredis "github.com/voidmind-io/voidllm/internal/redis"
)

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
	settle := func() {
		deadline := time.Now().Add(5 * time.Second)
		for len(rc.inflight) > 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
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
