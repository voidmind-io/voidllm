// Package ratelimit provides rate limiting and token and cost budget enforcement.
package ratelimit

// Limits holds rate and token limit values for a single scope.
// Zero values mean unlimited.
type Limits struct {
	// RequestsPerMinute is the maximum number of requests allowed per minute.
	// Zero means unlimited.
	RequestsPerMinute int
	// RequestsPerDay is the maximum number of requests allowed per day.
	// Zero means unlimited.
	RequestsPerDay int
	// DailyTokenLimit is the maximum number of tokens allowed per calendar day (UTC).
	// Zero means unlimited.
	DailyTokenLimit int64
	// MonthlyTokenLimit is the maximum number of tokens allowed per calendar month (UTC).
	// Zero means unlimited.
	MonthlyTokenLimit int64
	// DailyCostLimit is the maximum cost allowed per calendar day (UTC), in
	// micro-units of the configured currency. Zero means unlimited.
	DailyCostLimit int64
	// MonthlyCostLimit is the maximum cost allowed per calendar month (UTC), in
	// micro-units of the configured currency. Zero means unlimited.
	MonthlyCostLimit int64
	// TokensPerMinute is the maximum number of tokens (cached prompt-cache reads
	// excluded) allowed per minute. Zero means unlimited.
	TokensPerMinute int64
}

// Scopes identifies the key, user, team, and org a request belongs to, for
// counter keying and limit lookups. UserID is empty for keys that are not
// user-scoped (team keys, service-account keys); TeamID is empty for keys
// that are not team-scoped. Both are skipped by Checker and BudgetCounter
// implementations when empty.
type Scopes struct {
	// KeyID is the API key's own ID. Always non-empty. Request rate limits
	// (RPM/RPD) are counted per KeyID.
	KeyID string
	// BudgetKeyID is the ID the key's token and cost budget counters are
	// keyed by. A rotated key shares the budget of the key it replaced, so it
	// carries the lineage's root key ID. Empty means KeyID.
	BudgetKeyID string
	// UserID is the ID of the user the key belongs to, for enforcing per-user
	// limits set on the org membership across every key that user owns in
	// this org. Empty for keys that are not user-scoped.
	UserID string
	// TeamID is the ID of the team the key is scoped to. Empty for keys that
	// are not team-scoped.
	TeamID string
	// OrgID is the organization the key belongs to. Always non-empty.
	OrgID string
}

// budgetKey returns the ID the key-scope budget counters are keyed by.
func (s Scopes) budgetKey() string {
	if s.BudgetKeyID != "" {
		return s.BudgetKeyID
	}
	return s.KeyID
}

// ScopeLimits pairs each scope in Scopes with the Limits that apply to it.
type ScopeLimits struct {
	// Key holds the key-level limits.
	Key Limits
	// User holds the per-user limits, sourced from the org membership.
	User Limits
	// Team holds the team-level limits.
	Team Limits
	// Org holds the org-level limits.
	Org Limits
}

// WithoutCostLimits returns l with the cost limits of every scope removed, so
// that a BudgetCounter given the result enforces token budgets only. Counting
// is not affected: cost usage keeps being recorded.
func (l ScopeLimits) WithoutCostLimits() ScopeLimits {
	l.Key.DailyCostLimit, l.Key.MonthlyCostLimit = 0, 0
	l.User.DailyCostLimit, l.User.MonthlyCostLimit = 0, 0
	l.Team.DailyCostLimit, l.Team.MonthlyCostLimit = 0, 0
	l.Org.DailyCostLimit, l.Org.MonthlyCostLimit = 0, 0
	return l
}

// HasCostLimits reports whether any scope of l sets a daily or monthly cost
// limit.
func (l ScopeLimits) HasCostLimits() bool {
	for _, s := range []Limits{l.Key, l.User, l.Team, l.Org} {
		if s.DailyCostLimit > 0 || s.MonthlyCostLimit > 0 {
			return true
		}
	}
	return false
}

// ScopeMask is a bit set naming the scopes of a request, used to tell a
// TokenRateRecorder which scopes carry a tokens-per-minute limit.
type ScopeMask uint8

// Scope bits of a ScopeMask.
const (
	// ScopeKey is the API key scope.
	ScopeKey ScopeMask = 1 << iota
	// ScopeUser is the per-user (org membership) scope.
	ScopeUser
	// ScopeTeam is the team scope.
	ScopeTeam
	// ScopeOrg is the organization scope.
	ScopeOrg
)

// TokenRateScopes returns the scopes of s whose limits set a non-zero
// TokensPerMinute. Scopes that do not exist for the request (an empty user or
// team ID) are left out.
func (l ScopeLimits) TokenRateScopes(s Scopes) ScopeMask {
	var m ScopeMask
	if l.Key.TokensPerMinute > 0 {
		m |= ScopeKey
	}
	if l.User.TokensPerMinute > 0 && s.UserID != "" {
		m |= ScopeUser
	}
	if l.Team.TokensPerMinute > 0 && s.TeamID != "" {
		m |= ScopeTeam
	}
	if l.Org.TokensPerMinute > 0 {
		m |= ScopeOrg
	}
	return m
}
