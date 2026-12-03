package ratelimit

import (
	"context"
	"log/slog"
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
	tokenRateCheckTimeout = 500 * time.Millisecond
	// tokenRateAddTimeout bounds the asynchronous Redis write of AddTokens.
	tokenRateAddTimeout = 2 * time.Second
	// tokenRateMaxInflight caps concurrent asynchronous writes; further
	// writes are dropped while Redis is slow, like a failed write.
	tokenRateMaxInflight = 256
)

// rateCheck describes a single scope/window combination to evaluate against Redis.
type rateCheck struct {
	scope  string
	id     string
	limit  int
	window time.Duration
}

// RedisChecker evaluates rate limits using atomic Redis counters, enabling
// distributed enforcement across multiple VoidLLM instances. On any Redis
// error it fails open — the request is allowed and a warning is logged — so
// that a Redis outage never blocks traffic.
type RedisChecker struct {
	client   *voidredis.Client
	log      *slog.Logger
	now      func() time.Time
	inflight chan struct{}
}

// NewRedisChecker returns a RedisChecker backed by the given Redis client.
func NewRedisChecker(client *voidredis.Client, log *slog.Logger) *RedisChecker {
	return NewRedisCheckerWithClock(client, log, time.Now)
}

// NewRedisCheckerWithClock returns a RedisChecker that reads the time from now.
// It exists so tests can move through minute boundaries deterministically.
func NewRedisCheckerWithClock(client *voidredis.Client, log *slog.Logger, now func() time.Time) *RedisChecker {
	return &RedisChecker{
		client:   client,
		log:      log,
		now:      now,
		inflight: make(chan struct{}, tokenRateMaxInflight),
	}
}

// CheckRate verifies rate limits for the key, user (if non-empty), team (if
// non-empty), and org scopes against Redis. Each scope/window combination is
// checked individually; the first exceeded limit causes ErrRateLimitExceeded
// to be returned. Checks with a zero limit are skipped (unlimited). The user
// scope uses id OrgID+":"+UserID because per-user limits are defined on the
// org membership. On Redis error the individual check is skipped and the
// request is allowed (fail-open).
func (r *RedisChecker) CheckRate(s Scopes, l ScopeLimits) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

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

	for _, c := range checks {
		if c.limit <= 0 {
			continue
		}
		allowed, err := r.client.CheckRate(ctx, c.scope, c.id, c.limit, c.window)
		if err != nil {
			r.log.Warn("redis rate check failed, allowing request",
				slog.String("scope", c.scope),
				slog.String("error", err.Error()),
			)
			continue // fail open
		}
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
// contacted. On a Redis error the request is allowed (fail-open). RetryAfter is
// the exact time to the next minute boundary.
func (r *RedisChecker) CheckTokenRate(s Scopes, l ScopeLimits) error {
	scopes, limits := tokenScopes(s, l, l.TokenRateScopes(s))
	if len(scopes) == 0 {
		return nil
	}
	now := r.now().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), tokenRateCheckTimeout)
	defer cancel()

	used, err := r.client.TokenRateUsage(ctx, now, scopes)
	if err != nil {
		r.log.Warn("redis token rate check failed, allowing request",
			slog.String("error", err.Error()),
		)
		return nil // fail open
	}
	for i, u := range used {
		if u >= limits[i] {
			return &LimitError{Err: ErrTokenRateExceeded, RetryAfter: nextMinute(now).Sub(now)}
		}
	}
	return nil
}

// AddTokens adds tokens to the current minute of every scope in mask. The
// write runs in the background under a short timeout so the caller is never
// delayed; a failed or dropped write is logged and not retried (fail-open).
func (r *RedisChecker) AddTokens(s Scopes, mask ScopeMask, tokens int64) {
	if tokens <= 0 {
		return
	}
	scopes, _ := tokenScopes(s, ScopeLimits{}, mask)
	if len(scopes) == 0 {
		return
	}
	select {
	case r.inflight <- struct{}{}:
	default:
		r.log.Warn("redis token rate writes saturated, dropping update")
		return
	}
	now := r.now().UTC()
	go func() {
		defer func() { <-r.inflight }()
		ctx, cancel := context.WithTimeout(context.Background(), tokenRateAddTimeout)
		defer cancel()
		if err := r.client.AddTokenRate(ctx, now, scopes, tokens); err != nil {
			r.log.Warn("redis token rate update failed",
				slog.String("error", err.Error()),
			)
		}
	}()
}
