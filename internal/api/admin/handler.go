// Package admin provides HTTP handlers for the VoidLLM Admin API.
package admin

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/voidmind-io/voidllm/internal/alerts"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
	"github.com/voidmind-io/voidllm/internal/pricing"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
	"github.com/voidmind-io/voidllm/internal/sso"
	"github.com/voidmind-io/voidllm/internal/update"
)

// ModelHealthProvider provides upstream model health status for the admin API.
// It is implemented by *health.Checker and may be nil when health monitoring
// is not enabled.
type ModelHealthProvider interface {
	GetAllHealth() []health.ModelHealth
}

// Redis states reported on GET /license. They are decided at startup.
const (
	// RedisStatusDisabled means Redis is not configured.
	RedisStatusDisabled = "disabled"
	// RedisStatusActive means Redis is configured, licensed and was reachable
	// at startup.
	RedisStatusActive = "active"
	// RedisStatusUnlicensed means Redis is configured but the license did not
	// include multi-instance support at startup; Redis is not used.
	RedisStatusUnlicensed = "unlicensed"
	// RedisStatusUnreachable means Redis is configured and licensed but did
	// not answer at startup; rate limiting and cache invalidation run without
	// it.
	RedisStatusUnreachable = "unreachable"
	// RedisStatusConfigError means Redis is enabled with a configuration that
	// cannot be used, such as an invalid URL.
	RedisStatusConfigError = "config_error"
)

// Handler holds shared dependencies for all admin API handlers.
type Handler struct {
	// fallbackMu serializes fallback mutations (cycle-check + DB write) to make
	// them atomic at the process level. Acquired only when a CreateModel or
	// UpdateModel request includes a fallback_model_name change.
	//
	// Multi-instance cluster-wide serialization would require DB-level locking
	// (SELECT FOR UPDATE / advisory lock). For single-instance and typical
	// enterprise deployments the process-level mutex is sufficient.
	fallbackMu sync.Mutex

	DB            *db.DB
	HMACSecret    []byte
	EncryptionKey []byte // AES-256-GCM key for upstream API key encryption
	KeyCache      *cache.Cache[string, auth.KeyInfo]
	// KeyReloader coalesces full key cache reloads. When nil, handlers reload
	// the cache directly with auth.LoadKeysIntoCache.
	KeyReloader *auth.Reloader
	Registry    *proxy.Registry
	// ConfigFileModels holds the names of the models in the voidllm.yaml this
	// instance was started with, reported as in_config_file on model
	// responses. Nil means no model is in the file.
	ConfigFileModels map[string]struct{}
	AccessCache      *proxy.ModelAccessCache // in-memory model access cache; nil disables refresh
	AliasCache       *proxy.AliasCache       // in-memory model alias cache; nil disables refresh
	// OnPIIPolicyRefresh, when set, runs at the start of every PII policy
	// cache refresh. It is a test seam, like AfterMCPCacheRefresh.
	OnPIIPolicyRefresh func()
	PIIPolicies        *proxy.PIIPolicyCache // in-memory PII policy cache; nil disables refresh and means PII is off globally
	// PIIReportSource reports what the proxy of this instance enforces, for
	// the data protection report. Nil makes the report fail.
	PIIReportSource PIIReportSource
	// PIINameModel identifies the configured name recognition model. It is
	// only reported when model detection is configured.
	PIINameModel PIINameModel
	// PIINER reports the state of model detection for the license page. Nil
	// when model detection is not configured.
	PIINER PIINERStatusSource
	// PIINERMode is settings.pii.ner.mode, reported with PIINER.
	PIINERMode string
	// piiReportItemCap, piiReportRowCap and piiReportClock replace the list
	// bound, the CSV row bound and the clock of the data protection report in
	// tests. Zero values select the defaults.
	piiReportItemCap int
	piiReportRowCap  int
	piiReportClock   func() time.Time
	// UsageRetention is settings.retention.usage_events, which also purges the
	// PII detection counts. Zero keeps them forever.
	UsageRetention    time.Duration
	MCPServerCache    *proxy.MCPServerCache    // in-memory MCP server cache; nil falls back to DB
	MCPAccessCache    *proxy.MCPAccessCache    // in-memory MCP access cache; nil falls back to DB
	MCPTransportCache *proxy.MCPTransportCache // persistent transport + decrypted token cache; nil disables
	Redis             *voidredis.Client        // nil when Redis is not configured
	AuditLogger       *audit.Logger            // nil when audit logging is disabled
	// SkippedAtStartup lists the configured features that startup did not wire
	// because the license did not include them, see license.SkippedAtStartup.
	SkippedAtStartup []string
	// StartupConfigured says which of the features wired at startup the
	// configuration asks for.
	StartupConfigured license.StartupConfig
	// OTelActive is true when trace export was started.
	OTelActive bool
	// PIIEnabled is true when PII masking is switched on in the configuration.
	PIIEnabled bool
	License    *license.Holder // thread-safe license holder; Load() never returns nil
	// LicenseExpiry reports whether the running process saw its license expire.
	// Nil is treated as "not expired".
	LicenseExpiry *license.ExpiryState
	// RedisStatus is the state of Redis for this process, decided once at
	// startup. See the RedisStatus constants.
	RedisStatus string
	// LicenseHeartbeat starts the license heartbeat when a key is activated at
	// runtime. Nil disables that behavior (for example in dev mode).
	LicenseHeartbeat *license.HeartbeatManager
	FallbackMaxDepth int // from config; 0 = fallback disabled; exposed via GET /license
	// Pricing holds the list price catalog. Nil serves the embedded catalog
	// with refresh reported as disabled.
	Pricing *pricing.Manager
	// BudgetCounter provides the usage of token and cost budgets for
	// GET /budgets/status. It must be the counter the proxy enforces with.
	// Nil reports zero usage.
	BudgetCounter ratelimit.BudgetCounter
	// BudgetClock returns the current time for the budget windows and reset
	// times. Nil means time.Now. It must match the clock of BudgetCounter.
	BudgetClock func() time.Time
	// AlertSender delivers the test alert of a budget alert channel. Nil
	// makes the test endpoint report that delivery is unavailable.
	AlertSender *alerts.Sender
	// AlertAllowPrivateDestinations permits budget alert destinations on
	// private addresses and plain http, from
	// settings.budget_alerts.allow_private_destinations.
	AlertAllowPrivateDestinations bool
	// alertTestMu guards alertTestLast and alertTestSem, which rate-limit the
	// budget alert test endpoint; both are created on first use.
	alertTestMu   sync.Mutex
	alertTestLast map[string]time.Time
	alertTestSem  chan struct{}
	Log           *slog.Logger
	// AWSSigner signs Bedrock IAM test-connection probes. Nil makes such
	// probes report that credentials are unavailable.
	AWSSigner proxy.BedrockSigner
	// SSOProvider is the OIDC provider used for SSO login. Nil when SSO is
	// disabled or unlicensed.
	SSOProvider *sso.Provider
	// SSOConfig holds the SSO configuration passed from the application config.
	SSOConfig config.SSOConfig
	// HealthChecker provides upstream model health status. Nil when health
	// monitoring is not enabled.
	HealthChecker ModelHealthProvider
	// MCPHealthChecker provides MCP server health status. Nil when MCP health
	// monitoring is not enabled.
	MCPHealthChecker *health.MCPHealthChecker
	// MCPServer is the management MCP server (list_models, get_usage, etc.).
	// Nil when MCP is not configured — the route is only registered when non-nil.
	MCPServer *mcp.Server
	// CodeModeServer is the Code Mode MCP server (list_servers, search_tools,
	// execute_code). Nil when Code Mode is disabled — the /api/v1/mcp route is
	// only registered when non-nil.
	CodeModeServer *mcp.Server
	// MCPCallTimeout is the maximum duration for a single proxied MCP tool call
	// to an external server. Zero falls back to a 30-second default. This is
	// the buffered-path (mcp.HTTPTransport.Call) timeout only — it never
	// applies to the transparent streaming proxy path (HandleMCPProxy); see
	// MCPStreamIdleTimeout.
	MCPCallTimeout time.Duration
	// MCPStreamIdleTimeout bounds the transparent streaming proxy path
	// (HandleMCPProxy, mcp.HTTPTransport.Forward) as an idle timeout, not a
	// total-duration one — see config.MCPConfig.StreamIdleTimeout, which this
	// is populated from. Zero falls back to a 120-second default.
	MCPStreamIdleTimeout time.Duration
	// MCPStreamMaxBytes bounds the aggregate bytes HandleMCPProxy relays from
	// a single upstream response on the transparent streaming proxy path
	// before ending the stream — see config.MCPConfig.StreamMaxBytes, which
	// this is populated from via config.MCPConfig.EffectiveStreamMaxBytes.
	// Zero means unbounded: unlike MCPCallTimeout/MCPStreamIdleTimeout above,
	// this field is never given a built-in fallback at the call site, because
	// zero is this field's own valid, deliberate "no limit" value rather
	// than a "not configured" sentinel — see the config field's doc for why
	// that distinction requires a pointer one level up. A Handler built
	// directly (e.g. in tests) without setting this field is therefore
	// unbounded on this path, not defaulted to 100 MiB; production wiring
	// (internal/app) always resolves a concrete value before assigning here.
	MCPStreamMaxBytes int64
	// MCPLogger receives asynchronous usage events for proxied MCP tool calls.
	// Nil disables usage logging for MCP proxy calls.
	MCPLogger MCPToolCallLogger
	// MCPSessionRegistry tracks, per external MCP server and per
	// (organization, API key) SessionScope (see mcp.NewClientSessionScope),
	// which legacy Mcp-Session-Id values the upstream has actually issued to
	// that caller. HandleMCPProxy consults it before relaying an inbound
	// Mcp-Session-Id upstream on the transparent proxy path, and records into
	// it whenever an upstream response carries one — see that handler and
	// mcp.SessionRegistry's own doc for the full contract, including why this
	// lives here rather than on any single *mcp.HTTPTransport. Constructed
	// once, in internal/app, and shared across every request.
	//
	// Nil FAILS CLOSED, not open: HandleMCPProxy treats every caller-supplied
	// Mcp-Session-Id as unrecognized and drops it, rather than skipping the
	// check and relaying every session unconditionally. A nil registry here
	// is a configuration error — production wiring always sets it — and a
	// tenant-isolation control must break loudly on a configuration error
	// (legacy session continuity stops working, which is immediately
	// visible) instead of silently degrading into the pre-fix, unchecked
	// behavior. A Handler built directly without this field, such as in a
	// test that does not exercise this path, gets the same fail-closed
	// treatment — it never sees an unchecked session relayed on its behalf.
	MCPSessionRegistry *mcp.SessionRegistry
	// PrivateAllowlist carries settings.network.allowed_private_hosts (its
	// AllowedPrefixes and AllowedHosts). Never set AllowAll on it: the allow-all
	// switches are separate fields.
	PrivateAllowlist mcp.SSRFPolicy
	// MCPAllowPrivateURLs disables SSRF protection for MCP server URLs.
	// Set via YAML config only — not exposed in Admin API.
	MCPAllowPrivateURLs bool
	// Resolver resolves host names when MCP server and alert destination URLs
	// are validated against internal addresses. Nil uses net.DefaultResolver.
	Resolver HostResolver
	// MCPAllowedOrigins is the explicit Origin allowlist for MCP endpoints
	// (docs/mcp-v2.md §4.1's mandatory Origin validation). Empty (the
	// default) falls back to a built-in localhost-only allowlist — see
	// mcpOriginMiddleware and isDefaultAllowedOrigin, and
	// config.MCPConfig.AllowedOrigins for why this no longer falls back to
	// matching the request's own Host. Set via YAML config only — not
	// exposed in Admin API.
	MCPAllowedOrigins []string
	// ToolCache holds cached tool schemas from upstream MCP servers for use by
	// Code Mode. Nil when Code Mode is disabled.
	ToolCache *mcp.ToolCache
	// BuiltinTools returns the tools of the in-process built-in VoidLLM MCP
	// server. It is set regardless of Code Mode and lets the admin API test and
	// list the built-in server, which has no URL to probe. Nil means the
	// built-in server is not wired (tests).
	BuiltinTools func() []mcp.Tool
	// OAuthUser performs per-user OAuth sign-in for MCP servers with auth type
	// oauth_user and supplies the callers' tokens to the MCP transport. Nil
	// disables such servers.
	OAuthUser *userauth.Service
	// UserTools caches the tool listings of oauth_user servers per (server,
	// user). Nil disables listing them.
	UserTools *mcp.UserToolCache
	// OAuthCallbackThrottle limits the public OAuth callback per client
	// address. Nil disables the limit.
	OAuthCallbackThrottle *auth.LoginThrottle
	// oauthProbeMu guards oauthProbeLast, the per-key time of the last
	// discovery request.
	// OAuthProbeCooldown is the shortest time between two discovery requests of
	// one key. Zero means five seconds.
	OAuthProbeCooldown time.Duration
	oauthProbeMu       sync.Mutex
	oauthProbeLast     map[string]time.Time
	// CodeExecutor runs Code Mode JavaScript in sandboxed QJS runtimes.
	// Nil when Code Mode is disabled.
	CodeExecutor *mcp.Executor
	// CodePool is the QJS runtime pool backing CodeExecutor. Held here so that
	// app.cleanup can drain and close the pool on graceful shutdown.
	// Nil when Code Mode is disabled.
	CodePool *mcp.RuntimePool
	// LoginThrottle enforces per-IP and per-account brute-force protection on
	// the login endpoint. Nil disables throttling (test environments only).
	LoginThrottle *auth.LoginThrottle
	// UpdateChecker provides cached update status read from the settings table.
	// Nil in dev builds and when settings.update_check is false; GetUpdateStatus returns a static
	// response in that case.
	UpdateChecker *update.Checker
	// ReloadModels triggers an in-process rebuild of the model registry,
	// including the license-aware fallback gating. Called from SetLicense
	// to apply license changes immediately, independent of Redis pub/sub.
	// Must be safe to call concurrently. May be nil — callers must nil-check.
	ReloadModels func(context.Context) error
	// AfterMCPCacheRefresh is called at the end of every refreshMCPCaches
	// run — after MCPServerCache, MCPTransportCache, and MCPSessionRegistry
	// have all already been reloaded from the same query — so a caller that
	// needs to react to the active MCP server set changing (in particular
	// internal/app wiring a *mcp.ListenManager's targets to the current set
	// of active servers and their resolved transports) does so promptly
	// after a mutation, rather than waiting for its own independent polling
	// interval. Set once, in internal/app, only when that reaction is
	// actually needed (e.g. Code Mode's ToolCache is enabled); nil is a
	// perfectly ordinary configuration and callers must nil-check.
	AfterMCPCacheRefresh func()
	// AfterMCPAccessRefresh is called at the end of every refreshMCPAccessCache
	// run — after MCPAccessCache has already been reloaded — with the
	// precise scope the mutation itself is known to affect: SetKeyMCPAccess
	// resolves a KeyID-only scope, SetTeamMCPAccess a TeamID-only scope, and
	// SetOrgMCPAccess an OrgID-only scope — see MCPAccessRefreshScope's own
	// doc for why each mutation can be scoped this precisely instead of
	// always falling back to the whole organization. Set once, in
	// internal/app, only when Code Mode is enabled — wired to notify a Code
	// Mode *mcp.Server's subscriptions/listen subscribers in that scope that
	// their own view of tools/list may have changed (see NotifyScope's own
	// doc in internal/mcp/subscriptions.go). nil is a perfectly ordinary
	// configuration and callers must nil-check.
	AfterMCPAccessRefresh func(scope MCPAccessRefreshScope)
	// AfterMCPBlocklistChange is called after every AddMCPServerBlocklist or
	// RemoveMCPServerBlocklist mutation, with the MCP server ID whose
	// blocklist changed. See AfterMCPAccessRefresh's own doc for why this
	// exists and where it is wired — the server ID here lets the wiring
	// scope the notification precisely, via the same AccessChecker Code
	// Mode's own tools/list content is scoped by, rather than falling back
	// to a whole organization. nil is a perfectly ordinary configuration.
	AfterMCPBlocklistChange func(serverID string)
	// NotifyMCPServerScopeChange is called after every mutation that may
	// change what a caller can see on a Code Mode subscriptions/listen
	// stream: CreateMCPServer (and its Org/Team variants), UpdateMCPServer
	// (whenever the alias, OrgID, TeamID, or CodeModeEnabled changed),
	// DeleteMCPServer, ActivateMCPServer, or DeactivateMCPServer — every one
	// of them checked individually, since each has its own "before" state (or
	// none at all, for a brand-new server).
	//
	// before is a snapshot of the server's scope captured BEFORE the
	// mutation ran, or nil when there is no "before" to speak of (a
	// newly-created server). serverID is the server's own (stable, immutable)
	// database ID, used to notify whoever can see it under the LIVE,
	// POST-mutation cache — refreshMCPCaches must have already run by the
	// time this is called, or that half of the notification would resolve
	// against stale state.
	//
	// The two halves are deliberately independent, not an if/else: a caller
	// who could see the server BEFORE (via before) and a caller who can see
	// it AFTER (via serverID, resolved live) are not necessarily the same
	// set — an alias rename or a CodeModeEnabled false->true flip is exactly
	// the case where they differ, and both sets must be told their own view
	// of tools/list may have changed. See mcp.NotifiedServerScope's own doc
	// for why a live-cache lookup alone cannot cover the "before" half: a
	// deleted or deactivated server no longer resolves by ID in that cache at
	// all, so a live-cache-based notification for it would silently reach
	// nobody.
	//
	// Set once, in internal/app, only when Code Mode is enabled — wired to
	// fire two independent mcp.Server.NotifyToolsListChanged calls, one
	// Server-scoped against before (when non-nil) and one ServerID-scoped
	// against serverID (when non-empty). nil is a perfectly ordinary
	// configuration and every call site nil-checks before invoking.
	NotifyMCPServerScopeChange func(before *mcp.NotifiedServerScope, serverID string)
	// MCPListenMaxDuration bounds how long a subscriptions/listen stream on
	// either built-in MCP server may run before mcp_handler.go proactively
	// ends it with a graceful complete response, computed once at startup
	// from the effective WriteTimeout of whichever Fiber app actually hosts
	// the MCP routes (internal/app/routes.go's mcpListenMaxDuration — see
	// its own doc). The zero value (a Handler built directly, e.g. in a test
	// that never exercises this path, without app wiring) refuses every
	// subscriptions/listen request rather than opening an unbounded stream —
	// fail closed, not fail open, matching MCPSessionRegistry's identical
	// zero-value discipline above.
	MCPListenMaxDuration time.Duration
}

// swaggerErrorResponse is the standard API error envelope used in OpenAPI docs.
// It is an alias for apierror.SwaggerResponse kept here for Swagger annotation compatibility.
// The alias is referenced only in swagger @Failure comments (invisible to staticcheck).
//
//lint:ignore U1000 referenced in swagger @Failure annotations which staticcheck cannot see
type swaggerErrorResponse = apierror.SwaggerResponse

// paginationParams holds the parsed cursor and limit for paginated list endpoints.
type paginationParams struct {
	Limit  int
	Cursor string
}

// wantsSummary reports whether the request opted in to the optional summary
// object on a list response via the query parameter summary=true.
func wantsSummary(c fiber.Ctx) bool {
	return c.Query("summary") == "true"
}

// parsePagination extracts and clamps pagination query parameters from the request.
// limit defaults to 20 and is clamped to [1, 100].
// cursor is a raw UUIDv7 string used as a keyset pagination lower bound.
// An error is returned if cursor is non-empty but not a valid UUID.
func parsePagination(c fiber.Ctx) (paginationParams, error) {
	limit := fiber.Query[int](c, "limit", 20)
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	cursor := c.Query("cursor", "")
	if cursor != "" {
		if _, err := uuid.Parse(cursor); err != nil {
			return paginationParams{}, fmt.Errorf("invalid cursor format")
		}
	}
	return paginationParams{Limit: limit, Cursor: cursor}, nil
}

// reloadAccessCache reloads all model access allowlists from the database into
// the in-memory access cache and returns any load error without logging it.
// If AccessCache is nil the call is a no-op and returns nil. Callers that must
// fail closed on a failed reload (key rotation) use this directly.
func (h *Handler) reloadAccessCache(ctx context.Context) error {
	if h.AccessCache == nil {
		return nil
	}
	orgA, teamA, keyA, err := h.DB.LoadAllModelAccess(ctx)
	if err != nil {
		return fmt.Errorf("reload model access cache: %w", err)
	}
	h.AccessCache.Load(orgA, teamA, keyA)
	return nil
}

// refreshAccessCache reloads all model access allowlists from the database into
// the in-memory access cache. It is called after any Set*ModelAccess mutation
// so that the hot path immediately reflects the updated configuration.
// If AccessCache is nil the call is a no-op. A load failure is logged and
// otherwise ignored.
func (h *Handler) refreshAccessCache(ctx context.Context) {
	if err := h.reloadAccessCache(ctx); err != nil {
		h.Log.ErrorContext(ctx, "refresh model access cache", slog.String("error", err.Error()))
	}
}

// refreshMCPCaches performs a single LoadAllActiveMCPServers query and feeds
// the result to MCPServerCache, MCPTransportCache, and MCPSessionRegistry. It
// is called after any MCP server mutation (create, update, delete,
// activate/deactivate) so that both hot-path caches are updated atomically
// from one DB round-trip, and so MCPSessionRegistry.Reconcile prunes every
// server ID that just left the active set — see that method's doc for why
// reusing this one query, rather than a dedicated call threaded through each
// mutation path individually, is what lets it catch a server leaving the
// active set through any of them. If all three are nil the call is a no-op.
func (h *Handler) refreshMCPCaches(ctx context.Context) {
	if h.MCPServerCache == nil && h.MCPTransportCache == nil && h.MCPSessionRegistry == nil {
		return
	}
	servers, err := h.DB.LoadAllActiveMCPServers(ctx)
	if err != nil {
		h.Log.ErrorContext(ctx, "refresh mcp caches", slog.String("error", err.Error()))
		return
	}
	if h.MCPServerCache != nil {
		h.MCPServerCache.LoadAll(servers)
	}
	if h.MCPTransportCache != nil {
		h.MCPTransportCache.LoadAll(servers)
	}
	if h.MCPSessionRegistry != nil {
		activeIDs := make([]string, len(servers))
		for i := range servers {
			activeIDs[i] = servers[i].ID
		}
		h.MCPSessionRegistry.Reconcile(activeIDs)
	}
	if h.AfterMCPCacheRefresh != nil {
		h.AfterMCPCacheRefresh()
	}
}

// MCPAccessRefreshScope identifies which subscriptions/listen subscribers an
// MCP access allowlist mutation should notify, mirroring how precisely each
// Set*MCPAccess handler already knows its own blast radius: SetKeyMCPAccess
// only ever changes one key's own effective access, SetTeamMCPAccess one
// team's, and SetOrgMCPAccess one org's. Exactly one field is set per call —
// see refreshMCPAccessCache's own callers (mcp_access.go) and
// NotifyScope's own doc for the corresponding mcp package type this is
// translated into by internal/app's wiring.
type MCPAccessRefreshScope struct {
	OrgID  string
	TeamID string
	KeyID  string
}

// reloadMCPAccessCache reloads all MCP access allowlists from the database
// into the in-memory MCP access cache and returns any load error without
// logging it. scope is forwarded to AfterMCPAccessRefresh, if set, once the
// reload completes. If MCPAccessCache is nil the call is a no-op returning nil
// and AfterMCPAccessRefresh is not invoked, since nothing in the hot path
// changed. Callers that must fail closed on a failed reload (key rotation) use
// this directly.
func (h *Handler) reloadMCPAccessCache(ctx context.Context, scope MCPAccessRefreshScope) error {
	if h.MCPAccessCache == nil {
		return nil
	}
	orgA, teamA, keyA, err := h.DB.LoadAllMCPAccess(ctx)
	if err != nil {
		return fmt.Errorf("reload mcp access cache: %w", err)
	}
	h.MCPAccessCache.Load(orgA, teamA, keyA)
	if h.AfterMCPAccessRefresh != nil {
		h.AfterMCPAccessRefresh(scope)
	}
	return nil
}

// refreshMCPAccessCache reloads all MCP access allowlists from the database
// into the in-memory MCP access cache. It is called after any Set*MCPAccess
// mutation so that the hot path immediately reflects the updated
// configuration. scope identifies exactly which subscribers the mutation is
// known to affect — forwarded to AfterMCPAccessRefresh, if set, once the
// cache reload completes. If MCPAccessCache is nil the call is a no-op —
// AfterMCPAccessRefresh is not invoked in that case either, since nothing in
// the hot path actually changed. A load failure is logged and otherwise
// ignored.
func (h *Handler) refreshMCPAccessCache(ctx context.Context, scope MCPAccessRefreshScope) {
	if err := h.reloadMCPAccessCache(ctx, scope); err != nil {
		h.Log.ErrorContext(ctx, "refresh mcp access cache", slog.String("error", err.Error()))
	}
}

// negativeLimitField returns the JSON name of the first negative limit among
// the given values, or "" when none is negative. Nil pointers (unchanged
// fields in update requests) are skipped.
func negativeLimitField(daily, monthly *int64, perMinute, perDay *int, tokensPerMinute *int64) string {
	switch {
	case daily != nil && *daily < 0:
		return "daily_token_limit"
	case monthly != nil && *monthly < 0:
		return "monthly_token_limit"
	case perMinute != nil && *perMinute < 0:
		return "requests_per_minute"
	case perDay != nil && *perDay < 0:
		return "requests_per_day"
	case tokensPerMinute != nil && *tokensPerMinute < 0:
		return "tokens_per_minute"
	}
	return ""
}

// maxTokensPerMinute is the largest accepted tokens_per_minute value. It keeps
// the value within the integers every JSON client represents exactly.
const maxTokensPerMinute int64 = 1_000_000_000_000

// tokensPerMinuteTooLarge reports whether v is set and above maxTokensPerMinute.
func tokensPerMinuteTooLarge(v *int64) bool {
	return v != nil && *v > maxTokensPerMinute
}

// errTokensPerMinuteTooLarge is the message of a tokens_per_minute above the maximum.
const errTokensPerMinuteTooLarge = "tokens_per_minute must be <= 1000000000000"

// rejectNegativeLimits sends a 400 naming the offending field when any limit
// is negative, or when tokens_per_minute is above maxTokensPerMinute. The bool result reports whether a response was sent.
func rejectNegativeLimits(c fiber.Ctx, daily, monthly *int64, perMinute, perDay *int, tokensPerMinute *int64) (bool, error) {
	if name := negativeLimitField(daily, monthly, perMinute, perDay, tokensPerMinute); name != "" {
		return true, apierror.BadRequest(c, name+" must be >= 0")
	}
	if tokensPerMinuteTooLarge(tokensPerMinute) {
		return true, apierror.BadRequest(c, errTokensPerMinuteTooLarge)
	}
	return false, nil
}

// refreshKeyCaches makes a change to org, team or membership limits take
// effect on every instance. When Redis is configured it publishes payload on
// voidredis.ChannelKeys asynchronously so other instances reload too, then
// reloads the local key cache (blocking until a load that started after the
// database write has finished, so the change is visible when the handler
// returns).
//
// The publish runs in its own goroutine under a fresh context bounded by
// keyInvalidationPublishTimeout, independent of ctx: the database write is
// already committed, so the other instances must hear about it even when the
// client disconnects, and the local reload never waits for Redis. The goroutine
// is bounded by that timeout. Failures are logged and never fail the request:
// the database write already succeeded and the periodic reload retries
// regardless. The local reload stays bounded by ctx.
// It reports whether the local reload succeeded.
func (h *Handler) refreshKeyCaches(ctx context.Context, op, payload string) bool {
	if h.Redis != nil {
		go h.publishKeyInvalidations(op, []string{payload})
	}

	var err error
	if h.KeyReloader != nil {
		err = h.KeyReloader.Reload(ctx)
	} else {
		err = auth.LoadKeysIntoCache(ctx, h.DB, h.KeyCache, h.Log)
	}
	if err != nil {
		h.Log.ErrorContext(ctx, op+": reload key cache", slog.String("error", err.Error()))
	}
	return err == nil
}

// adminsChangedMsg answers a request that kept meeting a concurrent change of
// the system admins, see db.ErrSystemAdminsChanged.
const adminsChangedMsg = "system admins or memberships changed at the same time; try again"

// refreshKeyCachesForRole is refreshKeyCaches after a role of userID changed: a
// role in orgID, or the system admin flag when orgID is empty. When the local
// reload fails, the cached keys concerned still carry the old role, so they are
// removed: requests with them are refused on this instance until a reload
// succeeds.
func (h *Handler) refreshKeyCachesForRole(ctx context.Context, op, userID, orgID string) {
	if h.refreshKeyCaches(ctx, op, auth.KeyInvalidationReload) {
		return
	}
	h.removeCachedKeys(func(ki auth.KeyInfo) bool {
		return ki.UserID == userID && (orgID == "" || ki.OrgID == orgID)
	})
}

// removeCachedKeys removes every cached key for which match reports true.
func (h *Handler) removeCachedKeys(match func(auth.KeyInfo) bool) {
	var hashes []string
	h.KeyCache.Range(func(hash string, ki auth.KeyInfo) bool {
		if match(ki) {
			hashes = append(hashes, hash)
		}
		return true
	})
	for _, hash := range hashes {
		h.KeyCache.Delete(hash)
	}
}

// publishKeyReload asks every other instance to reload its key cache after a
// key was created, updated or rotated here, so the change does not wait for the
// periodic reload. It publishes asynchronously like refreshKeyCaches and is a
// no-op without Redis. The local cache is already updated by the caller.
func (h *Handler) publishKeyReload(op string) {
	if h.Redis != nil {
		go h.publishKeyInvalidations(op, []string{auth.KeyInvalidationReload})
	}
}

// keyInvalidationPublishTimeout bounds the Redis publishes of one
// publishKeyInvalidations call.
const keyInvalidationPublishTimeout = 2 * time.Second

// publishKeyInvalidations publishes each payload on voidredis.ChannelKeys under
// a context that is independent of any request and bounded by
// keyInvalidationPublishTimeout in total. Failures are logged. h.Redis must be
// non-nil.
func (h *Handler) publishKeyInvalidations(op string, payloads []string) {
	ctx, cancel := context.WithTimeout(context.Background(), keyInvalidationPublishTimeout)
	defer cancel()
	for _, payload := range payloads {
		if err := h.Redis.PublishInvalidation(ctx, voidredis.ChannelKeys, payload); err != nil {
			h.Log.ErrorContext(ctx, op+": publish key cache invalidation", slog.String("error", err.Error()))
		}
	}
}

// mcpSSRFPolicy returns the SSRF policy for MCP servers and their OAuth
// endpoints.
func (h *Handler) mcpSSRFPolicy() mcp.SSRFPolicy {
	p := h.PrivateAllowlist
	p.AllowAll = h.MCPAllowPrivateURLs
	return p
}

// alertSSRFPolicy returns the SSRF policy for budget alert destinations.
func (h *Handler) alertSSRFPolicy() mcp.SSRFPolicy {
	p := h.PrivateAllowlist
	p.AllowAll = h.AlertAllowPrivateDestinations
	return p
}

// ssoSSRFPolicy returns the SSRF policy for per-organization SSO discovery,
// which has no allow-all switch.
func (h *Handler) ssoSSRFPolicy() mcp.SSRFPolicy {
	return h.PrivateAllowlist
}
