package ratelimit

import (
	"context"
	"log/slog"
	"sync"
	"time"

	voidredis "github.com/voidmind-io/voidllm/internal/redis"
)

// Compile-time assertions: RedisChecker implements Checker and the token rate
// interfaces.
var (
	_ Checker           = (*RedisChecker)(nil)
	_ TokenRateChecker  = (*RedisChecker)(nil)
	_ TokenRateRecorder = (*RedisChecker)(nil)
)

const (
	// tokenRateCheckTimeout bounds the Redis read of a token rate check.
	tokenRateCheckTimeout = 100 * time.Millisecond
	// tokenRateAddTimeout bounds the Redis write of AddTokens.
	tokenRateAddTimeout = 100 * time.Millisecond
	// rateCheckTimeout bounds all Redis calls of one request rate check, like
	// the token rate calls.
	rateCheckTimeout = 100 * time.Millisecond
	// degradedBackoff is how long the checker serves from its local counters
	// after a Redis error before it probes Redis again.
	degradedBackoff = 5 * time.Second
)

// rateCheck describes a single scope/window combination to evaluate against Redis.
type rateCheck struct {
	scope  string
	id     string
	limit  int
	window time.Duration
}

// RedisChecker evaluates rate limits using atomic Redis counters, enabling
// distributed enforcement across multiple VoidLLM instances. A Redis outage
// never blocks traffic: on a Redis error the checker is degraded for
// degradedBackoff and enforces the limits with local in-memory counters
// (per instance) without calling Redis, then probes Redis again with one
// request. One warning is logged when it degrades and one message when Redis
// is back.
type RedisChecker struct {
	client *voidredis.Client
	log    *slog.Logger
	now    func() time.Time
	local  *RateLimiter

	mu       sync.Mutex
	degraded bool
	retryAt  time.Time
}

// useRedis reports whether the next call should go to Redis: always while
// healthy, and once per degradedBackoff while degraded (the probe).
func (r *RedisChecker) useRedis() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.degraded {
		return true
	}
	now := r.now()
	if now.Before(r.retryAt) {
		return false
	}
	r.retryAt = now.Add(degradedBackoff)
	return true
}

// markDegraded records a Redis error. Only the first error of an outage is
// logged.
func (r *RedisChecker) markDegraded(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retryAt = r.now().Add(degradedBackoff)
	if r.degraded {
		return
	}
	r.degraded = true
	r.log.Warn("redis rate limiting unavailable, enforcing limits locally per instance",
		slog.String("error", err.Error()),
		slog.Duration("retry_in", degradedBackoff),
	)
}

// markHealthy records a successful Redis call and ends a degraded period.
func (r *RedisChecker) markHealthy() {
	r.mu.Lock()
	if !r.degraded {
		r.mu.Unlock()
		return
	}
	r.degraded = false
	r.mu.Unlock()
	r.local.EvictStale()
	r.log.Info("redis rate limiting recovered, enforcing limits through Redis again")
}

// NewRedisChecker returns a RedisChecker backed by the given Redis client.
func NewRedisChecker(client *voidredis.Client, log *slog.Logger) *RedisChecker {
	return NewRedisCheckerWithClock(client, log, time.Now)
}

// NewRedisCheckerWithClock returns a RedisChecker that reads the time from now.
// It exists so tests can move through minute boundaries deterministically.
func NewRedisCheckerWithClock(client *voidredis.Client, log *slog.Logger, now func() time.Time) *RedisChecker {
	return &RedisChecker{
		client: client,
		log:    log,
		now:    now,
		local:  NewRateLimiterWithClock(now),
	}
}

// CheckRate verifies rate limits for the key, user (if non-empty), team (if
// non-empty), and org scopes against Redis. Each scope/window combination is
// checked individually; the first exceeded limit causes ErrRateLimitExceeded
// to be returned. Checks with a zero limit are skipped (unlimited). The user
// scope uses id OrgID+":"+UserID because per-user limits are defined on the
// org membership. On a Redis error the checker degrades (see RedisChecker) and
// this request is checked against the local counters instead.
func (r *RedisChecker) CheckRate(s Scopes, l ScopeLimits) error {
	checks := []rateCheck{
		{"key", s.KeyID, l.Key.RequestsPerMinute, time.Minute},
		{"key", s.KeyID, l.Key.RequestsPerDay, 24 * time.Hour},
	}

	if s.UserID != "" {
		userScopeID := s.OrgID + ":" + s.UserID
		checks = append(checks,
			rateCheck{"user", userScopeID, l.User.RequestsPerMinute, time.Minute},
			rateCheck{"user", userScopeID, l.User.RequestsPerDay, 24 * time.Hour},
		)
	}

	if s.TeamID != "" {
		checks = append(checks,
			rateCheck{"team", s.TeamID, l.Team.RequestsPerMinute, time.Minute},
			rateCheck{"team", s.TeamID, l.Team.RequestsPerDay, 24 * time.Hour},
		)
	}

	checks = append(checks,
		rateCheck{"org", s.OrgID, l.Org.RequestsPerMinute, time.Minute},
		rateCheck{"org", s.OrgID, l.Org.RequestsPerDay, 24 * time.Hour},
	)

	// A request without any request rate limit has nothing to send to Redis;
	// it must neither take the probe slot nor change the health state.
	needsRedis := false
	for _, c := range checks {
		if c.limit > 0 {
			needsRedis = true
			break
		}
	}
	if !needsRedis {
		return nil
	}
	if !r.useRedis() {
		return r.local.CheckRate(s, l)
	}
	ctx, cancel := context.WithTimeout(context.Background(), rateCheckTimeout)
	defer cancel()

	for _, c := range checks {
		if c.limit <= 0 {
			continue
		}
		allowed, err := r.client.CheckRate(ctx, c.scope, c.id, c.limit, c.window)
		if err != nil {
			r.markDegraded(err)
			return r.local.CheckRate(s, l)
		}
		r.markHealthy()
		if !allowed {
			// The window length is a conservative upper bound on the reset time.
			return &LimitError{Err: ErrRateLimitExceeded, RetryAfter: c.window}
		}
	}

	return nil
}

// tokenScopes returns the Redis counter scopes of the scopes in mask, with the
// limit each carries in l. The IDs match those CheckRate uses; the key scope is
// the request key itself, not the budget lineage.
func tokenScopes(s Scopes, l ScopeLimits, mask ScopeMask) (scopes []voidredis.TokenRateScope, limits []int64) {
	if mask&ScopeKey != 0 {
		scopes = append(scopes, voidredis.TokenRateScope{Scope: "key", ID: s.KeyID})
		limits = append(limits, l.Key.TokensPerMinute)
	}
	if mask&ScopeUser != 0 && s.UserID != "" {
		scopes = append(scopes, voidredis.TokenRateScope{Scope: "user", ID: s.OrgID + ":" + s.UserID})
		limits = append(limits, l.User.TokensPerMinute)
	}
	if mask&ScopeTeam != 0 && s.TeamID != "" {
		scopes = append(scopes, voidredis.TokenRateScope{Scope: "team", ID: s.TeamID})
		limits = append(limits, l.Team.TokensPerMinute)
	}
	if mask&ScopeOrg != 0 {
		scopes = append(scopes, voidredis.TokenRateScope{Scope: "org", ID: s.OrgID})
		limits = append(limits, l.Org.TokensPerMinute)
	}
	return scopes, limits
}

// CheckTokenRate reads the minute counters of the scopes that carry a
// tokens-per-minute limit with a single Redis round trip and rejects the
// request when one has reached its limit. Without any such limit Redis is not
// contacted. On a Redis error the checker degrades (see RedisChecker) and the
// local counters decide, so the request is still limited per instance. While
// degraded Redis is not called. The time is
// sampled again after the read: when the minute that was read has ended by
// then the request is allowed, otherwise RetryAfter is the exact time to the
// next minute boundary.
func (r *RedisChecker) CheckTokenRate(s Scopes, l ScopeLimits) error {
	scopes, limits := tokenScopes(s, l, l.TokenRateScopes(s))
	if len(scopes) == 0 {
		return nil
	}
	if !r.useRedis() {
		return r.local.CheckTokenRate(s, l)
	}
	readAt := r.now().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), tokenRateCheckTimeout)
	defer cancel()

	used, err := r.client.TokenRateUsage(ctx, readAt, scopes)
	if err != nil {
		r.markDegraded(err)
		return r.local.CheckTokenRate(s, l)
	}
	r.markHealthy()
	now := r.now().UTC()
	if now.Truncate(time.Minute) != readAt.Truncate(time.Minute) {
		return nil
	}
	for i, u := range used {
		if u >= limits[i] {
			return &LimitError{Err: ErrTokenRateExceeded, RetryAfter: nextMinute(now).Sub(now)}
		}
	}
	return nil
}

// AddTokens adds tokens to the current minute of every scope in mask with one
// Redis round trip under a short timeout. It runs synchronously, from the
// usage logger: for a non-streaming response before the body is sent, for a
// stream after the last chunk. The next request's check therefore sees these
// tokens. On a Redis error the checker degrades and the tokens go to the local
// counters; while degraded Redis is not called.
func (r *RedisChecker) AddTokens(s Scopes, mask ScopeMask, tokens int64) {
	if tokens <= 0 {
		return
	}
	scopes, _ := tokenScopes(s, ScopeLimits{}, mask)
	if len(scopes) == 0 {
		return
	}
	if !r.useRedis() {
		r.local.AddTokens(s, mask, tokens)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), tokenRateAddTimeout)
	defer cancel()
	if err := r.client.AddTokenRate(ctx, r.now().UTC(), scopes, tokens); err != nil {
		r.markDegraded(err)
		r.local.AddTokens(s, mask, tokens)
		return
	}
	r.markHealthy()
}
