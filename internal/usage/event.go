// Package usage provides async usage event logging for the proxy hot path.
// Events are enqueued via Log() (non-blocking) and written to the database
// in batches by a background goroutine.
package usage

import (
	"time"

	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
)

// Event represents a single proxy request for usage tracking. All fields are
// populated by the proxy handler immediately after the response is sent; none
// of them are computed inside the logger, except CreatedAt which Logger.Log
// stamps when left zero.
type Event struct {
	// KeyID is the unique identifier of the API key that made the request.
	KeyID string
	// BudgetKeyID is the ID the key's budget counters are keyed by (the root
	// of its rotation lineage). Empty means KeyID. It is not stored; usage
	// events keep the real KeyID for reporting.
	BudgetKeyID string
	// KeyType is the category of the key: user_key, team_key, or sa_key.
	KeyType string
	// OrgID is the organization the key belongs to.
	OrgID string
	// TeamID is the team the key is scoped to. Empty if not team-scoped.
	TeamID string
	// UserID is the user the key belongs to. Empty if not user-scoped.
	UserID string
	// ServiceAccountID is the service account the key belongs to. Empty if not a SA key.
	ServiceAccountID string
	// ModelName is the canonical upstream model name that actually served the request.
	// When fallback is active, this is the fallback model's name.
	ModelName string
	// RequestedModelName is the model name the client originally requested.
	// Equal to ModelName when no fallback occurred. Empty for legacy events.
	RequestedModelName string
	// PromptTokens is the number of input tokens consumed.
	PromptTokens int
	// CompletionTokens is the number of output tokens produced.
	CompletionTokens int
	// TotalTokens is the sum of prompt and completion tokens.
	TotalTokens int
	// CachedReadTokens is the subset of PromptTokens served from an upstream
	// prompt cache, billed below the normal input rate. Zero when the
	// provider reports no cache read.
	CachedReadTokens int
	// CacheWriteTokens is the subset of PromptTokens written to an upstream
	// prompt cache (Anthropic only), billed above the normal input rate.
	// Zero for providers without a cache-write concept.
	CacheWriteTokens int
	// CostEstimate is the estimated cost in USD, or nil if pricing is not configured.
	CostEstimate *float64
	// DurationMS is the total request duration in milliseconds.
	DurationMS int
	// TTFT_MS is the time to first token in milliseconds. Nil for non-streaming requests.
	TTFT_MS *int
	// TokensPerSecond is the generation throughput. Nil when unavailable.
	TokensPerSecond *float64
	// StatusCode is the HTTP status code returned to the client.
	StatusCode int
	// RequestID is the per-request trace ID set by the request ID middleware.
	// It correlates the usage record with the proxy access log and audit log.
	RequestID string
	// TokenRateScopes names the scopes of the request that carry a
	// tokens-per-minute limit; the usage logger counts the request's tokens
	// (cached prompt-cache reads excluded) into exactly those. It is not stored.
	TokenRateScopes ratelimit.ScopeMask
	// PIIModelName is the configured name of the model entry the request
	// resolved to, as opposed to ModelName, which for a wildcard entry is the
	// requested ID verbatim. pii_usage_hourly groups by it, so no
	// request-controlled text reaches the PII statistics.
	PIIModelName string
	// PIIOnly marks an event that carries PII counts and nothing else, for
	// requests that have no usage event (count_tokens). It is not stored in
	// usage_events or usage_hourly and does not count against budgets or rates.
	PIIOnly bool
	// PIICounts is the number of PII values replaced in the request body that
	// was forwarded, per category. It holds counts only and is zero when PII
	// anonymization did not apply. It is written to pii_usage_hourly and is not
	// part of usage_events.
	PIICounts pii.TypeCounts
	// CreatedAt is the wall-clock time the request completed, used both as
	// the stored created_at value and as the basis for the hourly rollup
	// bucket. Callers do not need to set it — Logger.Log stamps it with the
	// current UTC time when it is left zero.
	CreatedAt time.Time
}
