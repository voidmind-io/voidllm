package ratelimit

// Checker evaluates request rate limits. Implementations must be safe for
// concurrent use. A nil Checker disables rate limiting entirely.
type Checker interface {
	// CheckRate verifies rate limits for every non-empty scope in s against
	// the corresponding limits in l. Returns ErrRateLimitExceeded if any
	// scope is over its limit.
	CheckRate(s Scopes, l ScopeLimits) error
}

// TokenRateChecker enforces tokens-per-minute limits. Implementations must be
// safe for concurrent use. A nil TokenRateChecker disables the limits.
type TokenRateChecker interface {
	// CheckTokenRate returns a *LimitError wrapping ErrTokenRateExceeded when
	// the tokens counted so far in the current minute have reached the limit of
	// any scope in l that sets one. Scopes without a limit are not consulted.
	// The request itself is not counted; tokens are added after the fact by a
	// TokenRateRecorder, so one large request can overshoot the limit.
	CheckTokenRate(s Scopes, l ScopeLimits) error
}

// TokenRateRecorder adds the tokens a finished request consumed to the
// per-minute counters. Implementations must be safe for concurrent use and
// must not block the caller on network I/O.
type TokenRateRecorder interface {
	// AddTokens adds tokens to the current minute of every scope in mask. A
	// tokens value of zero or less is ignored.
	AddTokens(s Scopes, mask ScopeMask, tokens int64)
}
