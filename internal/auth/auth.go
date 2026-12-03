// Package auth provides Bearer token authentication middleware and RBAC
// enforcement for VoidLLM's proxy and admin APIs.
package auth

import (
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// KeyInfo holds the authenticated identity and limits associated with an API key.
type KeyInfo struct {
	// ID is the unique identifier of the API key record.
	ID string
	// BudgetKeyID is the ID the key's token and cost budget counters are keyed
	// by. A rotated key shares the budget of the key it replaced, so this is
	// the root key ID of its rotation lineage; it equals ID for a key that was
	// never created by a rotation.
	BudgetKeyID string
	// KeyType is the category of the key: keygen.KeyTypeUser, KeyTypeTeam, or KeyTypeSA.
	KeyType string
	// Role is the RBAC role assigned to this key: RoleSystemAdmin, RoleOrgAdmin, RoleTeamAdmin, or RoleMember.
	Role string
	// OrgID is the organization this key belongs to.
	OrgID string
	// TeamID is the team this key acts for. Empty if not team-scoped. For a
	// sa_key it is the owning service account's team, since api_keys.team_id is
	// never set on sa_key rows (see KeyInfoFromRecord).
	TeamID string
	// UserID is the user this key belongs to. Empty if not user-scoped.
	UserID string
	// ServiceAccountID is the service account this key belongs to. Empty if not a SA key.
	ServiceAccountID string
	// Name is the human-readable label for the key.
	Name string
	// DailyTokenLimit is the maximum number of tokens allowed per day. Zero means unlimited.
	DailyTokenLimit int64
	// MonthlyTokenLimit is the maximum number of tokens allowed per month. Zero means unlimited.
	MonthlyTokenLimit int64
	// RequestsPerMinute is the maximum number of requests allowed per minute. Zero means unlimited.
	RequestsPerMinute int
	// RequestsPerDay is the maximum number of requests allowed per day. Zero means unlimited.
	RequestsPerDay int
	// DailyCostLimit is the maximum cost allowed per day (UTC). Zero means unlimited.
	DailyCostLimit money.Micros
	// MonthlyCostLimit is the maximum cost allowed per calendar month (UTC). Zero means unlimited.
	MonthlyCostLimit money.Micros
	// TokensPerMinute is the maximum tokens per minute for this key. Zero means unlimited.
	TokensPerMinute int64
	// ExpiresAt is the expiration time of the key. Nil means no expiration.
	ExpiresAt *time.Time

	// Hash is the HMAC-SHA256(hmacSecret, rawKey) value Middleware used to look
	// this KeyInfo up in keyCache — i.e. keyCache's own key for this exact
	// entry. Populated by Middleware on every successful authentication (never
	// persisted, never derivable from the DB row itself); it exists so a
	// caller that captured a KeyInfo at one point in time (e.g. an MCP
	// subscriptions/listen subscriber — see mcp.KeyIdentity.KeyHash) can later
	// re-run the identical keyCache.Get(hash) lookup Middleware performed, to
	// check whether the same key is still present, unexpired, and unchanged.
	// It is derived from a server-side HMAC secret and cannot be reversed to
	// recover the raw API key, so holding it in memory alongside the rest of
	// KeyInfo carries no additional secrecy requirement beyond KeyInfo's own.
	Hash string

	// OrgDailyTokenLimit is the org-level daily token limit cached alongside the key.
	// Zero means unlimited.
	OrgDailyTokenLimit int64
	// OrgMonthlyTokenLimit is the org-level monthly token limit cached alongside the key.
	// Zero means unlimited.
	OrgMonthlyTokenLimit int64
	// OrgRequestsPerMinute is the org-level requests-per-minute limit cached alongside the key.
	// Zero means unlimited.
	OrgRequestsPerMinute int
	// OrgRequestsPerDay is the org-level requests-per-day limit cached alongside the key.
	// Zero means unlimited.
	OrgRequestsPerDay int
	// OrgDailyCostLimit is the org-level daily cost limit cached alongside the key.
	// Zero means unlimited.
	OrgDailyCostLimit money.Micros
	// OrgMonthlyCostLimit is the org-level monthly cost limit cached alongside the key.
	// Zero means unlimited.
	OrgMonthlyCostLimit money.Micros
	// OrgTokensPerMinute is the maximum tokens per minute at this level, cached
	// alongside the key. Zero means unlimited.
	OrgTokensPerMinute int64

	// TeamDailyTokenLimit is the team-level daily token limit cached alongside the key.
	// Zero means unlimited.
	TeamDailyTokenLimit int64
	// TeamMonthlyTokenLimit is the team-level monthly token limit cached alongside the key.
	// Zero means unlimited.
	TeamMonthlyTokenLimit int64
	// TeamRequestsPerMinute is the team-level requests-per-minute limit cached alongside the key.
	// Zero means unlimited.
	TeamRequestsPerMinute int
	// TeamRequestsPerDay is the team-level requests-per-day limit cached alongside the key.
	// Zero means unlimited.
	TeamRequestsPerDay int
	// TeamDailyCostLimit is the team-level daily cost limit cached alongside the key.
	// Zero means unlimited.
	TeamDailyCostLimit money.Micros
	// TeamMonthlyCostLimit is the team-level monthly cost limit cached alongside the key.
	// Zero means unlimited.
	TeamMonthlyCostLimit money.Micros
	// TeamTokensPerMinute is the maximum tokens per minute at this level, cached
	// alongside the key. Zero means unlimited.
	TeamTokensPerMinute int64

	// UserDailyTokenLimit is the per-user daily token limit cached alongside the
	// key, sourced from the org membership. It applies across every key the
	// user owns in this org. Zero means unlimited.
	UserDailyTokenLimit int64
	// UserMonthlyTokenLimit is the per-user monthly token limit cached alongside
	// the key, sourced from the org membership. It applies across every key the
	// user owns in this org. Zero means unlimited.
	UserMonthlyTokenLimit int64
	// UserRequestsPerMinute is the per-user requests-per-minute limit cached
	// alongside the key, sourced from the org membership. It applies across
	// every key the user owns in this org. Zero means unlimited.
	UserRequestsPerMinute int
	// UserRequestsPerDay is the per-user requests-per-day limit cached alongside
	// the key, sourced from the org membership. It applies across every key the
	// user owns in this org. Zero means unlimited.
	UserRequestsPerDay int
	// UserDailyCostLimit is the per-user daily cost limit cached alongside the
	// key, sourced from the org membership. Zero means unlimited.
	UserDailyCostLimit money.Micros
	// UserMonthlyCostLimit is the per-user monthly cost limit cached alongside
	// the key, sourced from the org membership. Zero means unlimited.
	UserMonthlyCostLimit money.Micros
	// UserTokensPerMinute is the maximum tokens per minute at this level, cached
	// alongside the key. Zero means unlimited.
	UserTokensPerMinute int64
}

// Middleware returns a Fiber handler that authenticates requests via Bearer token
// or, on /v1/* proxy routes without any Authorization header (present but
// empty counts as present), the x-api-key header. It computes
// HMAC-SHA256 of the token with hmacSecret, looks up the hash in keyCache,
// checks expiration, and stores the KeyInfo in the request context.
func Middleware(keyCache *cache.Cache[string, KeyInfo], hmacSecret []byte) fiber.Handler {
	return func(c fiber.Ctx) error {
		// x-api-key (the Anthropic SDK default) is accepted on the proxy routes
		// (/v1/*) only, and only when the request carries no Authorization
		// header at all: any Authorization header, whatever its scheme or
		// value (even empty), takes precedence and is never combined with x-api-key. The admin API stays
		// Bearer-only.
		authz := c.Get("Authorization")
		token := extractBearerToken(authz)
		if c.Request().Header.Peek("Authorization") == nil && strings.HasPrefix(c.Path(), "/v1/") {
			token = strings.TrimSpace(c.Get("x-api-key"))
		}
		if token == "" {
			return apierror.SendProxy(c, fiber.StatusUnauthorized, "unauthorized", "missing authorization header")
		}

		if _, err := keygen.ValidatePrefix(token); err != nil {
			return apierror.SendProxy(c, fiber.StatusUnauthorized, "unauthorized", "invalid API key format")
		}

		// Hash is used as a cache map key. Map lookup is not constant-time, but
		// the hash is HMAC-SHA256 with a server-side secret, so an attacker cannot
		// control the hash value to exploit timing differences.
		hash := keygen.Hash(token, hmacSecret)
		keyInfo, ok := keyCache.Get(hash)
		if !ok {
			return apierror.SendProxy(c, fiber.StatusUnauthorized, "unauthorized", "invalid API key")
		}

		if keyInfo.ExpiresAt != nil && time.Now().After(*keyInfo.ExpiresAt) {
			keyCache.Delete(hash)
			return apierror.SendProxy(c, fiber.StatusUnauthorized, "unauthorized", "invalid API key")
		}

		keyInfo.Hash = hash
		c.Locals(keyInfoKey, &keyInfo)
		return c.Next()
	}
}

// extractBearerToken parses a Bearer token from an Authorization header value.
// Returns the token string, or empty string if the header is absent or malformed.
func extractBearerToken(header string) string {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	return token
}
