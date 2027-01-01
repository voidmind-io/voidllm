// Package app manages the top-level VoidLLM server lifecycle: construction,
// startup, signal handling, and phased graceful shutdown.
package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"golang.org/x/crypto/hkdf"

	"github.com/gofiber/fiber/v3"

	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"

	"github.com/voidmind-io/voidllm/internal/alerts"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	apihealth "github.com/voidmind-io/voidllm/internal/api/health"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/awsauth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/circuitbreaker"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/cooldown"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/docs"
	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
	"github.com/voidmind-io/voidllm/internal/metrics"
	voidotel "github.com/voidmind-io/voidllm/internal/otel"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/internal/pricing"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
	"github.com/voidmind-io/voidllm/internal/retention"
	"github.com/voidmind-io/voidllm/internal/router"
	"github.com/voidmind-io/voidllm/internal/shutdown"
	"github.com/voidmind-io/voidllm/internal/sso"
	"github.com/voidmind-io/voidllm/internal/update"
	"github.com/voidmind-io/voidllm/internal/upstreammodels"
	"github.com/voidmind-io/voidllm/internal/usage"
	"github.com/voidmind-io/voidllm/pkg/crypto"
	"github.com/voidmind-io/voidllm/pkg/keygen"
	"github.com/voidmind-io/voidllm/pkg/sanitize"
)

// Application is the top-level VoidLLM server lifecycle coordinator. It owns
// every long-lived dependency and orchestrates startup, signal handling, and
// phased graceful shutdown. All fields are unexported; callers interact only
// through New, Start, PrintBootstrapCredentials, and WaitForShutdown.
type Application struct {
	cfg             *config.Config
	log             *slog.Logger
	devMode         bool
	licHolder       *license.Holder
	rawLicenseKey   string
	licenseChanged  chan struct{} // another instance reported a license change
	bootstrapResult *auth.BootstrapResult

	database   *db.DB
	encKey     []byte
	hmacSecret []byte

	registry          *proxy.Registry
	keyCache          *cache.Cache[string, auth.KeyInfo]
	keyReloader       *auth.Reloader
	accessCache       *proxy.ModelAccessCache
	piiPolicies       *proxy.PIIPolicyCache
	aliasCache        *proxy.AliasCache
	mcpServerCache    *proxy.MCPServerCache
	mcpAccessCache    *proxy.MCPAccessCache
	mcpTransportCache *proxy.MCPTransportCache
	// mcpListenManager holds one subscriptions/listen stream per modern-era
	// external MCP server for Code Mode's ToolCache. Nil when Code Mode is
	// disabled — see reconcileMCPListenTargets, which no-ops in that case.
	mcpListenManager *mcp.ListenManager

	rateLimiter   ratelimit.Checker
	budgetCounter ratelimit.BudgetCounter
	// redisBudget is budgetCounter when budgets are shared through Redis,
	// kept by its concrete type because it has a worker to stop on shutdown.
	// Nil when budgets are counted in memory.
	redisBudget   *ratelimit.RedisBudgetCounter
	loginThrottle *auth.LoginThrottle
	// oauthCallbackThrottle limits the public MCP OAuth callback per address.
	oauthCallbackThrottle *auth.LoginThrottle
	usageLogger           *usage.Logger
	mcpLogger             *usage.MCPLogger
	auditLogger           *audit.Logger
	retentionCleaner      *retention.Cleaner
	// pricingManager serves the suggested list price catalog and refreshes it
	// when settings.pricing.catalog_refresh is enabled.
	pricingManager *pricing.Manager
	// alertService evaluates budget thresholds and delivers alerts.
	alertService  *alerts.Service
	healthChecker *health.Checker
	// upstreamModels fetches the model lists of pattern entries in the
	// background; it feeds GET /v1/models and model discovery.
	upstreamModels   *upstreammodels.Refresher
	mcpHealthChecker *health.MCPHealthChecker

	shutdownState *shutdown.State
	proxyHandler  *proxy.ProxyHandler
	adminHandler  *admin.Handler

	// redisClient is the Redis client when Redis answered at startup, nil
	// otherwise. redisConn is the client whenever Redis is configured; it is
	// what the budget counter uses and what cleanup closes.
	redisClient *voidredis.Client
	redisConn   *voidredis.Client
	redisCancel context.CancelFunc

	// nerService is the model based PII detector (managed helper); nil when
	// settings.pii.ner is off. cleanup stops the helper.
	nerService *ner.Service

	proxyApp *fiber.App
	adminApp *fiber.App

	// tunnelStreamBudget is the stream-duration cap playgroundTunnel passes to
	// proxy.SetTunnelStreamCap. It is derived in setupRoutes from the effective
	// WriteTimeout of whichever Fiber app ends up hosting the tunnel route
	// (a.proxyApp in single-port mode, a.adminApp in dual-port mode) — see
	// tunnelStreamBudget in routes.go for the derivation and its invariant.
	// Zero means "no cap": the hosting app has no WriteTimeout configured, so
	// there is no socket deadline for the proxy's own stream timer to race.
	tunnelStreamBudget time.Duration

	// otelShutdown flushes and closes the OTel TracerProvider on shutdown.
	// It is nil when OTel tracing is not enabled.
	otelShutdown func(context.Context) error

	// stopFuncs holds cleanup callbacks registered during Start. They are
	// invoked in LIFO order during cleanup().
	stopFuncs []func()

	// processStart is captured at the beginning of New, before the usage logger
	// starts. It bounds the one-time usage_hourly backfill.
	processStart time.Time
}

// dbUsageSeeder adapts *db.DB to the ratelimit.UsageSeeder interface. The DB
// method returns *sql.Rows (concrete type) while the interface requires
// ratelimit.RowScanner; this wrapper bridges the return type without introducing
// an import cycle between the db and ratelimit packages.
type dbUsageSeeder db.DB

func (s *dbUsageSeeder) QueryUsageSeed(ctx context.Context, monthStart, dayStart time.Time) (ratelimit.RowScanner, error) {
	return (*db.DB)(s).QueryUsageSeed(ctx, monthStart, dayStart)
}

func (s *dbUsageSeeder) QueryUsageTotals(ctx context.Context, from, until, dayStart time.Time) (ratelimit.RowScanner, error) {
	return (*db.DB)(s).QueryUsageTotals(ctx, from, until, dayStart)
}

// connectRedis connects to Redis when it is configured and lic allows
// multi-instance operation (see license.MultiInstanceEnabled). It returns
// conn, the client whenever the configuration is usable and licensed; client,
// the same client only when Redis answered a ping; and status, the state
// reported by the admin API. Without the license it logs one warning and
// returns no client without creating one or dialing, so the instance runs
// exactly as if Redis were not configured. The decision is made once at
// startup.
func connectRedis(ctx context.Context, rc config.RedisConfig, lic license.License, log *slog.Logger) (conn, client *voidredis.Client, status string) {
	if !rc.Enabled {
		return nil, nil, admin.RedisStatusDisabled
	}
	if err := voidredis.ValidateURL(rc.URL); err != nil {
		log.LogAttrs(ctx, slog.LevelError, "redis configuration invalid, continuing without redis",
			slog.String("error", voidredis.Redact(err.Error())),
		)
		return nil, nil, admin.RedisStatusConfigError
	}
	if !license.MultiInstanceEnabled(lic) {
		log.LogAttrs(ctx, slog.LevelWarn, "Redis requires an Enterprise license; running single-instance: rate limits, budgets and caches are per instance")
		return nil, nil, admin.RedisStatusUnlicensed
	}
	voidredis.SetLogger(log)
	conn, err := voidredis.NewUnverified(rc.URL, rc.KeyPrefix)
	if err != nil {
		log.LogAttrs(ctx, slog.LevelError, "redis configuration invalid, continuing without redis",
			slog.String("error", voidredis.Redact(err.Error())),
		)
		return nil, nil, admin.RedisStatusConfigError
	}
	pingCtx, pingCancel := context.WithTimeout(ctx, 5*time.Second)
	pingErr := conn.Ping(pingCtx)
	pingCancel()
	if pingErr != nil {
		log.LogAttrs(ctx, slog.LevelError, "redis connection failed, continuing without redis; budgets are shared once redis is reachable",
			slog.String("error", pingErr.Error()),
		)
		return conn, nil, admin.RedisStatusUnreachable
	}
	log.LogAttrs(ctx, slog.LevelInfo, "redis connected")
	return conn, conn, admin.RedisStatusActive
}

// redisBudgetDrainTimeout bounds how long shutdown waits for the final budget
// totals to be written to Redis.
const redisBudgetDrainTimeout = 5 * time.Second

// stopRedisBudget has the Redis budget counter write its final totals and
// stops it, giving up after redisBudgetDrainTimeout. It must run after the
// usage logger has stopped and before the Redis client is closed.
func stopRedisBudget(counter *ratelimit.RedisBudgetCounter) {
	ctx, cancel := context.WithTimeout(context.Background(), redisBudgetDrainTimeout)
	defer cancel()
	counter.Stop(ctx)
}

// modelNames returns the set of the names of the configured models.
func modelNames(models []config.ModelConfig) map[string]struct{} {
	names := make(map[string]struct{}, len(models))
	for _, m := range models {
		names[m.Name] = struct{}{}
	}
	return names
}

// New constructs a fully-initialised Application by wiring all dependencies in
// the exact order required by their dependency graph. Startup order:
//
//  1. Open DB and run migrations
//  2. Parse encryption key
//  3. Sync YAML models to DB
//  4. Build registry from YAML + overlay DB models
//  5. HKDF-derive HMAC secret
//  6. Bootstrap auth, load keys into cache
//  7. Seed token counter from DB, create rate limiter
//  8. Start usage logger (and audit logger if enabled)
//  9. Load model access cache and alias cache from DB
//  10. Connect Redis (optional) and start pub/sub subscriber
//  11. Create shutdown state, proxy handler, admin handler
//
// New returns a non-nil error if any required step fails; in that case no
// goroutines have been started and no cleanup is needed by the caller.
func New(cfg *config.Config, log *slog.Logger, devMode bool) (*Application, error) {
	processStart := time.Now()
	ctx := context.Background()

	enterpriseDev := devMode && (os.Getenv("VOIDLLM_ENTERPRISE_DEV") == "1" || os.Getenv("VOIDLLM_ENTERPRISE_DEV") == "true")
	if enterpriseDev {
		log.LogAttrs(ctx, slog.LevelWarn, "ENTERPRISE DEV MODE: all enterprise features enabled without license")
	}

	prefixes, hosts, err := config.ParseAllowedPrivateHosts(cfg.Settings.Network.AllowedPrivateHosts)
	if err != nil {
		return nil, err
	}
	privateAllowlist := mcp.SSRFPolicy{
		AllowedPrefixes: prefixes,
		AllowedHosts:    hosts,
		ProxyGuarded:    cfg.Settings.Network.ProxyGuardedDestinationsEnabled(),
	}
	warnGuardedDestinationsDirect(log, privateAllowlist.ProxyGuarded)
	mcpPolicy := privateAllowlist
	mcpPolicy.AllowAll = cfg.Settings.MCP.AllowPrivateURLs
	alertPolicy := privateAllowlist
	alertPolicy.AllowAll = cfg.Settings.BudgetAlerts.AllowPrivateDestinations

	// Step 1: open database and run migrations.
	database, err := db.Open(ctx, cfg.Database)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	database.WarnIfNotWAL(ctx, log)

	if err := db.RunMigrations(ctx, database.SQL(), database.Dialect(), log); err != nil {
		database.Close() //nolint:errcheck // best-effort on error path
		return nil, fmt.Errorf("run migrations: %w", err)
	}

	configKey := cfg.Settings.License

	// The instance ID binds trial keys to this installation. If it cannot be
	// resolved, bound trial keys are rejected while unbound keys still work.
	licenseInstanceID, instErr := license.GetOrCreateInstanceID(ctx, database)
	if instErr != nil {
		log.LogAttrs(ctx, slog.LevelWarn, "license: instance ID unavailable, bound trial keys will be rejected",
			slog.String("error", instErr.Error()))
		licenseInstanceID = ""
	}

	// A trial that ended gives way to a configured paid key.
	if !enterpriseDev {
		if err := license.ReplaceEndedTrial(ctx, database, configKey, licenseInstanceID, nil, time.Now()); err != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "license: failed to replace the ended trial",
				slog.String("error", err.Error()))
		}
	}

	// Check DB for a cached license JWT (refreshed by heartbeat on a previous run).
	cachedKey, cachedErr := database.GetSetting(ctx, "license_jwt")
	if cachedErr != nil {
		log.LogAttrs(ctx, slog.LevelWarn, "license: failed to read the stored key, using the configured one",
			slog.String("error", cachedErr.Error()))
	}

	// A paid key bought after the stored trial takes its place before anything
	// uses the stored key.
	if !enterpriseDev {
		next, err := license.ReplaceStoredTrial(ctx, database, cachedKey, configKey, licenseInstanceID)
		if err != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "license: failed to store the configured key, using it until the next sync finds the trial",
				slog.String("error", err.Error()))
			next = ""
		}
		cachedKey = next
	}

	// Prefer DB-cached key (refreshed by heartbeat), fall back to config.
	licenseKey := configKey
	if cachedKey != "" {
		licenseKey = cachedKey
	}

	loadLicense := func(key string) license.License {
		l, loadErr := license.LoadForStartup(ctx, database, key, enterpriseDev, licenseInstanceID)
		if loadErr != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "license: trial check",
				slog.String("error", loadErr.Error()))
		}
		return l
	}
	lic := loadLicense(licenseKey)

	// If DB-cached key failed (e.g. corrupted), try config key as fallback.
	if lic.Edition() != license.EditionEnterprise && configKey != "" && configKey != licenseKey {
		lic = loadLicense(configKey)
		if lic.Edition() == license.EditionEnterprise {
			licenseKey = configKey
		}
	}

	if !enterpriseDev && licenseKey == cachedKey {
		warnUnusedConfiguredKey(ctx, log, lic, configKey, licenseInstanceID)
	}

	licHolder := license.NewHolder(lic)
	// A trial that ran out while VoidLLM was stopped was seen by no expiry
	// check, so it is recorded from the key that is still there.
	for _, key := range []string{cachedKey, configKey} {
		if key == "" || enterpriseDev {
			continue
		}
		if err := licHolder.RecordLapsedTrial(ctx, database, key, licenseInstanceID); err != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "failed to persist ended trial",
				slog.String("error", err.Error()))
		}
	}
	licenseSource := "none"
	if cachedKey != "" && licenseKey == cachedKey {
		licenseSource = "database"
	} else if configKey != "" {
		licenseSource = "config"
	}
	log.LogAttrs(ctx, slog.LevelInfo, "license loaded",
		slog.String("edition", string(lic.Edition())),
		slog.Bool("valid", lic.Valid()),
		slog.String("source", licenseSource),
	)

	// Declare variables that the deferred cleanup needs to reference before
	// they are assigned by the steps below.
	var (
		encKey           []byte
		hmacSecret       []byte
		usageLogger      *usage.Logger
		auditLogger      *audit.Logger
		retentionCleaner *retention.Cleaner
		redisBudget      *ratelimit.RedisBudgetCounter
		redisConn        *voidredis.Client
		redisCancel      context.CancelFunc
		nerService       *ner.Service
	)

	// From this point on, any early return must clean up in reverse order.
	// The defer fires on every return; success=true suppresses it on the
	// happy path.
	success := false
	defer func() {
		if success {
			return
		}
		if retentionCleaner != nil {
			retentionCleaner.Stop()
		}
		if usageLogger != nil {
			usageLogger.Stop()
		}
		if auditLogger != nil {
			auditLogger.Stop()
		}
		if redisBudget != nil {
			stopRedisBudget(redisBudget)
		}
		if redisCancel != nil {
			redisCancel()
		}
		if redisConn != nil {
			redisConn.Close() //nolint:errcheck // best-effort on error path
		}
		if nerService != nil {
			stopPIINER(nerService, log)
		}
		crypto.ZeroKey(hmacSecret)
		crypto.ZeroKey(encKey)
		database.Close() //nolint:errcheck // best-effort on error path
	}()

	// Step 2: parse encryption key.
	encKey, err = crypto.ParseKey(cfg.Settings.EncryptionKey)
	if err != nil {
		return nil, fmt.Errorf("parse encryption key: %w", err)
	}

	// Step 3: sync YAML-configured models into the DB so they survive restarts
	// and can be discovered by the Admin API.
	if err := database.SyncYAMLModels(ctx, cfg.Models, encKey, log); err != nil {
		return nil, fmt.Errorf("sync YAML models: %w", err)
	}
	if err := database.SyncYAMLMCPServers(ctx, cfg.MCPServers, encKey); err != nil {
		return nil, fmt.Errorf("sync YAML MCP servers: %w", err)
	}
	builtinServer, err := database.EnsureBuiltinMCPServer(ctx)
	if err != nil {
		return nil, fmt.Errorf("ensure builtin MCP server: %w", err)
	}

	// Probe all active MCP servers to detect deprecated SSE transport.
	// Servers that only support SSE are auto-deactivated with a warning.
	if allServers, listErr := database.ListMCPServers(ctx); listErr == nil {
		for _, s := range allServers {
			if s.Source == "builtin" {
				continue // built-in server has no external URL to probe
			}
			var token string
			if s.AuthTokenEnc != nil && *s.AuthTokenEnc != "" {
				token, _ = crypto.DecryptString(*s.AuthTokenEnc, encKey, []byte("mcp_server:"+s.ID))
			}
			// For the startup SSE probe, OAuth is not needed — we pass nil for the
			// OAuth manager and config. The probe only detects deprecated SSE transport.
			transport := mcp.NewHTTPTransport(s.URL, s.AuthType, s.AuthHeader, token, 10*time.Second, mcpPolicy,
				"", nil, nil, mcp.ClientInfo{Name: "voidllm", Version: apihealth.Version}, mcp.ResolvePinnedVersion(s.ProtocolVersion), cfg.Settings.MCP.StreamIdleTimeout)
			_, probeErr := transport.ListTools(ctx)
			transport.Close()
			if errors.Is(probeErr, mcp.ErrSSENotSupported) {
				isActive := false
				database.UpdateMCPServer(ctx, s.ID, db.UpdateMCPServerParams{IsActive: &isActive}) //nolint:errcheck
				log.WarnContext(ctx, "MCP server uses deprecated SSE transport, deactivated",
					slog.String("alias", s.Alias),
					slog.String("url", sanitize.URL(s.URL)))
			}
		}
	}

	// Step 4a: build the in-memory registry from the YAML config.
	registry, err := proxy.NewRegistry(cfg.Models)
	if err != nil {
		return nil, fmt.Errorf("build model registry: %w", err)
	}
	// Fallback chains follow the license in force at the moment of each
	// fallback, so an ended or a newly activated license needs no reload.
	registry.SetFallbackGate(func() bool {
		return licHolder.Load().HasFeature(license.FeatureFallbackChains)
	})

	// loadModelsIntoRegistry makes the active models of the DB the content of
	// the registry. It is called at startup, after admin changes, on a
	// ChannelModels invalidation received via Redis pub/sub and periodically
	// (see Start). Only one load runs at a time, so two cannot finish in the
	// wrong order; waiting for the running one ends with loadCtx.
	modelLoad := make(chan struct{}, 1)
	loadModelsIntoRegistry := func(loadCtx context.Context) error {
		select {
		case modelLoad <- struct{}{}:
		case <-loadCtx.Done():
			return fmt.Errorf("wait for the running model load: %w", loadCtx.Err())
		}
		defer func() { <-modelLoad }()
		return proxy.LoadDBModels(loadCtx, database, encKey, registry, log)
	}

	// Step 4b: replace the YAML registry with the DB models. The YAML models
	// were synced into the DB above, so they are part of it.
	if err := loadModelsIntoRegistry(ctx); err != nil {
		return nil, fmt.Errorf("load models from database: %w", err)
	}
	registry.WarnWildcardNames(log)

	// Warn operators whose configured fallback targets are silently inactive:
	// without the license, or with fallback_max_depth at its default of 0.
	modelsWithFallback := 0
	for _, m := range registry.AllModels() {
		if m.FallbackModelName != "" {
			modelsWithFallback++
		}
	}
	if modelsWithFallback > 0 {
		if !lic.HasFeature(license.FeatureFallbackChains) {
			log.Warn("model fallback chains require an Enterprise license; the configured fallbacks are not used",
				slog.Int("models_with_fallback", modelsWithFallback))
		}
		if cfg.Settings.FallbackMaxDepth == 0 {
			log.Warn("fallback chains are configured on some models but settings.fallback_max_depth is 0 (disabled). Set fallback_max_depth to enable.",
				slog.Int("models_with_fallback", modelsWithFallback))
		}
	}

	// Step 5: derive HMAC secret from the encryption key using HKDF (RFC 5869).
	// Hash: SHA-256, IKM: encKey, salt: nil, info: "voidllm-hmac-key".
	hkdfReader := hkdf.New(sha256.New, encKey, nil, []byte("voidllm-hmac-key"))
	hmacSecret = make([]byte, 32)
	if _, err := io.ReadFull(hkdfReader, hmacSecret); err != nil {
		return nil, fmt.Errorf("derive HMAC secret: %w", err)
	}

	// Step 6: bootstrap auth (creates system admin if absent), then load all
	// active API keys into the in-memory cache for hot-path lookups.
	keyCache := cache.New[string, auth.KeyInfo]()

	bootstrapResult, err := auth.Bootstrap(ctx, database.SQL(), database.Dialect(), keyCache, cfg.Settings, hmacSecret, log)
	if err != nil {
		return nil, fmt.Errorf("bootstrap auth: %w", err)
	}

	keyReloader := auth.NewReloader(database, keyCache, log)
	if err := auth.LoadKeysIntoCache(ctx, database, keyCache, log); err != nil {
		return nil, fmt.Errorf("load keys into cache: %w", err)
	}
	log.LogAttrs(ctx, slog.LevelInfo, "key cache seeded", slog.Int("keys", keyCache.Len()))

	// Step 7: connect Redis (optional). The connection is made here, ahead
	// of the pub/sub subscriber in step 10, because the budget counter below
	// needs it.
	//
	// redisConn is the client whenever Redis is configured with a usable
	// URL. redisClient is the same client, but only when Redis answered at
	// startup: rate limiting, cache invalidation and the admin handlers use
	// it and run without Redis otherwise, as they always have. The budget
	// counter uses redisConn either way: with Redis down it starts degraded
	// and picks Redis up once it is reachable, instead of counting per
	// instance until the next restart.
	redisCtx, cancelRedis := context.WithCancel(context.Background())
	redisCancel = cancelRedis
	var redisClient *voidredis.Client

	var redisStatus string
	redisConn, redisClient, redisStatus = connectRedis(ctx, cfg.Redis, lic, log)

	// Budget counter, seeded from recent usage events: shared through Redis
	// when Redis is configured, otherwise in the memory of this instance.
	var budgetCounter ratelimit.BudgetCounter
	if redisConn != nil {
		redisBudget = ratelimit.NewRedisBudgetCounter(redisConn, (*dbUsageSeeder)(database), log, cfg.Settings.Usage.FlushInterval)
		if redisClient == nil {
			// Redis did not answer at startup, so the budget counter is its
			// only user. It can fall back to the database view at any time, and
			// does so as soon as the license no longer includes Redis.
			redisBudget.SetPermit(func() bool {
				return license.MultiInstanceEnabled(licHolder.Load())
			})
		}
		if err := redisBudget.Start(ctx); err != nil {
			redisBudget = nil
			redisCancel()
			return nil, fmt.Errorf("start budget counter: %w", err)
		}
		budgetCounter = redisBudget
		log.LogAttrs(ctx, slog.LevelInfo, "budgets: distributed (Redis)")
	} else {
		memBudget := ratelimit.NewMemoryBudgetCounter()
		if err := memBudget.Seed(ctx, (*dbUsageSeeder)(database)); err != nil {
			redisCancel()
			return nil, fmt.Errorf("seed budget counter: %w", err)
		}
		budgetCounter = memBudget
		log.LogAttrs(ctx, slog.LevelInfo, "budgets: in-memory (single instance)")
	}

	// Step 8: start usage logger (always) and audit logger (if enabled).
	usageLogger = usage.NewLogger(database, cfg.Settings.Usage, log, budgetCounter)
	usageLogger.Start()

	metrics.RegisterDBCollectors(database.SQL())
	metrics.RegisterUsageCollector(usageLogger)

	// A connected Redis, like audit logs, SSO and OTel, is only wired at
	// startup: a license that ends needs a restart to take it away. A Redis
	// that did not answer then is dropped at once (see step 7).
	startupGated := redisClient != nil
	if cfg.Settings.Audit.Enabled && lic.HasFeature(license.FeatureAuditLogs) {
		startupGated = true
		auditLogger = audit.NewLogger(database, cfg.Settings.Audit, log)
		auditLogger.Start()
		log.LogAttrs(ctx, slog.LevelInfo, "audit logging enabled")
	}

	retentionCleaner = retention.New(database, cfg.Settings.Retention, log)
	retentionCleaner.Start()

	// Step 9: load model access cache and alias cache from DB.
	accessCache := proxy.NewModelAccessCache()
	accessCache.SetPatternResolver(registry.IsPatternEntry)
	orgA, teamA, keyA, err := database.LoadAllModelAccess(ctx)
	if err != nil {
		redisCancel()
		return nil, fmt.Errorf("load model access cache: %w", err)
	}
	accessCache.Load(orgA, teamA, keyA)

	// PII policies: a failed load stops startup, because running without a
	// stored policy would silently drop the protection an org turned on.
	piiPolicies := proxy.NewPIIPolicyCache(globalPIIPolicy(cfg.Settings.PII))
	piiPolicies.Log = log
	// Deleted policies of earlier versions still hold their term lists. A
	// failure leaves them for the next start.
	if err := database.EmptyDeletedPIIPolicies(ctx); err != nil {
		log.LogAttrs(ctx, slog.LevelWarn, "remove content of deleted pii policies", slog.String("error", err.Error()))
	}
	if err := piiPolicies.Reload(ctx, func(ctx context.Context) (piipolicy.Snapshot, error) {
		return database.LoadPIIPolicySnapshot(ctx, encKey)
	}); err != nil {
		redisCancel()
		return nil, fmt.Errorf("load pii policies: %w", err)
	}

	aliasCache := proxy.NewAliasCache()
	orgAliases, teamAliases, err := database.LoadAllModelAliases(ctx)
	if err != nil {
		log.Error("load model aliases", slog.String("error", err.Error()))
	} else {
		aliasCache.Load(orgAliases, teamAliases)
	}

	mcpServerCache := proxy.NewMCPServerCache()
	if mcpServers, mcpServersErr := database.LoadAllActiveMCPServers(ctx); mcpServersErr == nil {
		mcpServerCache.LoadAll(mcpServers)
	} else {
		log.Error("load mcp server cache", slog.String("error", mcpServersErr.Error()))
	}

	mcpAccessCache := proxy.NewMCPAccessCache()
	if mcpOrgA, mcpTeamA, mcpKeyA, mcpAccessErr := database.LoadAllMCPAccess(ctx); mcpAccessErr == nil {
		mcpAccessCache.Load(mcpOrgA, mcpTeamA, mcpKeyA)
	} else {
		log.Error("load mcp access cache", slog.String("error", mcpAccessErr.Error()))
	}

	// Every key reload first refreshes both allowlist caches, after the key
	// snapshot is read and before it is installed. A key and its allowlist rows
	// are written in one transaction, so no key can enter the key cache ahead
	// of its allowlists, on a peer or after a periodic reload (a missing
	// key-level allowlist means unrestricted).
	keyReloader.SetBeforeCommit(func(ctx context.Context) error {
		mOrg, mTeam, mKey, err := database.LoadAllModelAccess(ctx)
		if err != nil {
			return fmt.Errorf("reload model access: %w", err)
		}
		sOrg, sTeam, sKey, err := database.LoadAllMCPAccess(ctx)
		if err != nil {
			return fmt.Errorf("reload mcp access: %w", err)
		}
		accessCache.Load(mOrg, mTeam, mKey)
		mcpAccessCache.Load(sOrg, sTeam, sKey)
		return nil
	})

	mcpTransportCache := proxy.NewMCPTransportCache(encKey, mcpPolicy, cfg.Settings.MCP.CallTimeout, cfg.Settings.MCP.StreamIdleTimeout, log)
	if mcpServersForTransport, mcpTransportErr := database.LoadAllActiveMCPServers(ctx); mcpTransportErr == nil {
		mcpTransportCache.LoadAll(mcpServersForTransport)
	} else {
		log.Error("load mcp transport cache", slog.String("error", mcpTransportErr.Error()))
	}

	// mcpSessionRegistry is constructed once here and held on adminHandler
	// (see admin.Handler.MCPSessionRegistry's doc) so it outlives every
	// individual *mcp.HTTPTransport — including the ad-hoc ones
	// HandleMCPProxy builds on a transport-cache miss — for the lifetime of
	// this process. It needs no seeding call here: Record still creates an
	// entry for any server ID it has never seen (see SessionRegistry's own
	// doc, docs/mcp-v2.md review round Fund 5) — Reconcile's role is only to
	// tombstone a server that has since left the active set, closing the
	// late-Record-after-removal race, not to gate creation for one that
	// simply has not been reconciled yet.
	mcpSessionRegistry := mcp.NewSessionRegistry()

	licenseChanged := make(chan struct{}, 1)

	// Step 10: subscribe to Redis cache invalidations (when Redis is
	// connected, see step 7).
	if redisClient != nil {
		// Start the pub/sub subscriber goroutine. It blocks until redisCtx
		// is canceled (on shutdown) and handles cache invalidation messages
		// published by other VoidLLM instances.
		go redisClient.SubscribeInvalidations(redisCtx, log, func(channel, payload string) {
			switch channel {
			case voidredis.ChannelKeys:
				// "reload", "org:<id>" and "team:<id>" reload the key cache
				// (limits are cached inside KeyInfo); anything else is a key
				// hash and evicts exactly that entry.
				auth.HandleKeyInvalidation(payload, keyReloader, keyCache)
				log.LogAttrs(context.Background(), slog.LevelDebug, "redis: key cache invalidated")
			case voidredis.ChannelModels:
				// Reload all active models into the registry from the DB.
				loadCtx, loadCancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer loadCancel()
				if loadErr := loadModelsIntoRegistry(loadCtx); loadErr != nil {
					log.LogAttrs(context.Background(), slog.LevelError,
						"redis: reload model registry failed",
						slog.String("error", loadErr.Error()),
					)
					return
				}
				log.LogAttrs(context.Background(), slog.LevelDebug, "redis: model registry reloaded")
			case voidredis.ChannelAccess:
				// Reload full model access cache from the database.
				orgA, teamA, keyA, loadErr := database.LoadAllModelAccess(context.Background())
				if loadErr != nil {
					log.LogAttrs(context.Background(), slog.LevelError,
						"redis: reload access cache failed",
						slog.String("error", loadErr.Error()),
					)
					return
				}
				accessCache.Load(orgA, teamA, keyA)
				log.LogAttrs(context.Background(), slog.LevelDebug, "redis: access cache reloaded")
			case voidredis.ChannelAliases:
				// Reload full alias cache from the database.
				orgAl, teamAl, loadErr := database.LoadAllModelAliases(context.Background())
				if loadErr != nil {
					log.LogAttrs(context.Background(), slog.LevelError,
						"redis: reload alias cache failed",
						slog.String("error", loadErr.Error()),
					)
					return
				}
				aliasCache.Load(orgAl, teamAl)
				log.LogAttrs(context.Background(), slog.LevelDebug, "redis: alias cache reloaded")
			case voidredis.ChannelLicense:
				// The license sync reads the database; a pending signal
				// already covers this message.
				select {
				case licenseChanged <- struct{}{}:
				default:
				}
			case voidredis.ChannelPII:
				// Reload the PII policy cache from the database.
				loadErr := piiPolicies.Reload(context.Background(), func(ctx context.Context) (piipolicy.Snapshot, error) {
					return database.LoadPIIPolicySnapshot(ctx, encKey)
				})
				if loadErr != nil {
					log.LogAttrs(context.Background(), slog.LevelError,
						"redis: reload pii policy cache failed",
						slog.String("error", loadErr.Error()),
					)
					return
				}
				log.LogAttrs(context.Background(), slog.LevelDebug, "redis: pii policy cache reloaded")
			}
		})
	}

	// Select rate limiter implementation: distributed (Redis) when available,
	// in-memory otherwise. This must run after the Redis connection attempt so
	// that redisClient is non-nil only when the connection succeeded.
	// The same implementation counts tokens per minute: it checks them before
	// a request and receives them from the usage logger afterwards.
	var rateLimiter ratelimit.Checker
	var tokenRateChecker ratelimit.TokenRateChecker
	var tokenRateRecorder ratelimit.TokenRateRecorder
	if redisClient != nil {
		redisChecker := ratelimit.NewRedisChecker(redisClient, log)
		rateLimiter, tokenRateChecker, tokenRateRecorder = redisChecker, redisChecker, redisChecker
		log.LogAttrs(ctx, slog.LevelInfo, "rate limiting: distributed (Redis)")
	} else {
		memLimiter := ratelimit.NewRateLimiter()
		rateLimiter, tokenRateChecker, tokenRateRecorder = memLimiter, memLimiter, memLimiter
		log.LogAttrs(ctx, slog.LevelInfo, "rate limiting: in-memory (single instance)")
	}
	usageLogger.SetTokenRateRecorder(tokenRateRecorder)

	// Step 11: create shutdown state, proxy handler, admin handler.
	shutdownState := shutdown.New()

	var cbRegistry *circuitbreaker.Registry
	if cfg.Settings.CircuitBreaker.Enabled {
		cbRegistry = circuitbreaker.NewRegistry(circuitbreaker.Config{
			Enabled:     true,
			Threshold:   cfg.Settings.CircuitBreaker.Threshold,
			Timeout:     cfg.Settings.CircuitBreaker.Timeout,
			HalfOpenMax: cfg.Settings.CircuitBreaker.HalfOpenMax,
		})
		log.LogAttrs(ctx, slog.LevelInfo, "circuit breaker enabled",
			slog.Int("threshold", cfg.Settings.CircuitBreaker.Threshold),
			slog.Duration("timeout", cfg.Settings.CircuitBreaker.Timeout),
		)
	}

	// cdRegistry tracks deployments that returned HTTP 429 so the router can
	// deprioritize them for a short window. Unlike cbRegistry it has no
	// enable/disable setting — it is always created; a 429 must never be
	// treated as a circuit-breaker failure regardless of whether circuit
	// breaking itself is enabled.
	cdRegistry := cooldown.NewRegistry()

	// OTel tracing: initialise only when the feature is licensed and enabled.
	var otelShutdownFn func(context.Context) error
	var tracer trace.Tracer
	if cfg.Settings.OTel.Enabled && lic.HasFeature(license.FeatureOTelTracing) {
		startupGated = true
		var setupErr error
		otelShutdownFn, setupErr = voidotel.Setup(ctx,
			cfg.Settings.OTel.Endpoint,
			cfg.Settings.OTel.Insecure,
			*cfg.Settings.OTel.SampleRate,
			"voidllm", apihealth.Version,
		)
		if setupErr != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "otel setup failed, tracing disabled",
				slog.String("error", setupErr.Error()),
			)
		} else {
			tracer = otelapi.Tracer("voidllm.proxy")
			log.LogAttrs(ctx, slog.LevelInfo, "opentelemetry tracing enabled",
				slog.String("endpoint", cfg.Settings.OTel.Endpoint),
				slog.Float64("sample_rate", *cfg.Settings.OTel.SampleRate),
			)
		}
	}

	// SSO/OIDC: initialise only when the feature is licensed and enabled.
	var ssoProvider *sso.Provider
	if cfg.Settings.SSO.Enabled && lic.HasFeature(license.FeatureSSOOIDC) {
		startupGated = true
		var ssoErr error
		ssoProvider, ssoErr = sso.NewProvider(ctx, cfg.Settings.SSO)
		if ssoErr != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "SSO/OIDC setup failed, SSO disabled",
				slog.String("error", ssoErr.Error()),
			)
		} else {
			log.LogAttrs(ctx, slog.LevelInfo, "SSO/OIDC enabled",
				slog.String("issuer", cfg.Settings.SSO.Issuer),
			)
		}
	}

	// One SigV4 signer shared by the proxy, health checker and admin API. It
	// makes no network calls until the first bedrock IAM request.
	awsSigner := awsauth.NewSigner()

	// Build the health checker when at least one probe level is enabled.
	var healthChecker *health.Checker
	hcCfg := cfg.Settings.HealthCheck
	if hcCfg.Health.Enabled || hcCfg.Models.Enabled || hcCfg.Functional.Enabled {
		healthChecker = health.NewChecker(registry, hcCfg, log)
		healthChecker.SetSigner(awsSigner)
	}
	if hcCfg.Functional.Enabled {
		log.LogAttrs(ctx, slog.LevelWarn,
			"functional health probe enabled — sends billable requests to upstream providers",
			slog.Duration("interval", hcCfg.Functional.Interval),
		)
	}

	// Pattern entries are listed by what their provider reports for the
	// configured credentials; the lists are fetched in the background.
	upstreamModels := upstreammodels.New(registry, upstreammodels.DefaultInterval, log)
	registry.SetUpstreamModels(upstreamModels)

	// Create the deployment router for load balancing. healthChecker and
	// cbRegistry are optional and may be nil when the corresponding feature is
	// disabled; cdRegistry is always non-nil (see above).
	modelRouter := router.NewRouter(healthChecker, cbRegistry, cdRegistry)

	pricingManager, err := pricing.NewManager(pricing.Options{
		Enabled:   cfg.Settings.Pricing.CatalogRefresh,
		Store:     database,
		UserAgent: "VoidLLM",
		Log:       log,
	})
	if err != nil {
		return nil, fmt.Errorf("init pricing catalog: %w", err)
	}

	proxyHandler := proxy.NewProxyHandler(registry, log)
	proxyHandler.AWSSigner = awsSigner
	proxyHandler.AccessCache = accessCache
	proxyHandler.AliasCache = aliasCache
	proxyHandler.CircuitBreakers = cbRegistry
	proxyHandler.Cooldowns = cdRegistry
	proxyHandler.Router = modelRouter
	proxyHandler.UsageLogger = usageLogger
	proxyHandler.RateLimiter = rateLimiter
	proxyHandler.TokenRate = tokenRateChecker
	proxyHandler.BudgetCounter = budgetCounter
	proxyHandler.License = licHolder
	proxyHandler.PriceCatalog = pricingManager
	proxyHandler.ShutdownState = shutdownState
	proxyHandler.Tracer = tracer
	proxyHandler.MaxRequestBody = cfg.Server.Proxy.MaxRequestBody
	proxyHandler.MaxResponseBody = cfg.Server.Proxy.MaxResponseBody
	proxyHandler.MaxStreamDuration = cfg.Server.Proxy.MaxStreamDuration
	proxyHandler.FallbackMaxDepth = cfg.Settings.FallbackMaxDepth

	// The engine exists whether or not PII is enabled globally, so an org or
	// team policy can turn it on. Which requests are anonymized is decided per
	// request from the effective policy of the key's org and team; with
	// nothing configured and no policy stored, none are.
	piiEngine, piiErr := buildPIIEngine(encKey, cfg.Settings.PII, log)
	if piiErr != nil {
		redisCancel()
		return nil, fmt.Errorf("pii engine: %w", piiErr)
	}
	// The model based detection starts only with the global feature: a policy
	// cannot start the helper. Policies reach it only when it runs.
	if cfg.Settings.PII.IsEnabled() && cfg.Settings.PII.NER.Enabled {
		var (
			svc    *ner.Service
			nerErr error
		)
		if cfg.Settings.PII.NER.Managed() {
			svc, nerErr = startPIINER(ctx, encKey, cfg.Settings.PII, cfg.Database, piiEngine, log)
		} else {
			// The instance id only tells the service which installation asks;
			// detection works without it.
			instanceID, idErr := license.GetOrCreateInstanceID(ctx, database)
			if idErr != nil {
				log.LogAttrs(ctx, slog.LevelWarn, "pii ner: instance id unavailable",
					slog.String("error", idErr.Error()))
				instanceID = ""
			}
			svc, nerErr = startRemotePIINER(ctx, encKey, cfg.Settings.PII, licHolder, instanceID, piiEngine, log)
		}
		if nerErr != nil {
			redisCancel()
			return nil, fmt.Errorf("pii ner: %w", nerErr)
		}
		nerService = svc
	}
	proxyHandler.PIIEngine = piiEngine
	proxyHandler.PIIPolicies = piiPolicies
	proxyHandler.PIISystemHint = cfg.Settings.PII.SystemHintEnabled()

	loginThrottle := auth.NewLoginThrottle()

	startupConfigured := license.StartupConfig{
		Audit: cfg.Settings.Audit.Enabled,
		OTel:  cfg.Settings.OTel.Enabled,
		SSO:   cfg.Settings.SSO.Enabled,
	}

	adminHandler := &admin.Handler{
		AWSSigner:          awsSigner,
		DB:                 database,
		HMACSecret:         hmacSecret,
		EncryptionKey:      encKey,
		KeyCache:           keyCache,
		KeyReloader:        keyReloader,
		Registry:           registry,
		ConfigFileModels:   modelNames(cfg.Models),
		AccessCache:        accessCache,
		AliasCache:         aliasCache,
		PIIPolicies:        piiPolicies,
		PIIReportSource:    proxyHandler,
		PIINameModel:       piiNameModel(cfg.Settings.PII),
		UsageRetention:     cfg.Settings.Retention.UsageEvents,
		MCPServerCache:     mcpServerCache,
		MCPAccessCache:     mcpAccessCache,
		MCPTransportCache:  mcpTransportCache,
		MCPSessionRegistry: mcpSessionRegistry,
		Redis:              redisClient,
		AuditLogger:        auditLogger,
		SkippedAtStartup:   license.SkippedAtStartup(startupConfigured, lic),
		StartupConfigured:  startupConfigured,
		OTelActive:         tracer != nil,
		PIIEnabled:         cfg.Settings.PII.IsEnabled(),
		License:            licHolder,
		LicenseExpiry:      license.NewExpiryState(startupGated),
		RedisStatus:        redisStatus,
		Log:                log,
		SSOProvider:        ssoProvider,
		SSOConfig:          cfg.Settings.SSO,
		LoginThrottle:      loginThrottle,
	}
	// Per-user OAuth sign-in for MCP servers with auth type oauth_user. The
	// service talks to authorization servers through an SSRF-safe client and
	// reports connect, disconnect and refresh failure to the audit log with
	// identifiers only. The tool cache of such servers is per user and is
	// never persisted.
	oauthUserService := userauth.NewService(userauth.Config{
		DB:                database,
		EncryptionKey:     encKey,
		HTTPClient:        &http.Client{Timeout: 30 * time.Second, Transport: mcp.NewSSRFSafeTransport(mcpPolicy)},
		PublicURL:         cfg.Server.PublicURL,
		ClientMetadataURL: cfg.Server.OAuthClientMetadataURL,
		Servers:           mcpServerCache,
		Log:               log.With(slog.String("component", "mcp_oauth")),
		OnEvent:           mcpOAuthAuditSink(auditLogger),
	})
	adminHandler.OAuthUser = oauthUserService
	if nerService != nil {
		adminHandler.PIINER = nerService
		adminHandler.PIINERMode = cfg.Settings.PII.NER.Mode
	}
	oauthCallbackThrottle := auth.NewLoginThrottle()
	adminHandler.OAuthCallbackThrottle = oauthCallbackThrottle
	adminHandler.UserTools = mcp.NewUserToolCache(adminHandler.MakeUserToolFetcher(), cfg.Settings.MCP.EffectiveToolCacheTTL(), 0)

	// Wire the in-process reload callback so SetLicense can re-gate the
	// model registry immediately after storing a new license, even on
	// deployments that have no Redis (the default single-instance setup).
	adminHandler.ReloadModels = loadModelsIntoRegistry
	// Only assign the health checker when it was actually created — a typed nil
	// (*health.Checker)(nil) satisfies the interface but is NOT == nil when
	// checked as ModelHealthProvider, causing nil-pointer panics.
	if healthChecker != nil {
		adminHandler.HealthChecker = healthChecker
	}

	// builtinMCPServer is set after RegisterVoidLLMTools below; the ToolFetcher
	// closure captures this variable so the assignment is visible at call time.
	// toolStore is also hoisted so the built-in tools can be persisted after
	// RegisterVoidLLMTools populates the server.
	var builtinMCPServer *mcp.Server
	var toolStore mcp.ToolStore
	// mcpListenManager holds one subscriptions/listen stream per modern-era
	// external MCP server, eagerly refreshing adminHandler.ToolCache's cached
	// listing on a tools-changed notification (or a reconnect that could
	// have missed one). Only built when Code Mode's ToolCache is enabled —
	// see the assignment inside the Code Mode block below and
	// reconcileMCPListenTargets' own doc.
	var mcpListenManager *mcp.ListenManager

	// Code Mode: create the runtime pool, executor, and tool cache when enabled.
	// These are assigned to the handler before RegisterVoidLLMTools is called so
	// that the deps closures below can close over the handler and its fields.
	if cfg.Settings.MCP.CodeMode.IsEnabled() {
		codePool, poolErr := mcp.NewRuntimePool(
			cfg.Settings.MCP.CodeMode.PoolSize,
			cfg.Settings.MCP.CodeMode.MemoryLimitMB,
			cfg.Settings.MCP.CodeMode.Timeout,
		)
		if poolErr != nil {
			redisCancel()
			return nil, fmt.Errorf("create code mode pool: %w", poolErr)
		}
		adminHandler.CodePool = codePool
		adminHandler.CodeExecutor = mcp.NewExecutor(codePool)
		toolStore = &dbToolStore{db: database}
		httpFetcher := adminHandler.MakeToolFetcher()
		builtinServerID := builtinServer.ID
		adminHandler.ToolCache = mcp.NewPersistentToolCache(func(fetchCtx context.Context, serverID string) (*mcp.ToolListing, error) {
			if serverID == builtinServerID && builtinMCPServer != nil {
				// The built-in server's schemas are all built via
				// mcp.ObjectSchema (internal/mcp/voidllm.go's tool
				// registrations), which has no way to emit "x-mcp-header" —
				// so HeaderParams is correctly nil here, with nothing to
				// filter.
				return &mcp.ToolListing{Tools: builtinMCPServer.Tools()}, nil
			}
			return httpFetcher(fetchCtx, serverID)
		}, cfg.Settings.MCP.EffectiveToolCacheTTL(), toolStore)
		if loadErr := adminHandler.ToolCache.LoadFromStore(ctx); loadErr != nil {
			log.WarnContext(ctx, "failed to load cached tools from DB", slog.String("error", loadErr.Error()))
		}

		// One subscriptions/listen stream per modern-era external server,
		// eagerly refreshing this exact ToolCache instance's cached listing
		// for a server whenever the upstream reports its tools changed.
		// Deliberately RefreshServer, not Invalidate: toolsListHook
		// (code_mode.go) reads ToolCache.GetAllTools, a pure snapshot that
		// never triggers a fetch of its own, so a plain Invalidate here would
		// leave the server missing from every tools/list response — not
		// merely stale — until some UNRELATED caller (a CallTool, a
		// SearchMCPTools) happened to call GetTools for it first. RefreshServer
		// keeps the previous (soon to be stale, but present) entry visible for
		// the duration of the fetch, and — via ToolCache.SetOnChange, wired
		// below — notifies Code Mode subscribers only once the refreshed
		// listing has actually been published, never before. ctx here is the
		// bounded, listener-lifecycle-scoped one ListenManager itself
		// constructs (see ListenManager.spawnToolsChangedRefresh's own doc),
		// not this function's own ctx. On failure the previous entry is left
		// untouched (see RefreshServer's own doc) — logged at warn with only
		// the server ID, never the fetch error's own text, matching this
		// package's zero-knowledge-logging discipline (runListener's own doc
		// applies the identical rule to its own transport-error logging).
		// Reconcile is called below, from Start, from the periodic MCP cache
		// reconcile tick, and from admin.Handler.AfterMCPCacheRefresh — see
		// reconcileMCPListenTargets.
		toolCacheForListen := adminHandler.ToolCache
		mcpListenManager = mcp.NewListenManager(func(refreshCtx context.Context, serverID string) {
			if refreshErr := toolCacheForListen.RefreshServer(refreshCtx, serverID); refreshErr != nil {
				log.LogAttrs(refreshCtx, slog.LevelWarn,
					"mcp listen: tool cache refresh failed",
					slog.String("server_id", serverID))
			}
		})

		log.LogAttrs(ctx, slog.LevelInfo, "code mode enabled",
			slog.Int("pool_size", cfg.Settings.MCP.CodeMode.PoolSize),
			slog.Int("memory_limit_mb", cfg.Settings.MCP.CodeMode.MemoryLimitMB),
			slog.Duration("timeout", cfg.Settings.MCP.CodeMode.Timeout),
		)
	}

	// Wire the management MCP server with VoidLLM management tools. The server
	// is always created; the route is only registered when MCPServer is non-nil
	// (which it always is after this block). Tools that need DB access or RBAC
	// enforcement perform those checks inside the handler function.

	// Create Code Mode service — wires the three Code Mode VoidLLMDeps functions
	// and the OnToolsListHook as methods on a single struct so they share state
	// without ad-hoc closure captures.
	// The lifetime is unset when Code Mode is off and the key is absent; 0 means
	// stored output schemas do not expire by age.
	var schemaTTL time.Duration
	if ttl := cfg.Settings.MCP.CodeMode.SchemaTTL; ttl != nil {
		schemaTTL = *ttl
	}
	cmService := &codeModeService{
		schemaTTL:    schemaTTL,
		executor:     adminHandler.CodeExecutor,
		toolCache:    adminHandler.ToolCache,
		callMCPTool:  adminHandler.CallMCPTool,
		userTools:    adminHandler.UserTools,
		userSource:   oauthUserService,
		db:           database,
		log:          log,
		maxToolCalls: cfg.Settings.MCP.CodeMode.MaxToolCalls,
		serverCache:  mcpServerCache,
		codePool:     adminHandler.CodePool,
	}

	mcpServer := mcp.NewServer("voidllm", apihealth.Version)
	voidllmDeps := mcp.VoidLLMDeps{
		ListModels: func(ctx context.Context) ([]map[string]any, error) {
			infos := registry.ListInfo()
			result := make([]map[string]any, len(infos))
			for i, info := range infos {
				result[i] = map[string]any{
					"name":               info.Name,
					"provider":           info.Provider,
					"type":               info.Type,
					"aliases":            info.Aliases,
					"max_context_tokens": info.MaxContextTokens,
					"strategy":           info.Strategy,
					"deployment_count":   info.DeploymentCount,
				}
			}
			return result, nil
		},
		ListAvailableModels: func(ctx context.Context) ([]map[string]any, error) {
			// Same listing as /me/available-models, scoped via the KeyIdentity
			// carried in the MCP context.
			id := mcp.KeyIdentityFromCtx(ctx)
			models := proxy.ListAvailableModels(registry, accessCache, aliasCache, pricingManager.Catalog(), id.OrgID, id.TeamID, id.KeyID)
			result := make([]map[string]any, 0, len(models))
			for _, m := range models {
				entry := map[string]any{
					"name":    m.Name,
					"type":    m.Type,
					"pattern": m.Pattern,
				}
				if len(m.Examples) > 0 {
					entry["examples"] = m.Examples
				}
				result = append(result, entry)
			}
			return result, nil
		},
		GetAllHealth: func() []map[string]any {
			if healthChecker == nil {
				return nil
			}
			healths := healthChecker.GetAllHealth()
			result := make([]map[string]any, len(healths))
			for i, h := range healths {
				result[i] = map[string]any{
					"name":       h.ModelName,
					"status":     h.Status,
					"latency_ms": h.LatencyMs,
					"last_error": h.LastError,
				}
			}
			return result
		},
		GetHealth: func(key string) (map[string]any, bool) {
			if healthChecker == nil {
				return nil, false
			}
			h, ok := healthChecker.GetHealth(key)
			if !ok {
				return nil, false
			}
			return map[string]any{
				"name":          h.ModelName,
				"status":        h.Status,
				"latency_ms":    h.LatencyMs,
				"last_error":    h.LastError,
				"health_ok":     h.HealthOK,
				"models_ok":     h.ModelsOK,
				"functional_ok": h.FunctionalOK,
			}, true
		},
		GetUsage: func(ctx context.Context, from, to, groupBy, orgID, keyID string) (any, error) {
			return map[string]any{
				"message": "use the VoidLLM web UI or GET /api/v1/usage for detailed analytics",
			}, nil
		},
		ListKeys: func(ctx context.Context, orgID, role string) ([]map[string]any, error) {
			return listKeysForCaller(ctx, database, orgID, role, mcp.KeyIdentityFromCtx(ctx))
		},
		CreateKey: func(ctx context.Context, orgID, userID, name string, expiresIn time.Duration) (map[string]any, error) {
			if orgID == "" || userID == "" {
				return nil, errors.New("keys can only be created by user keys")
			}
			plaintextKey, err := keygen.Generate(keygen.KeyTypeUser)
			if err != nil {
				return nil, fmt.Errorf("generate key: %w", err)
			}
			keyHash := keygen.Hash(plaintextKey, hmacSecret)
			keyHint := keygen.Hint(plaintextKey)

			var expiresAt *string
			if expiresIn > 0 {
				t := db.FormatTimestamp(time.Now().Add(expiresIn))
				expiresAt = &t
			}

			// The new key is issued by the calling key and may be at most as
			// capable as it: it inherits the caller's team binding, limits and
			// allowlists and does not outlive it (a login session is exempt).
			issuerID := mcp.KeyIdentityFromCtx(ctx).KeyID
			if issuerID == "" {
				return nil, errors.New("keys can only be created by an authenticated key")
			}
			keyParams := db.CreateAPIKeyParams{
				KeyHash:   keyHash,
				KeyHint:   keyHint,
				KeyType:   keygen.KeyTypeUser,
				Name:      name,
				OrgID:     orgID,
				UserID:    &userID,
				ExpiresAt: expiresAt,
				CreatedBy: userID,
			}
			// System admins are exempt from issuer inheritance, like sessions.
			var apiKey *db.APIKey
			if auth.HasRole(mcp.KeyIdentityFromCtx(ctx).Role, auth.RoleSystemAdmin) {
				apiKey, err = database.CreateAPIKey(ctx, keyParams)
			} else {
				apiKey, err = database.CreateSelfIssuedKey(ctx, issuerID, keyParams)
			}
			if err != nil {
				return nil, fmt.Errorf("create api key: %w", err)
			}

			// The key carries copied allowlists: load them before the key can
			// authenticate. On failure the key is not cached (fail closed) and
			// the next periodic reload picks it up.
			accessReloaded := true
			if mOrg, mTeam, mKey, loadErr := database.LoadAllModelAccess(ctx); loadErr != nil {
				accessReloaded = false
				log.LogAttrs(ctx, slog.LevelError, "mcp create key: reload model access", slog.String("error", loadErr.Error()))
			} else {
				accessCache.Load(mOrg, mTeam, mKey)
			}
			if sOrg, sTeam, sKey, loadErr := database.LoadAllMCPAccess(ctx); loadErr != nil {
				accessReloaded = false
				log.LogAttrs(ctx, slog.LevelError, "mcp create key: reload mcp access", slog.String("error", loadErr.Error()))
			} else {
				mcpAccessCache.Load(sOrg, sTeam, sKey)
			}

			// Populate the cache from a fresh read of the key with its full
			// org, team, and per-user membership limits resolved via JOIN, so
			// the key is subject to its complete limit hierarchy immediately
			// instead of waiting for the next periodic cache reload. A lookup
			// or mapping failure is logged and the cache write is skipped
			// rather than failing the request — the key was already created,
			// and the next reload (at most 30s later) will pick it up.
			rec, loadErr := database.LoadActiveKey(ctx, apiKey.ID)
			if !accessReloaded {
				loadErr = errors.New("access caches not reloaded")
			}
			if loadErr != nil {
				log.LogAttrs(ctx, slog.LevelError, "mcp create key: load for cache",
					slog.String("error", loadErr.Error()),
				)
			} else if !auth.Cacheable(*rec) {
				log.LogAttrs(ctx, slog.LevelWarn, "mcp create key: skipping non-cacheable key",
					slog.String("key_id", rec.ID),
					slog.String("key_type", rec.KeyType),
				)
			} else {
				ki, ok := auth.KeyInfoFromRecord(*rec)
				if !ok {
					log.LogAttrs(ctx, slog.LevelWarn, "mcp create key: could not resolve a definite role, defaulting to member",
						slog.String("key_type", rec.KeyType),
						slog.String("key_id", rec.ID),
					)
				}
				keyCache.Set(rec.KeyHash, ki)
			}
			// Peers refresh their allowlist caches before installing the key
			// (auth.Reloader.SetBeforeCommit), so announcing it is safe.
			if redisClient != nil {
				go func() {
					pubCtx, pubCancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer pubCancel()
					if pubErr := redisClient.PublishInvalidation(pubCtx, voidredis.ChannelKeys, auth.KeyInvalidationReload); pubErr != nil {
						log.LogAttrs(pubCtx, slog.LevelError, "mcp create key: publish key cache invalidation",
							slog.String("error", pubErr.Error()),
						)
					}
				}()
			}

			return map[string]any{
				"id":         apiKey.ID,
				"key":        plaintextKey,
				"key_hint":   apiKey.KeyHint,
				"name":       apiKey.Name,
				"expires_at": db.CanonicalTimestampPtr(apiKey.ExpiresAt),
			}, nil
		},
		ListDeployments: func(ctx context.Context, modelID string) ([]map[string]any, error) {
			deps, err := database.ListDeployments(ctx, modelID)
			if err != nil {
				return nil, fmt.Errorf("list deployments: %w", err)
			}
			result := make([]map[string]any, len(deps))
			for i, d := range deps {
				result[i] = map[string]any{
					"id":        d.ID,
					"name":      d.Name,
					"provider":  d.Provider,
					"base_url":  d.BaseURL,
					"weight":    d.Weight,
					"priority":  d.Priority,
					"is_active": d.IsActive,
				}
			}
			return result, nil
		},
		ExecuteCode:              cmService.ExecuteCode,
		ListAccessibleMCPServers: cmService.ListAccessibleMCPServers,
		SearchMCPTools:           cmService.SearchMCPTools,
	}
	// A non-nil error here means one of VoidLLM's own built-in tool schemas
	// violates the x-mcp-header constraints RegisterTool enforces at
	// registration time (MCP 2026-07-28 §4.3; docs/mcp-v2.md review round,
	// Fund 6) — a VoidLLM programming error, not attacker input, that must
	// fail startup loudly rather than start serving with that tool silently
	// unregistered or registered without header/body validation.
	if regErr := mcp.RegisterVoidLLMTools(mcpServer, voidllmDeps); regErr != nil {
		redisCancel()
		return nil, fmt.Errorf("register voidllm mcp tools: %w", regErr)
	}
	// KeyValidator applies to the built-in management server's own
	// subscriptions/listen streams too — see the identical wiring, and
	// keyRevalidator's own doc, in the Code Mode block below.
	mcpServer.SetKeyValidator(keyRevalidator(keyCache))
	adminHandler.MCPServer = mcpServer

	// Expose the built-in server's tools through the ToolCache so Code Mode
	// callers can discover and invoke them without an HTTP round-trip.
	builtinMCPServer = mcpServer
	adminHandler.BuiltinTools = mcpServer.Tools
	if adminHandler.ToolCache != nil {
		builtinTools := mcpServer.Tools()
		adminHandler.ToolCache.SetTools(builtinServer.ID, builtinTools)
		if toolStore != nil {
			toolStore.Save(ctx, builtinServer.ID, builtinTools) //nolint:errcheck
		}
	}

	// Wire the Code Mode MCP server when Code Mode is enabled. It exposes only
	// the list_servers, search_tools, and execute_code tools and is served at
	// /api/v1/mcp (distinct from the management server at /api/v1/mcp/voidllm).
	if cfg.Settings.MCP.CodeMode.IsEnabled() {
		codeModeServer := mcp.NewServer("voidllm-code-mode", apihealth.Version)
		// See the identical RegisterVoidLLMTools check above for why a
		// non-nil error here is fatal to startup.
		if regErr := mcp.RegisterCodeModeTools(codeModeServer, mcp.VoidLLMDeps{
			ExecuteCode:              voidllmDeps.ExecuteCode,
			ListAccessibleMCPServers: voidllmDeps.ListAccessibleMCPServers,
			SearchMCPTools:           voidllmDeps.SearchMCPTools,
		}); regErr != nil {
			redisCancel()
			return nil, fmt.Errorf("register code mode mcp tools: %w", regErr)
		}

		// Inject TypeScript type declarations into the execute_code tool
		// description so LLMs can generate correct tool calls without calling
		// search_tools first. The hook runs on every tools/list request so the
		// declarations stay current as the ToolCache is populated lazily.
		codeModeServer.SetOnToolsList(cmService.toolsListHook())

		// subscriptions/listen support: the Code Mode server's own tools/list
		// content DOES change at runtime (an upstream MCP server's tools
		// change, or an admin mutates the blocklist/access allowlist — see
		// the three wiring points below), unlike the built-in management
		// server (mcpServer above), which is never given a
		// SetToolsListChangedSource(true) and so always acknowledges an
		// empty honored set.
		codeModeServer.SetToolsListChangedSource(true)

		// AccessChecker scopes every NotifyToolsListChanged delivery below to
		// only the subscribers whose own caller identity can currently see
		// the changed server — see codeModeAccessChecker's own doc for the
		// exact per-server-scope rules this mirrors from
		// codeModeService.accessibleServers.
		codeModeServer.SetAccessChecker(codeModeAccessChecker(mcpServerCache, mcpAccessCache))

		// KeyValidator ends a subscriptions/listen stream (and filters
		// delivery to it) the moment its own captured identity no longer
		// validates against the same in-memory key cache the auth middleware
		// itself uses — see keyRevalidator's own doc.
		codeModeServer.SetKeyValidator(keyRevalidator(keyCache))

		// Trigger 1: a server's cached tool listing changes structurally
		// (ToolCache.InvalidateWithStore, or a republish — via RefreshServer
		// or an ordinary cache-miss fetch — that differs from the previous
		// listing; see SetOnChange's own doc). This single hook covers both
		// an admin-triggered refresh/mutation AND an upstream's own
		// subscriptions/listen notification relayed through
		// mcpListenManager's onToolsChanged callback above (which calls
		// RefreshServer, publishing the new listing before this hook ever
		// fires — never Invalidate, which would only clear the entry and
		// leave nothing for toolsListHook's snapshot read to render), so
		// VoidLLM's own subscribers learn about an upstream's change, only
		// once the new listing is actually visible, without any additional
		// wiring.
		adminHandler.ToolCache.SetOnChange(func(serverID string) {
			codeModeServer.NotifyToolsListChanged(mcp.NotifyScope{ServerID: serverID})
		})

		// Trigger 1c: what one user sees on a per-user OAuth server changes
		// (their first listing, a changed listing, a disconnect). Scoped to
		// that user's own subscribers, never to the server's other users.
		adminHandler.UserTools.SetOnChange(func(serverID, userID string) {
			codeModeServer.NotifyToolsListChanged(mcp.NotifyScope{ServerID: serverID, UserID: userID})
		})

		// Trigger 1b: cmService writes data toolsListHook renders that
		// ToolCache itself never tracks — today, only a changed inferred
		// output schema (item 3, ExecuteCode's own OnToolResult callback in
		// code_mode.go). Wired identically to Trigger 1 above (the same
		// ServerID-scoped NotifyToolsListChanged call), just from a
		// different trigger source; cmService is constructed before
		// codeModeServer exists (see its own construction above), so this
		// field is set here rather than at construction time.
		cmService.notifyServerChanged = func(serverID string) {
			codeModeServer.NotifyToolsListChanged(mcp.NotifyScope{ServerID: serverID})
		}

		// Trigger 2: an org's MCP access allowlist changes (SetOrgMCPAccess,
		// SetTeamMCPAccess, SetKeyMCPAccess) — each scoped as precisely as
		// that mutation's own known blast radius (admin.MCPAccessRefreshScope's
		// own doc): SetKeyMCPAccess reaches only that key's own subscribers,
		// SetTeamMCPAccess only that team's, and SetOrgMCPAccess that whole
		// org's, since no single server ID applies to any of the three.
		adminHandler.AfterMCPAccessRefresh = func(scope admin.MCPAccessRefreshScope) {
			switch {
			case scope.KeyID != "":
				codeModeServer.NotifyToolsListChanged(mcp.NotifyScope{KeyID: scope.KeyID})
			case scope.TeamID != "":
				codeModeServer.NotifyToolsListChanged(mcp.NotifyScope{TeamID: scope.TeamID})
			case scope.OrgID != "":
				codeModeServer.NotifyToolsListChanged(mcp.NotifyScope{OrgID: scope.OrgID})
			}
		}

		// Trigger 3: a server's tool blocklist changes (AddMCPServerBlocklist,
		// RemoveMCPServerBlocklist) — scoped precisely to that server ID via
		// the same AccessChecker installed above.
		adminHandler.AfterMCPBlocklistChange = func(serverID string) {
			codeModeServer.NotifyToolsListChanged(mcp.NotifyScope{ServerID: serverID})
		}

		// Trigger 4: any mutation that creates, deletes, activates,
		// deactivates, or otherwise changes a server's own alias, scope, or
		// CodeModeEnabled (item 1) — notifying BOTH sides independently:
		// before (when non-nil) reaches whoever could see the server under
		// its PRE-mutation scope, via a snapshot (Trigger 1's own
		// AccessChecker resolves ServerID against the live cache, which may
		// no longer have an entry for a deleted/deactivated/rescoped server
		// at all by the time this fires — see mcp.NotifiedServerScope's own
		// doc); serverID (when non-empty) reaches whoever can see it NOW,
		// resolved against the live cache Handler.NotifyMCPServerScopeChange's
		// own doc guarantees is already refreshed by this point. Both fire on
		// every qualifying mutation — a rename or a CodeModeEnabled
		// false->true flip changes who is in each set, so neither call can be
		// skipped in favor of the other.
		adminHandler.NotifyMCPServerScopeChange = func(before *mcp.NotifiedServerScope, serverID string) {
			if before != nil {
				codeModeServer.NotifyToolsListChanged(mcp.NotifyScope{Server: before})
			}
			if serverID != "" {
				codeModeServer.NotifyToolsListChanged(mcp.NotifyScope{ServerID: serverID})
			}
		}

		adminHandler.CodeModeServer = codeModeServer
	}

	adminHandler.MCPCallTimeout = cfg.Settings.MCP.CallTimeout
	adminHandler.MCPStreamIdleTimeout = cfg.Settings.MCP.StreamIdleTimeout
	adminHandler.MCPStreamMaxBytes = cfg.Settings.MCP.EffectiveStreamMaxBytes()
	adminHandler.MCPAllowPrivateURLs = cfg.Settings.MCP.AllowPrivateURLs
	adminHandler.PrivateAllowlist = privateAllowlist
	adminHandler.MCPAllowedOrigins = cfg.Settings.MCP.AllowedOrigins
	adminHandler.FallbackMaxDepth = cfg.Settings.FallbackMaxDepth
	adminHandler.Pricing = pricingManager
	adminHandler.BudgetCounter = budgetCounter
	alertSender := alerts.NewSender(alertPolicy)
	adminHandler.AlertSender = alertSender
	adminHandler.AlertAllowPrivateDestinations = cfg.Settings.BudgetAlerts.AllowPrivateDestinations
	alertService := alerts.New(alerts.Config{
		Store:         database,
		Counter:       budgetCounter,
		License:       licHolder,
		EncryptionKey: encKey,
		Sender:        alertSender,
		Log:           log,

		AllowPrivateDestinations: cfg.Settings.BudgetAlerts.AllowPrivateDestinations,
	})

	mcpLogger := usage.NewMCPLogger(database, 1000, log)
	adminHandler.MCPLogger = mcpLogger

	// Build the MCP health checker when enabled. The servers callback reads
	// from the in-memory MCPServerCache so no DB I/O occurs during probe
	// cycles. transportFor resolves each target's persistent, already
	// auth-configured *mcp.HTTPTransport from the MCPTransportCache — the
	// same cache the proxy hot path uses — so the checker never builds its
	// own HTTP client or decrypts credentials itself (internal/health,
	// mcp_checker.go).
	var mcpHealthChecker *health.MCPHealthChecker
	if cfg.Settings.MCP.Health.Enabled != nil && *cfg.Settings.MCP.Health.Enabled {
		mcpHealthChecker = health.NewMCPHealthChecker(
			func() []health.MCPServerTarget {
				servers := mcpServerCache.List()
				targets := make([]health.MCPServerTarget, 0, len(servers))
				for _, s := range servers {
					if !s.IsActive {
						continue
					}
					targets = append(targets, health.MCPServerTarget{
						ID:     s.ID,
						Name:   s.Name,
						Alias:  s.Alias,
						Source: s.Source,

						Personal:    s.IsPersonal(),
						PerUserAuth: s.AuthType == mcp.AuthTypeOAuthUser,
					})
				}
				return targets
			},
			func(serverID string) (*mcp.HTTPTransport, bool) {
				rs, ok := mcpTransportCache.Get(serverID)
				if !ok || rs.Transport == nil {
					return nil, false
				}
				return rs.Transport, true
			},
			cfg.Settings.MCP.Health.Interval,
			log.With(slog.String("component", "mcp_health")),
		)
		adminHandler.MCPHealthChecker = mcpHealthChecker
	}

	success = true
	return &Application{
		processStart:          processStart,
		cfg:                   cfg,
		log:                   log,
		devMode:               devMode,
		licHolder:             licHolder,
		rawLicenseKey:         licenseKey,
		licenseChanged:        licenseChanged,
		bootstrapResult:       bootstrapResult,
		database:              database,
		encKey:                encKey,
		hmacSecret:            hmacSecret,
		registry:              registry,
		keyCache:              keyCache,
		keyReloader:           keyReloader,
		accessCache:           accessCache,
		piiPolicies:           piiPolicies,
		aliasCache:            aliasCache,
		mcpServerCache:        mcpServerCache,
		mcpAccessCache:        mcpAccessCache,
		mcpTransportCache:     mcpTransportCache,
		mcpListenManager:      mcpListenManager,
		rateLimiter:           rateLimiter,
		budgetCounter:         budgetCounter,
		redisBudget:           redisBudget,
		loginThrottle:         loginThrottle,
		oauthCallbackThrottle: oauthCallbackThrottle,
		usageLogger:           usageLogger,
		mcpLogger:             mcpLogger,
		auditLogger:           auditLogger,
		retentionCleaner:      retentionCleaner,
		pricingManager:        pricingManager,
		alertService:          alertService,
		healthChecker:         healthChecker,
		upstreamModels:        upstreamModels,
		mcpHealthChecker:      mcpHealthChecker,
		shutdownState:         shutdownState,
		proxyHandler:          proxyHandler,
		adminHandler:          adminHandler,
		redisClient:           redisClient,
		redisConn:             redisConn,
		redisCancel:           redisCancel,
		nerService:            nerService,
		otelShutdown:          otelShutdownFn,
	}, nil
}

// proxyEnvVars are the environment variables that select an outbound proxy.
var proxyEnvVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"}

// warnGuardedDestinationsDirect logs one warning when an outbound proxy is
// configured in the environment but MCP, alert and SSO destinations are not
// routed through it (settings.network.proxy_guarded_destinations is off).
func warnGuardedDestinationsDirect(log *slog.Logger, proxyGuarded bool) {
	if proxyGuarded {
		return
	}
	for _, name := range proxyEnvVars {
		if os.Getenv(name) != "" {
			log.LogAttrs(context.Background(), slog.LevelWarn,
				"outbound proxy is set; MCP, alert and SSO destinations connect directly (set settings.network.proxy_guarded_destinations to route them through the proxy)")
			return
		}
	}
}

// warnUnusedConfiguredKey logs that the configured license key is not used
// because the stored one, whose License is stored, wins. It does so only when
// both are valid paid keys of different licenses: a renewal keeps the license
// ID. No key is logged.
func warnUnusedConfiguredKey(ctx context.Context, log *slog.Logger, stored license.License, configKey, instanceID string) {
	if stored.Edition() != license.EditionEnterprise || license.IsTrial(stored) {
		return
	}
	configured, err := license.ValidateKeyForInstance(configKey, instanceID)
	if err != nil || license.IsTrial(configured) || license.LicenseID(configured) == license.LicenseID(stored) {
		return
	}
	log.LogAttrs(ctx, slog.LevelWarn, "license: the configured key is not used, the key stored in the database wins")
}

// reloadForLicense rebuilds the model registry after the license changed, so
// that features it gates follow.
func (a *Application) reloadForLicense(ctx context.Context) {
	if a.adminHandler.ReloadModels == nil {
		return
	}
	if err := a.adminHandler.ReloadModels(ctx); err != nil {
		a.log.LogAttrs(ctx, slog.LevelError, "license change: registry reload failed",
			slog.String("error", err.Error()))
	}
}

// ensureAfter returns a hook that runs reload and then ensure. ensure runs even
// if reload panics; the panic goes on to the caller.
func ensureAfter(reload func(context.Context), ensure func(context.Context)) func(context.Context) {
	return func(ctx context.Context) {
		defer ensure(ctx)
		reload(ctx)
	}
}

// licenseChangedHere applies a license change that started on this instance
// (renewal, expiry, end of a trial) and tells the other instances to sync.
func (a *Application) licenseChangedHere(ctx context.Context) {
	a.reloadForLicense(ctx)
	if a.redisClient == nil {
		return
	}
	if err := a.redisClient.PublishInvalidation(ctx, voidredis.ChannelLicense, "reload"); err != nil {
		a.log.LogAttrs(ctx, slog.LevelWarn, "publish license change failed",
			slog.String("error", err.Error()))
	}
}

// startUpdateChecker starts the background update checker when version is a
// real build (not "dev") and settings.update_check is not disabled. The checker
// fires after a 5-minute initial delay to keep startup fast. When the check is
// disabled no checker exists, so the update status endpoint reports the running
// version with needs_update false and no outbound request is ever made.
func (a *Application) startUpdateChecker(version string) {
	if version == "dev" {
		return
	}
	if !a.cfg.Settings.UpdateCheckEnabled() {
		a.log.LogAttrs(context.Background(), slog.LevelInfo, "update check disabled")
		return
	}
	updateChecker := update.NewChecker(version, a.database, a.log)
	a.stopFuncs = append(a.stopFuncs, updateChecker.Start())
	a.adminHandler.UpdateChecker = updateChecker
}

// Start launches background goroutines (cache refresh tickers, pprof if dev
// mode) and begins listening on the configured port(s). Start must be called
// exactly once after New returns successfully.
//
// Listener errors are handled asynchronously; the error return is reserved for
// future synchronous startup checks and currently always returns nil.
func (a *Application) Start() error {
	// Wire and seed the MCP subscriptions/listen manager before the proxy
	// begins accepting connections, so the first mutation-triggered
	// refreshMCPCaches call (which can only happen once a listener socket is
	// open) already finds AfterMCPCacheRefresh set. Reconcile's own Stop
	// registration is appended alongside every other stopFunc below so it
	// runs, in LIFO order, before a.mcpTransportCache.Close() — Reconcile's
	// own doc explains why a listener otherwise outlives any one
	// *HTTPTransport's lifetime.
	if a.mcpListenManager != nil {
		a.adminHandler.AfterMCPCacheRefresh = a.reconcileMCPListenTargets
		a.reconcileMCPListenTargets()
		a.stopFuncs = append(a.stopFuncs, a.mcpListenManager.Stop)
	}

	// Per-user MCP sign-in: purge expired authorization states and the tokens
	// of deleted servers and users.
	cleanupCtx, stopCleanup := context.WithCancel(context.Background())
	go a.adminHandler.OAuthUser.RunCleanup(cleanupCtx, 10*time.Minute)
	a.stopFuncs = append(a.stopFuncs, stopCleanup)

	// Cache refresh tickers. Stop functions are registered in LIFO order so
	// that the key refresh stops first on shutdown (matching startup order).
	a.stopFuncs = append(a.stopFuncs,
		auth.StartCacheRefresh(a.keyReloader, a.cfg.Cache.KeyTTL),
		startTicker(a.cfg.Cache.ModelTTL, func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := a.adminHandler.ReloadModels(ctx); err != nil {
				a.log.LogAttrs(context.Background(), slog.LevelError, "model registry refresh failed",
					slog.String("error", err.Error()),
				)
			}
		}),
		startTicker(a.cfg.Cache.ModelTTL, func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			orgA, teamA, keyA, err := a.database.LoadAllModelAccess(ctx)
			if err != nil {
				a.log.LogAttrs(context.Background(), slog.LevelError, "access cache refresh failed",
					slog.String("error", err.Error()),
				)
				return
			}
			a.accessCache.Load(orgA, teamA, keyA)
		}),
		startTicker(a.cfg.Cache.ModelTTL, func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			err := a.piiPolicies.Reload(ctx, func(ctx context.Context) (piipolicy.Snapshot, error) {
				return a.database.LoadPIIPolicySnapshot(ctx, a.encKey)
			})
			if err != nil {
				a.log.LogAttrs(context.Background(), slog.LevelError, "pii policy cache refresh failed",
					slog.String("error", err.Error()),
				)
			}
		}),
		startTicker(a.cfg.Cache.AliasTTL, func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			orgAliases, teamAliases, err := a.database.LoadAllModelAliases(ctx)
			if err != nil {
				a.log.LogAttrs(context.Background(), slog.LevelError, "alias cache refresh failed",
					slog.String("error", err.Error()),
				)
				return
			}
			a.aliasCache.Load(orgAliases, teamAliases)
		}),
		startTicker(5*time.Minute, func() {
			a.budgetCounter.EvictStale()
			a.evictStaleThrottles()
		}),
		startTicker(30*time.Second, func() {
			metrics.CacheSize.WithLabelValues("keys").Set(float64(a.keyCache.Len()))
			metrics.CacheSize.WithLabelValues("access").Set(float64(a.accessCache.Len()))
			metrics.CacheSize.WithLabelValues("aliases").Set(float64(a.aliasCache.Len()))
			metrics.CacheSize.WithLabelValues("mcp_servers").Set(float64(a.mcpServerCache.Len()))
			metrics.CacheSize.WithLabelValues("mcp_access").Set(float64(a.mcpAccessCache.Len()))
			metrics.CacheSize.WithLabelValues("mcp_transports").Set(float64(a.mcpTransportCache.Len()))
		}),
		startTicker(30*time.Second, func() {
			ctx1, cancel1 := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel1()
			// Reconcile here does not replace the mutation-triggered cleanup in
			// admin.Handler.refreshMCPCaches — it backstops it. If a refresh
			// after a mutation fails, or its context is cancelled, that
			// cleanup never runs; this periodic call catches up within one
			// tick. Only reconcile against a list that was actually loaded:
			// reconciling against an empty list on error would prune every
			// server the registry currently tracks.
			if servers, err := a.database.LoadAllActiveMCPServers(ctx1); err == nil {
				a.mcpServerCache.LoadAll(servers)
				a.mcpTransportCache.LoadAll(servers)
				if a.adminHandler != nil && a.adminHandler.MCPSessionRegistry != nil {
					activeIDs := make([]string, len(servers))
					for i := range servers {
						activeIDs[i] = servers[i].ID
					}
					a.adminHandler.MCPSessionRegistry.Reconcile(activeIDs)
				}
				a.reconcileMCPListenTargets()
			} else {
				a.log.LogAttrs(context.Background(), slog.LevelError, "mcp server cache refresh failed",
					slog.String("error", err.Error()),
				)
			}

			ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel2()
			if orgA, teamA, keyA, err := a.database.LoadAllMCPAccess(ctx2); err == nil {
				a.mcpAccessCache.Load(orgA, teamA, keyA)
			} else {
				a.log.LogAttrs(context.Background(), slog.LevelError, "mcp access cache refresh failed",
					slog.String("error", err.Error()),
				)
			}
		}),
	)

	// Budget alerts: workers deliver, the ticker evaluates thresholds. The
	// stop function is registered after the ticker so it runs first on
	// shutdown (LIFO); Tick is a no-op once the service is stopped.
	a.alertService.Start()
	a.stopFuncs = append(a.stopFuncs, startTicker(time.Minute, a.alertService.Tick))
	a.stopFuncs = append(a.stopFuncs, a.alertService.Stop)

	// The pricing manager loads its cache and refreshes in the background only
	// when settings.pricing.catalog_refresh is enabled.
	a.stopFuncs = append(a.stopFuncs, a.pricingManager.Start(context.Background()))

	// Register retention cleaner stop so it is halted during graceful shutdown.
	// LIFO ordering ensures retention stops before the usage and audit loggers.
	a.stopFuncs = append(a.stopFuncs, a.retentionCleaner.Stop)

	// The in-memory rate limiter accumulates counter entries that must be
	// periodically evicted to reclaim memory. The Redis-backed checker uses
	// TTL-keyed counters that self-expire, so no eviction goroutine is needed.
	if memRL, ok := a.rateLimiter.(*ratelimit.RateLimiter); ok {
		a.stopFuncs = append(a.stopFuncs, startTicker(5*time.Minute, memRL.EvictStale))
	}

	// One-time rebuild of usage_hourly from usage_events, in the background.
	a.stopFuncs = append(a.stopFuncs, startUsageHourlyBackfill(a.database, a.log, a.processStart))

	// Fetch the upstream model lists of pattern entries.
	a.stopFuncs = append(a.stopFuncs, a.upstreamModels.Start())

	// Start upstream model health monitoring when at least one probe is enabled.
	if a.healthChecker != nil {
		a.stopFuncs = append(a.stopFuncs, a.healthChecker.Start())
	}

	// Start MCP server health monitoring when enabled.
	if a.mcpHealthChecker != nil {
		a.stopFuncs = append(a.stopFuncs, a.mcpHealthChecker.Start())
	}

	// Register Code Mode pool cleanup. Close must be called after all in-flight
	// executions complete; the LIFO stop order ensures this runs before the
	// admin server is stopped.
	if a.adminHandler.CodePool != nil {
		a.stopFuncs = append(a.stopFuncs, func() {
			a.adminHandler.CodePool.Close()
		})
	}

	// 24h background refresh of tool schemas from upstream MCP servers.
	if a.adminHandler.ToolCache != nil {
		a.stopFuncs = append(a.stopFuncs, startTicker(24*time.Hour, func() {
			refreshCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if err := a.adminHandler.ToolCache.RefreshAll(refreshCtx); err != nil {
				a.log.WarnContext(refreshCtx, "periodic tool cache refresh", slog.String("error", err.Error()))
			}
		}))
	}

	// Start the heartbeat if a license key was configured, even if it has
	// expired. An expired key falls back to community at startup, but the
	// heartbeat can recover by requesting a fresh JWT from the license server.
	// The manager is also handed to the admin API so a key activated at runtime
	// starts the heartbeat without a restart.
	if !a.devMode {
		instanceID, err := license.GetOrCreateInstanceID(context.Background(), a.database)
		if err != nil {
			a.log.Warn("failed to generate instance ID", slog.String("error", err.Error()))
			instanceID = ""
		}
		if instanceID != "" {
			a.log.Info("instance ID", slog.String("id", instanceID))
		}

		// Keys activated or renewed on another instance, and trials ended
		// there, reach this one through the database.
		syncCfg := license.SyncConfig{
			DB:            a.database,
			InstanceID:    instanceID,
			ConfiguredKey: a.cfg.Settings.License,
			Log:           a.log,
			State:         a.adminHandler.LicenseExpiry,
			Trigger:       a.licenseChanged,
			OnAdopt:       a.reloadForLicense,
			OnDowngrade:   a.reloadForLicense,
		}
		// The heartbeat syncs before each beat with this copy, which does not
		// start a heartbeat: it is running then.
		beatSync := syncCfg

		hb := license.NewHeartbeatManager(a.licHolder, license.HeartbeatConfig{
			ServerURL:  license.DefaultServerURL,
			Interval:   license.DefaultInterval,
			Log:        a.log,
			DB:         a.database,
			InstanceID: instanceID,
			Version:    apihealth.Version,
			State:      a.adminHandler.LicenseExpiry,
			Sync: func(ctx context.Context) {
				license.Sync(ctx, a.licHolder, beatSync)
			},
			OnDowngrade: a.licenseChangedHere,
			OnRenewed:   a.licenseChangedHere,
		})
		a.adminHandler.LicenseHeartbeat = hb
		a.stopFuncs = append(a.stopFuncs, hb.Stop)
		hb.Ensure(context.Background(), a.rawLicenseKey)

		// Registered after the heartbeat so it stops first and cannot start a
		// heartbeat again during shutdown.
		syncCfg.OnAdopt = ensureAfter(a.reloadForLicense, func(ctx context.Context) {
			hb.Ensure(ctx, a.licHolder.Key())
		})
		a.stopFuncs = append(a.stopFuncs, license.StartSync(a.licHolder, syncCfg))
	}

	// Hourly check that swaps an expired license to community so features do
	// not stay enabled until the next restart.
	a.stopFuncs = append(a.stopFuncs, license.StartExpiryWatcher(a.licHolder, license.ExpiryWatcherConfig{
		Log:       a.log,
		DB:        a.database,
		State:     a.adminHandler.LicenseExpiry,
		OnExpired: a.licenseChangedHere,
		OnAdopt:   a.licenseChangedHere,
	}))

	a.startUpdateChecker(apihealth.Version)

	// pprof profiling is enabled in dev mode. Handlers are registered on a
	// dedicated ServeMux so they are never reachable unless dev mode is
	// explicitly enabled. Always bound to localhost — never exposed externally.
	if a.devMode {
		pprofMux := http.NewServeMux()
		pprofMux.HandleFunc("/debug/pprof/", pprof.Index)
		pprofMux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		pprofMux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		pprofMux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		pprofMux.HandleFunc("/debug/pprof/trace", pprof.Trace)
		pprofServer := &http.Server{
			Addr:              "localhost:6060",
			Handler:           pprofMux,
			ReadHeaderTimeout: 10 * time.Second,
		}
		a.log.LogAttrs(context.Background(), slog.LevelInfo, "pprof enabled (dev mode)",
			slog.String("addr", "localhost:6060"),
		)
		go func() {
			if err := pprofServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				a.log.LogAttrs(context.Background(), slog.LevelError, "pprof server stopped",
					slog.String("error", err.Error()),
				)
			}
		}()
		a.stopFuncs = append(a.stopFuncs, func() {
			pprofServer.Close() //nolint:errcheck // best-effort on shutdown
		})
	}

	// Populate Swagger spec metadata. Host is intentionally empty so that the
	// Swagger UI uses the current origin — no hard-coded address required.
	docs.SwaggerInfo.Title = "VoidLLM API"
	docs.SwaggerInfo.Description = "Lightweight LLM proxy with org/team/user hierarchy"
	docs.SwaggerInfo.Version = "0.2.0"
	docs.SwaggerInfo.BasePath = "/api/v1"
	docs.SwaggerInfo.Host = ""
	docs.SwaggerInfo.Schemes = []string{"http", "https"}

	a.setupRoutes()
	a.startListening()
	return nil
}

// reconcileMCPListenTargets rebuilds the target list mcp.ListenManager.Reconcile
// needs from the currently cached active MCP servers and their resolved
// transports, and applies it. It is a no-op when Code Mode's ToolCache was
// never enabled (a.mcpListenManager is nil in that case — see New's own
// wiring in the Code Mode block).
//
// Called from three places: once, from Start, before the proxy begins
// accepting connections; from the existing periodic 30-second MCP cache
// reconcile tick (Start), which backstops a missed or failed mutation-driven
// refresh exactly as it already does for MCPServerCache/MCPTransportCache/
// MCPSessionRegistry; and from admin.Handler.AfterMCPCacheRefresh, so a
// newly registered, updated, or deactivated server's listener starts or
// stops promptly after the mutation that caused it, rather than waiting up
// to 30s for the next tick.
//
// The built-in server (no URL, hence no *mcp.HTTPTransport in
// mcpTransportCache) is skipped automatically: MCPTransportCache.Get simply
// never has an entry for it — see that cache's own LoadAll doc ("servers
// without a URL are skipped").
//
// A server whose mcp_servers.protocol_version column PINS it to a legacy
// revision (mcp.ResolvePinnedVersion resolves to a non-empty Version whose
// Era is mcp.EraLegacy) is also skipped: the legacy revisions have no
// subscriptions/listen method at all (docs/mcp-v2.md §3.4, §1a), and this is
// already known from the server's own configuration, with no need to probe
// it (mcp.HTTPTransport.Listen would otherwise reach exactly this same
// conclusion itself, but only after resolving the binding and, for a NEW
// transport, potentially triggering that same probe). A server pinned to a
// MODERN revision, or left unpinned ("auto" — mcp.ResolvePinnedVersion
// returns "" either way), still gets a listener: for the unpinned case,
// Listen itself resolves the era on first use and returns ErrListenUnsupported
// if that turns out to be legacy after all (see runListener's own
// reconnect-policy doc for how that outcome is handled).
func (a *Application) reconcileMCPListenTargets() {
	if a.mcpListenManager == nil {
		return
	}
	servers := a.mcpServerCache.List()
	targets := make([]mcp.ListenTarget, 0, len(servers))
	for _, s := range servers {
		if !s.IsActive {
			continue
		}
		if s.AuthType == mcp.AuthTypeOAuthUser {
			// Each user sees a different listing and holds a different token;
			// there is no server-wide credential to hold a stream open with.
			continue
		}
		if pinned := mcp.ResolvePinnedVersion(s.ProtocolVersion); pinned != "" && pinned.Era() == mcp.EraLegacy {
			continue
		}
		rs, ok := a.mcpTransportCache.Get(s.ID)
		if !ok || rs.Transport == nil {
			continue
		}
		targets = append(targets, mcp.ListenTarget{ServerID: s.ID, Transport: rs.Transport})
	}
	a.mcpListenManager.Reconcile(targets)
}

// mcpListenShutdownDrainTimeout bounds how long WaitForShutdown waits, in
// total across both built-in MCP servers combined, for every
// subscriptions/listen stream that was open at the moment CloseSubscriptions
// was called to actually finish (its own handler observing Done(), writing
// the graceful-end response, and returning) before continuing with the rest
// of the shutdown sequence regardless. A stream still open once this
// elapses is cut off uncleanly by the Fiber server(s)' own Shutdown a few
// steps later, exactly as it always was before CloseSubscriptions'
// WaitForSubscriptionsDrain existed — this bound only shortens how long a
// slow client can hold up the rest of shutdown, never how long a
// well-behaved one is given to finish.
const mcpListenShutdownDrainTimeout = 2 * time.Second

// WaitForShutdown blocks until SIGINT or SIGTERM is received, then performs a
// phased graceful shutdown:
//
//  1. Close MCP subscriptions/listen: new listen requests get 503 from this
//     point forward, and every already-open stream is signaled to end
//     gracefully — see mcpListenShutdownDrainTimeout's own doc.
//  2. Begin drain — signals load balancers via /readyz to stop sending traffic.
//  3. Wait for in-flight requests to finish (up to DrainTimeout).
//  4. Force-cancel any remaining requests if the timeout expires.
//  5. Stop the Fiber server(s).
//  6. LIFO cleanup: stop tickers, flush usage/audit loggers, close Redis, close DB.
//  7. Zero sensitive key material from memory.
//
// A second signal received while draining triggers an immediate os.Exit(1).
// ctx is reserved for future use and may be context.Background().
func (a *Application) WaitForShutdown(ctx context.Context) {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	sig := <-sigCh
	a.log.LogAttrs(ctx, slog.LevelInfo, "shutdown signal received, starting drain",
		slog.String("signal", sig.String()),
	)

	// A second signal bypasses the drain and exits immediately.
	go func() {
		sig := <-sigCh
		a.log.LogAttrs(ctx, slog.LevelWarn, "second signal received, forcing immediate exit (buffered usage events will be lost)",
			slog.String("signal", sig.String()),
		)
		os.Exit(1)
	}()

	// Phase 0: close every open MCP subscriptions/listen stream gracefully,
	// and refuse every new one from this point forward — done FIRST, before
	// the ordinary request drain below, so a long-lived stream (which the
	// ordinary in-flight request counter does not track the same way a
	// short-lived proxy/admin request is — see shutdownState's own doc) gets
	// the maximum possible time to observe Done() and write its own
	// graceful-end response before anything else in this sequence
	// (including DrainTimeout, which could otherwise elapse first and race
	// it) moves on. See mcp.Server.CloseSubscriptions' and
	// WaitForSubscriptionsDrain's own docs.
	mcpListenDeadline := time.Now().Add(mcpListenShutdownDrainTimeout)
	if a.adminHandler.MCPServer != nil {
		a.adminHandler.MCPServer.CloseSubscriptions()
	}
	if a.adminHandler.CodeModeServer != nil {
		a.adminHandler.CodeModeServer.CloseSubscriptions()
	}
	waitForMCPListenDrain(a.adminHandler.MCPServer, mcpListenDeadline)
	waitForMCPListenDrain(a.adminHandler.CodeModeServer, mcpListenDeadline)

	// Phase 1: Begin drain — /readyz returns 503 from this point forward so
	// load balancers stop routing new requests to this instance.
	a.shutdownState.BeginDrain()

	// Phase 2: Wait for in-flight requests to finish, logging progress every
	// 5 seconds so operators can monitor drain progress.
	drainDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-drainDone:
				return
			case <-ticker.C:
				a.log.LogAttrs(ctx, slog.LevelInfo, "drain in progress",
					slog.Int64("in_flight", a.shutdownState.InFlight()),
				)
			}
		}
	}()

	drained := a.shutdownState.WaitForDrain(a.cfg.Server.Proxy.DrainTimeout)
	close(drainDone)

	if drained {
		a.log.LogAttrs(ctx, slog.LevelInfo, "all requests drained")
	} else {
		// Phase 4: Force-cancel remaining in-flight requests.
		a.log.LogAttrs(ctx, slog.LevelWarn, "drain timeout exceeded, canceling in-flight requests",
			slog.Int64("in_flight", a.shutdownState.InFlight()),
		)
		a.shutdownState.CancelInflight()
		time.Sleep(500 * time.Millisecond)
	}

	// Phase 5: Stop the Fiber server(s).
	if err := a.proxyApp.Shutdown(); err != nil {
		a.log.LogAttrs(ctx, slog.LevelError, "proxy shutdown error",
			slog.String("error", err.Error()),
		)
	}

	if a.adminApp != nil {
		if err := a.adminApp.Shutdown(); err != nil {
			a.log.LogAttrs(ctx, slog.LevelError, "admin shutdown error",
				slog.String("error", err.Error()),
			)
		}
	}

	// Phase 6: cleanup resources.
	a.cleanup(ctx)

	a.log.LogAttrs(ctx, slog.LevelInfo, "shutdown complete")
}

// waitForMCPListenDrain calls server.WaitForSubscriptionsDrain, bounded by
// whatever remains of deadline (a single mcpListenShutdownDrainTimeout
// budget shared across both built-in servers — see that constant's own
// doc), unless server is nil (Code Mode disabled, or no management server
// configured — a Handler built without one) or the deadline has already
// elapsed by the time this is called for the second server, in which case it
// is a no-op: there is no time budget left to wait with.
func waitForMCPListenDrain(server *mcp.Server, deadline time.Time) {
	if server == nil {
		return
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return
	}
	server.WaitForSubscriptionsDrain(remaining)
}

// PrintBootstrapCredentials writes the bootstrap credentials to stderr when a
// bootstrap was performed during startup. It must be called after Start so that
// the Fiber server banner has already been printed, preventing interleaving.
// If no bootstrap occurred this is a no-op.
//
// Intentional use of fmt.Fprintln instead of slog: the plaintext key and
// password must be shown to the operator on stderr exactly once but must NOT
// go through structured logging where they could be captured by log aggregation
// systems (ELK, Datadog, CloudWatch).
func (a *Application) PrintBootstrapCredentials() {
	if a.bootstrapResult == nil {
		return
	}
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "========================================")
	fmt.Fprintln(os.Stderr, " BOOTSTRAP COMPLETE — COPY THESE NOW")
	fmt.Fprintln(os.Stderr, "========================================")
	fmt.Fprintf(os.Stderr, "  API Key:    %s\n", a.bootstrapResult.APIKey)
	fmt.Fprintf(os.Stderr, "  Email:      %s\n", a.bootstrapResult.Email)
	fmt.Fprintf(os.Stderr, "  Password:   %s\n", a.bootstrapResult.Password)
	fmt.Fprintln(os.Stderr, "========================================")
	fmt.Fprintln(os.Stderr, "")
	a.bootstrapResult = nil
}

// listKeysForCaller returns the API keys visible to the calling MCP client,
// scoped by RBAC role. Org admins and system admins see all non-session keys
// in the org. Members and team admins see only their own keys via the
// UserID filter on id.
//
// Fail closed: a caller below org_admin with no UserID at all — e.g. a
// team-scoped or org-scoped service-account key — has no identifier to
// scope by. Leaving userID empty would otherwise mean "no filter" at the DB
// layer (see db.ListAPIKeys), returning every non-session key in the org to
// a caller who should only ever see their own keys.
func listKeysForCaller(ctx context.Context, database *db.DB, orgID, role string, id mcp.KeyIdentity) ([]map[string]any, error) {
	var userID string
	if role != auth.RoleOrgAdmin && role != auth.RoleSystemAdmin {
		userID = id.UserID
		if userID == "" {
			return nil, fmt.Errorf("list keys: forbidden: insufficient scope for role %q", role)
		}
	}
	keys, err := database.ListAPIKeys(ctx, orgID, userID, nil, "", 200, false)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	result := make([]map[string]any, len(keys))
	for i, k := range keys {
		result[i] = map[string]any{
			"id":         k.ID,
			"key_hint":   k.KeyHint,
			"key_type":   k.KeyType,
			"name":       k.Name,
			"created_at": db.CanonicalTimestamp(k.CreatedAt),
		}
	}
	return result, nil
}

// cleanup tears down resources in reverse startup order: Redis pub/sub,
// key cache reloader, background tickers (LIFO), usage/audit loggers, budget
// counter, Redis connection, database.
// Sensitive key material is zeroed last, after all components that might still
// need to decrypt data have been stopped. cleanup must be called exactly once,
// by WaitForShutdown.
func (a *Application) cleanup(ctx context.Context) {
	// Cancel the Redis pub/sub subscriber. The client itself stays open
	// until the budget counter has written its final totals below.
	a.redisCancel()

	// Stop the key cache reloader before the tickers and long before the
	// database closes: it cancels a load in flight, waits for its goroutine
	// and makes every later reload request (refresh ticker, a late pub/sub
	// message) return at once instead of querying a closing database.
	a.keyReloader.Stop()

	// Stop background tickers in LIFO order.
	for i := len(a.stopFuncs) - 1; i >= 0; i-- {
		a.stopFuncs[i]()
	}

	// Flush buffered usage, MCP, and audit events.
	a.usageLogger.Stop()
	if a.mcpLogger != nil {
		a.mcpLogger.Stop()
	}
	if a.auditLogger != nil {
		a.auditLogger.Stop()
	}

	// With the usage logger stopped no more usage is recorded: write the
	// final budget totals to Redis, then close the client.
	if a.redisBudget != nil {
		stopRedisBudget(a.redisBudget)
	}
	if a.redisConn != nil {
		if err := a.redisConn.Close(); err != nil {
			a.log.LogAttrs(ctx, slog.LevelError, "redis close error",
				slog.String("error", err.Error()),
			)
		}
	}

	// Flush buffered OTel spans. Use a bounded context so a slow collector
	// cannot block shutdown indefinitely.
	if a.otelShutdown != nil {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := a.otelShutdown(shutdownCtx); err != nil {
			a.log.LogAttrs(ctx, slog.LevelWarn, "otel shutdown error",
				slog.String("error", err.Error()),
			)
		}
		shutdownCancel()
	}

	// Close all persistent MCP transports before closing the database.
	a.mcpTransportCache.Close()

	if err := a.database.Close(); err != nil {
		a.log.LogAttrs(ctx, slog.LevelError, "database close error",
			slog.String("error", err.Error()),
		)
	}

	// Stop the NER helper once no request can need it any more.
	if a.nerService != nil {
		stopPIINER(a.nerService, a.log)
	}

	// Zero PII Engine secret material before zeroing the main keys.
	// The Engine holds a copy of the derived pseudonym secret; Close zeroes it.
	if a.proxyHandler != nil && a.proxyHandler.PIIEngine != nil {
		a.proxyHandler.PIIEngine.Close()
	}

	// Zero sensitive key material after all components are stopped.
	crypto.ZeroKey(a.hmacSecret)
	crypto.ZeroKey(a.encKey)
}

// buildPIIEngine constructs a pii.Engine from the installation encryption key
// and the PII configuration. The pseudonym secret is derived from encKey using
// HKDF with the info string "voidllm-pii-pseudonym-v1", keeping it independent
// from the key-hashing HMAC secret ("voidllm-hmac-key") and preventing cross-
// subsystem secret reuse.
//
// The engine is built whether or not PII is enabled globally, so an
// organization or team policy can turn it on at runtime. While PII is disabled
// globally the custom patterns and the gazetteer of the configuration are not
// loaded (they belong to a feature that is off); the engine then serves the
// built-in rule families only. The engine's detectors follow the global rule
// families; the builder it carries serves the other family selections that
// policies ask for.
//
// Returns an error on any failure (HKDF error, bad custom regexp). The caller
// must treat an error as a startup failure — running without a functional PII
// engine when PII is enabled would silently drop the anonymization guarantee.
// The local piiSecret copy is zeroed after the engine is constructed so that
// the derived secret does not linger in the Go heap beyond its required lifetime.
func buildPIIEngine(encKey []byte, cfg config.PIIConfig, log *slog.Logger) (*pii.Engine, error) {
	// Derive a 32-byte pseudonym secret via HKDF-SHA256.
	hkdfReader := hkdf.New(sha256.New, encKey, nil, []byte("voidllm-pii-pseudonym-v1"))
	piiSecret := make([]byte, 32)
	if _, err := io.ReadFull(hkdfReader, piiSecret); err != nil {
		return nil, fmt.Errorf("derive pseudonym secret: %w", err)
	}
	// Zero the local copy once the engine has taken its own internal copy.
	defer crypto.ZeroKey(piiSecret)

	var (
		custom   pii.Detector
		gaz      *pii.GazetteerDetector
		lexicon  *pii.Lexicon
		patterns = len(cfg.Patterns)
		inv      pii.Inventory
	)
	if cfg.IsEnabled() {
		// Custom patterns from config.
		if patterns > 0 {
			list := make([]pii.Pattern, 0, patterns)
			for _, cp := range cfg.Patterns {
				list = append(list, pii.Pattern{Type: cp.Type, Regexp: cp.Regexp})
			}
			d, customErr := pii.NewRegexDetector(list)
			if customErr != nil {
				return nil, fmt.Errorf("compile detector patterns: %w", customErr)
			}
			custom = d
			inv.CustomPatterns = patterns
		}

		// When the gazetteer sub-system is also enabled, build it. The gazetteer
		// detector is built at startup and adds zero overhead when disabled (it
		// is simply not constructed and not appended to the slice).
		if cfg.Gazetteer.IsEnabled() {
			d, gazErr := pii.LoadGazetteerDetector(cfg.Gazetteer)
			if gazErr != nil {
				return nil, fmt.Errorf("build gazetteer detector: %w", gazErr)
			}
			gaz = d
			lexicon = d.Lexicon()
			inv.WordListPacks = slices.Compact(slices.Sorted(slices.Values(cfg.Gazetteer.Packs)))
			inv.CustomWordLists = d.CustomLists()
			log.LogAttrs(context.Background(), slog.LevelInfo,
				"pii gazetteer detector enabled",
				slog.Int("packs", len(cfg.Gazetteer.Packs)),
				slog.Int("dirs", len(cfg.Gazetteer.Dirs)),
				slog.Int("inline_term_groups", len(cfg.Gazetteer.Terms)),
			)
		}
	}

	// build assembles the detector list for a rule family selection: the
	// built-in structured identifiers (email, phone, IBAN, credit card and tax
	// ID, plus the optional validated and German recognizers), then the custom
	// patterns and the gazetteer, then the name rules. Name rules run after the
	// gazetteer so they can use its word lists as evidence. They never report a
	// capitalized word without an anchor.
	build := func(f pii.Families) ([]pii.Detector, error) {
		rules, err := pii.NewRulesDetector(pii.RulesOptions{
			Checksums:   f.Checksums,
			GermanIDs:   f.GermanIDs,
			IPAddresses: f.IPAddresses,
			Inherited:   f.Inherited,
		})
		if err != nil {
			return nil, fmt.Errorf("build rules detector: %w", err)
		}
		detectors := []pii.Detector{rules}
		if custom != nil {
			detectors = append(detectors, custom)
		}
		if gaz != nil {
			detectors = append(detectors, gaz)
		}
		if f.Names {
			names, namesErr := pii.NewNameDetector(lexicon)
			if namesErr != nil {
				return nil, fmt.Errorf("build name detector: %w", namesErr)
			}
			detectors = append(detectors, names)
		}
		return detectors, nil
	}

	global := piiFamilies(cfg)
	detectors, err := build(global)
	if err != nil {
		return nil, err
	}

	if cfg.IsEnabled() {
		log.LogAttrs(context.Background(), slog.LevelInfo,
			"pii filter enabled",
			slog.Bool("checksums", global.Checksums),
			slog.Bool("german_ids", global.GermanIDs),
			slog.Bool("names", global.Names),
			slog.Bool("ip_addresses", global.IPAddresses),
			slog.Bool("system_hint", cfg.SystemHintEnabled()),
			slog.Int("custom_patterns", patterns),
		)
	}
	return pii.NewEngine(piiSecret, detectors).WithFamilies(global, build).WithInventory(inv), nil
}

// piiFamilies returns the rule family selection of the PII configuration.
func piiFamilies(cfg config.PIIConfig) pii.Families {
	return pii.Families{
		Checksums:   cfg.Rules.ChecksumsEnabled(),
		GermanIDs:   cfg.Rules.GermanIDsEnabled(),
		Names:       cfg.Rules.NamesEnabled(),
		IPAddresses: cfg.Rules.IPAddressesEnabled(),
	}
}

// Defaults of the NER thresholds, used when the configuration leaves them
// unset (they are only filled in for an enabled helper).
const (
	defaultPIINERMinScore           = 0.5
	defaultPIINERCommonWordMinScore = 0.9
)

// globalPIIPolicy returns the global PII configuration as the floor of the
// org and team policies.
func globalPIIPolicy(cfg config.PIIConfig) piipolicy.Global {
	minScore := cfg.NER.MinScore
	if minScore <= 0 {
		minScore = defaultPIINERMinScore
	}
	commonWord := cfg.NER.CommonWordMinScore
	if commonWord <= 0 {
		commonWord = defaultPIINERCommonWordMinScore
	}
	g := piipolicy.Global{
		Enabled: cfg.IsEnabled(),
		Rules: piipolicy.Rules{
			Checksums:   cfg.Rules.ChecksumsEnabled(),
			GermanIDs:   cfg.Rules.GermanIDsEnabled(),
			Names:       cfg.Rules.NamesEnabled(),
			IPAddresses: cfg.Rules.IPAddressesEnabled(),
		},
		NER: piipolicy.NER{
			MinScore:           minScore,
			CommonWordMinScore: commonWord,
			ContextRule:        cfg.NER.ContextRuleEnabled(),
		},
		// The helper starts only with the global feature on.
		ModelDetection: cfg.IsEnabled() && cfg.NER.Enabled,
	}
	if cfg.NER.Enabled {
		g.NeverMask = cfg.NER.NeverMask
	}
	return g
}

// evictStaleThrottles removes expired entries of the login throttle and of the
// MCP OAuth callback throttle, bounding their memory.
func (a *Application) evictStaleThrottles() {
	a.loginThrottle.EvictStale()
	a.oauthCallbackThrottle.EvictStale()
}
