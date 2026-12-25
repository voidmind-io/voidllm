package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	fiberrecover "github.com/gofiber/fiber/v3/middleware/recover"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/api/health"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// playgroundTunnelPrefix is the route prefix for the authenticated,
// same-origin playground tunnel. See playgroundTunnel for details.
const playgroundTunnelPrefix = "/api/v1/playground/"

// playgroundPIIPreviewPath is the route of the PII preview. It is registered
// before the tunnel catch-all so the tunnel never forwards it to the proxy.
const playgroundPIIPreviewPath = playgroundTunnelPrefix + "pii-preview"

// maxAdminTunnelTimeout bounds how far setupRoutes may raise the admin app's
// ReadTimeout/WriteTimeout to accommodate the playground tunnel's streaming
// completions in dual-port mode.
//
// Fiber v3 has no per-route timeout: ReadTimeout/WriteTimeout are per-app
// config, so whatever value is adopted for the tunnel also applies to every
// OTHER route on the admin app — including the UNAUTHENTICATED ones (e.g.
// POST /api/v1/auth/login, POST /api/v1/invites/redeem, GET
// /api/v1/auth/providers, GET /api/v1/invites/peek). Adopting the proxy's
// configured timeout unbounded would let a slowloris-style attacker exhaust
// admin-app connection slots far more cheaply whenever an operator
// configures a generous proxy timeout (e.g. 300s) than with Fiber's short
// default. Do not remove this cap without also solving that exposure.
//
// The playground tunnel exists for the interactive Playground, where a human
// is waiting at a browser — 120s is ample for that use case. Operators who
// need longer-running completions should drive them against the proxy port
// directly, which carries no such cap.
const maxAdminTunnelTimeout = 120 * time.Second

// adminTunnelStreamHeadroom is the safety margin subtracted from the
// effective WriteTimeout of whichever Fiber app hosts the playground tunnel
// (a.proxyApp in single-port mode, a.adminApp in dual-port mode) when
// deriving the tunnel's stream-duration budget — see tunnelStreamBudget. It
// must leave enough time for ProxyHandler.Handle to notice its own stream
// timer fire, cancel the upstream connection, and flush the terminal SSE
// abort event to the client — all strictly before the socket's absolute
// WriteTimeout deadline.
const adminTunnelStreamHeadroom = 15 * time.Second

// tunnelStreamBudget derives the playground tunnel's stream-duration budget
// from writeTimeout, the effective WriteTimeout of the Fiber app that will
// serve the tunnel route.
//
// INVARIANT: the returned budget (when non-zero) must always be strictly
// less than writeTimeout. In fasthttp 1.71, WriteTimeout is a single
// absolute socket write deadline set once before response serialization
// begins — it is never refreshed by successful SSE flushes. If a tunneled
// stream is still producing tokens when writeTimeout elapses, the connection
// is simply killed: the client gets a partial response, no terminal [DONE],
// and none of the deliberate abort events the proxy emits elsewhere —
// indistinguishable from a network failure. Firing the proxy's own stream
// timer first (see proxy.SetTunnelStreamCap) guarantees the client always
// sees the deliberate, well-formed teardown path instead. A fixed budget
// (the previous approach) violates this invariant whenever writeTimeout ends
// up below the fixed value — e.g. a dual-port admin WriteTimeout adopted
// from a configured proxy.WriteTimeout of 90s, which sits strictly between
// the 30s floor and the maxAdminTunnelTimeout cap.
//
// writeTimeout <= 0 means the hosting app has no write deadline at all (an
// explicitly configured unlimited WriteTimeout); there is then no socket
// deadline to race against, so 0 is returned and playgroundTunnel skips
// calling proxy.SetTunnelStreamCap entirely — the request falls back to the
// model/global stream duration exactly as an untunneled request would.
func tunnelStreamBudget(writeTimeout time.Duration) time.Duration {
	if writeTimeout <= 0 {
		return 0
	}
	budget := writeTimeout - adminTunnelStreamHeadroom
	if budget <= 0 {
		// The configured WriteTimeout is smaller than the headroom itself
		// (an unusually short deployment configuration). Fall back to half
		// the deadline: still strictly less than writeTimeout, preserving
		// the invariant above, and always positive for any writeTimeout > 0.
		budget = writeTimeout / 2
	}
	return budget
}

// playgroundTunnel returns a Fiber handler that delegates authenticated
// requests under /api/v1/playground/* to the hot-path proxy handler,
// in-process. It exists so the embedded dashboard Playground (served from
// the SPA-serving app) always has a same-origin route to the proxy, even in
// dual-port mode where /v1/* is intentionally NOT mounted on the admin app
// (see setupRoutes). There is no network hop and no CORS involved — the
// request is handled by the same Fiber app instance.
//
// The request path is rewritten from "/api/v1/playground/<rest>" to
// "/v1/<rest>" before delegating, so that ProxyHandler.Handle derives the
// same upstream path it would for a direct /v1/<rest> request (see
// handler.go: upstreamPath := path.Clean(strings.TrimPrefix(c.Path(), "/v1/"))).
// The handler's own isAllowedPath check still gates which upstream endpoints
// are reachable through the tunnel — it is not bypassed or duplicated here.
//
// It also calls proxy.SetTunnelStreamCap with a.tunnelStreamBudget (derived
// by setupRoutes — see tunnelStreamBudget) so that a streaming completion
// tunneled through this handler is torn down by Handle's own stream timer
// before the hosting app's WriteTimeout (see maxAdminTunnelTimeout in
// dual-port mode) can kill the socket outright. This only ever shortens the
// stream budget for tunneled requests — direct /v1/* traffic never calls
// SetTunnelStreamCap and is completely unaffected. When a.tunnelStreamBudget
// is zero (the hosting app has no WriteTimeout configured), SetTunnelStreamCap
// is skipped entirely; the request falls back to the model/global stream
// duration unmodified.
func (a *Application) playgroundTunnel() fiber.Handler {
	return func(c fiber.Ctx) error {
		if a.tunnelStreamBudget > 0 {
			proxy.SetTunnelStreamCap(c, a.tunnelStreamBudget)
		}
		rest := strings.TrimPrefix(c.Path(), playgroundTunnelPrefix)
		c.Path("/v1/" + rest)
		return a.proxyHandler.Handle(c)
	}
}

// warnIfMCPWriteTimeoutFinite emits one WARN at startup when the MCP gateway
// is active and writeTimeout — the effective WriteTimeout of whichever Fiber
// app serves the MCP routes (a.proxyApp in single-port mode, a.adminApp in
// dual-port mode) — is finite.
//
// fasthttp's WriteTimeout is a single absolute per-socket write deadline set
// once before response serialization begins; it is never refreshed by a
// successful SSE flush (see tunnelStreamBudget's doc above and
// docs/mcp-v2.md's review finding E). A long-lived MCP
// subscriptions/listen stream (docs/mcp-v2.md §3.4) is therefore killed once
// writeTimeout elapses no matter how healthy the traffic still flowing is,
// and independent of settings.mcp.stream_idle_timeout, which only bounds
// silence, not total duration. `write_timeout: 0` is not a fix — VoidLLM has
// no way to configure an unlimited write deadline: a bare 0 fails config
// parsing, and 0s is silently replaced by the 120s default (setDefaults,
// internal/config/config.go). Operators who run subscriptions/listen in
// production should instead raise write_timeout to an explicit duration
// comfortably longer than their longest expected stream (e.g. 1h) — see
// docs/configuration.md's "Write timeout and long-lived streams" for the
// full trade-off, including the ~120s ceiling dual-port mode still imposes
// regardless of this value.
//
// The warning fires exactly once, at startup, and only when the MCP gateway
// is actually active (a.adminHandler.MCPServer != nil — the same gate
// admin.RegisterRoutes uses to decide whether to register the MCP proxy
// routes at all): for a deployment that never uses MCP, this would otherwise
// be pure noise about a limit nothing on that deployment can ever hit.
func (a *Application) warnIfMCPWriteTimeoutFinite(writeTimeout time.Duration) {
	if a.adminHandler.MCPServer == nil {
		return
	}
	if writeTimeout <= 0 {
		return
	}
	a.log.LogAttrs(context.Background(), slog.LevelWarn,
		"MCP gateway is active with a finite write_timeout: subscriptions/listen streams cannot outlive it",
		slog.Duration("write_timeout", writeTimeout),
		slog.String("fix", "raise write_timeout to an explicit duration (e.g. 1h); write_timeout: 0 is not supported and dual-port mode is capped at ~120s regardless"),
	)
}

// mcpListenMaxDurationCap bounds a subscriptions/listen stream's max
// duration (see mcpListenMaxDuration) when the hosting app's WriteTimeout is
// 0 (unlimited) — an unlimited underlying socket deadline still needs a cap
// of its own, so a stream is never left running with no upper bound at all.
const mcpListenMaxDurationCap = 1 * time.Hour

// mcpListenSafetyMargin is subtracted from the hosting app's own
// WriteTimeout when deriving a subscriptions/listen stream's max duration
// (see mcpListenMaxDuration), leaving enough time for the stream's own
// handler to notice its timer fire, write the graceful-end response, and
// flush it, strictly before the socket's own absolute WriteTimeout deadline
// — the same reasoning as adminTunnelStreamHeadroom for the playground
// tunnel, just a smaller margin since a graceful-end write is far smaller
// than a streaming completion's remaining tokens.
const mcpListenSafetyMargin = 5 * time.Second

// mcpListenMinViableDuration is the smallest max duration mcpListenMaxDuration
// will ever return as a viable value. A hosting WriteTimeout so short that
// the computed budget falls below this floor cannot serve a
// subscriptions/listen stream at all without it dying essentially
// immediately after opening — worse than refusing the request outright — so
// mcpListenMaxDuration returns 0 (refuse) instead of a technically-positive
// but practically-unusable budget.
const mcpListenMinViableDuration = 10 * time.Second

// mcpListenMaxDuration derives the max duration a subscriptions/listen
// stream on the app whose effective WriteTimeout is writeTimeout may run
// before internal/api/admin/mcp_handler.go proactively ends it with a
// graceful complete response — see tunnelStreamBudget above for the
// identical reasoning applied to the playground tunnel, and
// warnIfMCPWriteTimeoutFinite for why writeTimeout is itself already the
// effective, already-clamped value for whichever app (a.proxyApp in
// single-port mode, a.adminApp in dual-port mode, the latter itself clamped
// to maxAdminTunnelTimeout) actually hosts the MCP routes.
//
// writeTimeout <= 0 means the hosting app has no write deadline at all (an
// explicitly configured unlimited WriteTimeout) — mcpListenMaxDurationCap
// (1h) is returned instead, so a subscriptions/listen stream is never left
// running with no upper bound of its own even when the underlying socket
// itself imposes none.
//
// A return value of 0 means "refuse every subscriptions/listen request on
// this deployment": either the computed budget (writeTimeout minus
// mcpListenSafetyMargin) is not positive at all, or it is positive but below
// mcpListenMinViableDuration — see that constant's own doc for why a
// technically-positive but impractically small budget is refused outright
// rather than handed to a caller as a stream doomed to end almost
// immediately.
func mcpListenMaxDuration(writeTimeout time.Duration) time.Duration {
	if writeTimeout <= 0 {
		return mcpListenMaxDurationCap
	}
	budget := writeTimeout - mcpListenSafetyMargin
	if budget < mcpListenMinViableDuration {
		return 0
	}
	return budget
}

// warnIfMCPOriginAllowlistEmpty emits one WARN at startup when the MCP
// gateway is active and settings.mcp.allowed_origins is empty, gated the
// same way warnIfMCPWriteTimeoutFinite is (a.adminHandler.MCPServer != nil):
// a deployment that never uses MCP would otherwise see pure noise about a
// check nothing on it can ever hit.
//
// With the allowlist empty, mcpOriginMiddleware falls back to a built-in
// localhost-only default (see mcp_origin.go's isDefaultAllowedOrigin): a
// browser Origin from any domain other than localhost/127.0.0.1/[::1] is
// rejected with 403. That is correct for a local dev instance and wrong for
// almost every production deployment, since VoidLLM has no host-restricted
// listen option — setupRoutes always binds every interface (see
// startListening's proxyAddr/adminAddr, both built as
// fmt.Sprintf(":%d", ...), with no configured bind host anywhere in
// config.ProxyConfig or config.AdminConfig to inspect). Because there is no
// listen address here to check for "is this actually loopback-only", this
// warning intentionally does not try to guess one — it fires unconditionally
// whenever the allowlist is empty and MCP is active, regardless of whether
// the deployment happens to be loopback-only in practice (e.g. behind a
// reverse proxy that only forwards from localhost): such a deployment sees
// one harmless WARN at startup, while a deployment reachable from a real
// domain gets the warning it needs before a browser-based MCP client starts
// failing with 403s.
func (a *Application) warnIfMCPOriginAllowlistEmpty() {
	if a.adminHandler.MCPServer == nil {
		return
	}
	if len(a.adminHandler.MCPAllowedOrigins) > 0 {
		return
	}
	a.log.LogAttrs(context.Background(), slog.LevelWarn,
		"MCP gateway is active with no settings.mcp.allowed_origins configured: "+
			"browser-based MCP clients on any domain other than localhost will be rejected with 403",
		slog.String("fix", "set settings.mcp.allowed_origins to the domain(s) browser clients connect from"),
	)
}

// devCORSMiddleware returns a Fiber handler that sets permissive CORS headers
// for every response. It is only installed when dev mode is active so that the
// Vite development server can reach both the proxy and admin apps without
// browser pre-flight errors. It must never be used in production.
func devCORSMiddleware() fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set("Access-Control-Allow-Origin", "*")
		c.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		c.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, If-Match")
		c.Set("Access-Control-Max-Age", "3600")
		if c.Method() == "OPTIONS" {
			return c.SendStatus(204)
		}
		return c.Next()
	}
}

// withTrustedProxies applies server.trusted_proxies and server.proxy_header to
// a Fiber config so that c.IP() returns the real client address behind a
// reverse proxy. The forwarded header is walked from the right and only hops
// from trusted proxies are skipped, so a client cannot fake its address by
// prepending entries. With no trusted proxies configured the config is
// returned unchanged and c.IP() is the TCP peer address.
func (a *Application) withTrustedProxies(fc fiber.Config) fiber.Config {
	if len(a.cfg.Server.TrustedProxies) == 0 {
		return fc
	}
	set, err := config.ParseTrustedProxies(a.cfg.Server.TrustedProxies)
	if err != nil {
		a.log.LogAttrs(context.Background(), slog.LevelError, "ignoring invalid server.trusted_proxies",
			slog.String("error", err.Error()))
		return fc
	}
	fc.ProxyHeader = a.cfg.Server.ProxyHeader
	fc.TrustProxy = true
	fc.TrustProxyConfig = fiber.TrustProxyConfig{
		Proxies:   set.Addresses,
		Private:   set.Private,
		Loopback:  set.Loopback,
		LinkLocal: set.LinkLocal,
	}
	fc.EnableIPValidation = true
	return fc
}

// setupRoutes creates the Fiber app(s) and registers all routes. In single-port
// mode one Fiber app handles everything; in dual-port mode proxy and admin run
// on separate Fiber apps. The resulting apps are stored in a.proxyApp and
// a.adminApp. setupRoutes must be called after all dependencies are initialised.
func (a *Application) setupRoutes() {
	a.proxyApp = fiber.New(a.withTrustedProxies(fiber.Config{
		ReadTimeout:    a.cfg.Server.Proxy.ReadTimeout,
		WriteTimeout:   a.cfg.Server.Proxy.WriteTimeout,
		IdleTimeout:    a.cfg.Server.Proxy.IdleTimeout,
		BodyLimit:      a.cfg.Server.Proxy.MaxRequestBody,
		ErrorHandler:   bodyLimitErrorHandler,
		ReadBufferSize: 16384, // 16 KB — default 4 KB too small for browser headers
		JSONEncoder:    func(v any) ([]byte, error) { return jsonx.Marshal(v) },
		JSONDecoder:    func(data []byte, v any) error { return jsonx.Unmarshal(data, v) },
	}))

	// RequestID middleware must be FIRST so that all downstream handlers
	// (including error responses) can include the trace ID.
	a.proxyApp.Use(apierror.RequestIDMiddleware())
	a.proxyApp.Use(a.panicRecovery())

	// Dev mode: permissive CORS for the Vite dev server. Never used in production.
	if a.devMode {
		a.proxyApp.Use(devCORSMiddleware())
	}

	// Health and metrics are always mounted on the proxy port.
	a.proxyApp.Get("/healthz", health.Liveness())
	a.proxyApp.Get("/readyz", health.Readiness(a.database, a.shutdownState, a.readinessOptions()...))
	a.proxyApp.Get("/health", health.Liveness())
	a.proxyApp.Get("/metrics", health.Metrics())

	// Proxy hot path: all /v1/* routes require a valid Bearer key.
	// GET /v1/models is handled by VoidLLM directly (not proxied to upstream).
	// It must be registered BEFORE the catch-all to take precedence.
	a.proxyApp.Get("/v1/models", auth.Middleware(a.keyCache, a.hmacSecret), a.proxyHandler.ModelsHandler)
	a.proxyApp.All("/v1/*", auth.Middleware(a.keyCache, a.hmacSecret), a.proxyHandler.Handle)

	adminPort := a.cfg.Server.Admin.Port

	if adminPort == 0 || adminPort == a.cfg.Server.Proxy.Port {
		// Single-port mode: admin routes share the proxy app.
		// TLS is only supported on a separate admin port, so say so instead of
		// silently serving plain HTTP.
		if a.cfg.Server.Admin.TLS.Enabled {
			a.log.LogAttrs(context.Background(), slog.LevelWarn,
				"admin TLS is configured but ignored in single-port mode",
				slog.Int("admin_port", adminPort),
				slog.Int("proxy_port", a.cfg.Server.Proxy.Port),
			)
		}
		admin.RegisterRoutes(a.proxyApp, a.adminHandler, a.keyCache, a.hmacSecret, a.auditLogger)

		// MCP routes live on a.proxyApp in single-port mode, so its
		// WriteTimeout is the one that bounds subscriptions/listen streams —
		// see warnIfMCPWriteTimeoutFinite's doc.
		a.warnIfMCPWriteTimeoutFinite(a.proxyApp.Config().WriteTimeout)
		a.warnIfMCPOriginAllowlistEmpty()
		a.adminHandler.MCPListenMaxDuration = mcpListenMaxDuration(a.proxyApp.Config().WriteTimeout)

		// The playground tunnel shares a.proxyApp in single-port mode, so its
		// stream budget is derived from a.proxyApp's own (uncapped) WriteTimeout
		// — see tunnelStreamBudget.
		a.tunnelStreamBudget = tunnelStreamBudget(a.proxyApp.Config().WriteTimeout)

		// Playground tunnel: registered unconditionally on the app that serves
		// the SPA so the UI can use one URL regardless of single/dual-port mode.
		// Must be registered before the SPA catch-all.
		a.proxyApp.Post(playgroundPIIPreviewPath, auth.Middleware(a.keyCache, a.hmacSecret), a.proxyHandler.PIIPreview)
		a.proxyApp.All(playgroundTunnelPrefix+"*", auth.Middleware(a.keyCache, a.hmacSecret), a.playgroundTunnel())

		// Swagger UI is served after API routes but before the SPA catch-all.
		registerSwaggerHandlers(a.proxyApp)

		// SPA catch-all must be LAST — after all API routes.
		registerSPAHandler(a.proxyApp, a.log)
		return
	}

	// Dual-port mode: proxy and admin run on separate ports.
	//
	// ReadTimeout/WriteTimeout/BodyLimit are raised above the admin app's own
	// 30s/DefaultBodyLimit floors when the proxy is configured more generously:
	// the playground tunnel (/api/v1/playground/*, see playgroundTunnel)
	// forwards streaming LLM completions through this app in dual-port mode,
	// and a shorter timeout or body limit here would silently cut those
	// requests off.
	//
	// The timeouts are capped at maxAdminTunnelTimeout — see that constant for
	// why the cap must never be removed. The body limit is the separate
	// server.admin.max_request_body (default 8 MiB, never above the proxy
	// limit): BodyLimit is per-app, so it also applies to the unauthenticated
	// admin endpoints, and operators who want larger Playground attachments
	// raise it deliberately.
	adminReadTimeout := 30 * time.Second
	if a.cfg.Server.Proxy.ReadTimeout > adminReadTimeout {
		adminReadTimeout = a.cfg.Server.Proxy.ReadTimeout
	}
	if adminReadTimeout > maxAdminTunnelTimeout {
		adminReadTimeout = maxAdminTunnelTimeout
	}
	adminWriteTimeout := 30 * time.Second
	if a.cfg.Server.Proxy.WriteTimeout > adminWriteTimeout {
		adminWriteTimeout = a.cfg.Server.Proxy.WriteTimeout
	}
	if adminWriteTimeout > maxAdminTunnelTimeout {
		adminWriteTimeout = maxAdminTunnelTimeout
	}
	adminBodyLimit := a.cfg.Server.Admin.MaxRequestBody
	if adminBodyLimit <= 0 {
		adminBodyLimit = config.DefaultAdminMaxRequestBody
	}
	proxyMax := a.cfg.Server.Proxy.MaxRequestBody
	if proxyMax > 0 && adminBodyLimit > proxyMax {
		adminBodyLimit = proxyMax
	}
	// Fiber's 4 MiB default is a floor for the admin API itself, but never
	// lifts the limit above the proxy's.
	if adminBodyLimit < fiber.DefaultBodyLimit && (proxyMax <= 0 || fiber.DefaultBodyLimit <= proxyMax) {
		adminBodyLimit = fiber.DefaultBodyLimit
	}

	a.adminApp = fiber.New(a.withTrustedProxies(fiber.Config{
		ReadTimeout:    adminReadTimeout,
		WriteTimeout:   adminWriteTimeout,
		IdleTimeout:    60 * time.Second,
		BodyLimit:      adminBodyLimit,
		ErrorHandler:   bodyLimitErrorHandler,
		ReadBufferSize: 16384, // 16 KB — default 4 KB too small for browser headers
		JSONEncoder:    func(v any) ([]byte, error) { return jsonx.Marshal(v) },
		JSONDecoder:    func(data []byte, v any) error { return jsonx.Unmarshal(data, v) },
	}))

	// Request ID middleware on the admin app in dual-port mode.
	a.adminApp.Use(apierror.RequestIDMiddleware())
	a.adminApp.Use(a.panicRecovery())

	// Dev mode: permissive CORS for the Vite dev server on the admin app too.
	if a.devMode {
		a.adminApp.Use(devCORSMiddleware())
	}

	a.adminApp.Get("/healthz", health.Liveness())
	a.adminApp.Get("/readyz", health.Readiness(a.database, a.shutdownState, a.readinessOptions()...))
	a.adminApp.Get("/health", health.Liveness())
	a.adminApp.Get("/metrics", health.Metrics())
	admin.RegisterRoutes(a.adminApp, a.adminHandler, a.keyCache, a.hmacSecret, a.auditLogger)

	// MCP routes live on a.adminApp in dual-port mode, so its (clamped)
	// WriteTimeout is the one that bounds subscriptions/listen streams —
	// see warnIfMCPWriteTimeoutFinite's doc.
	a.warnIfMCPWriteTimeoutFinite(a.adminApp.Config().WriteTimeout)
	a.warnIfMCPOriginAllowlistEmpty()
	a.adminHandler.MCPListenMaxDuration = mcpListenMaxDuration(a.adminApp.Config().WriteTimeout)

	// The playground tunnel lives on a.adminApp in dual-port mode, so its
	// stream budget is derived from a.adminApp's clamped WriteTimeout
	// (adminWriteTimeout above) — see tunnelStreamBudget.
	a.tunnelStreamBudget = tunnelStreamBudget(a.adminApp.Config().WriteTimeout)

	// Playground tunnel: registered unconditionally on the app that serves the
	// SPA so the UI can use one URL regardless of single/dual-port mode. In
	// dual-port mode the SPA (and therefore this route) lives on the admin
	// app; /v1/* itself is deliberately NOT mounted here (see setupRoutes
	// single-port branch and package docs). Must be registered before the SPA
	// catch-all.
	a.adminApp.Post(playgroundPIIPreviewPath, auth.Middleware(a.keyCache, a.hmacSecret), a.proxyHandler.PIIPreview)
	a.adminApp.All(playgroundTunnelPrefix+"*", auth.Middleware(a.keyCache, a.hmacSecret), a.playgroundTunnel())

	// Swagger UI is served after API routes but before the SPA catch-all.
	registerSwaggerHandlers(a.adminApp)

	// SPA catch-all must be LAST on the admin app — after all API routes.
	// In dual-port mode the UI is served from the admin port, not the proxy port.
	registerSPAHandler(a.adminApp, a.log)
}

// startListening launches goroutines that call Listen on the Fiber app(s).
// In dual-port mode the admin app serves TLS when server.admin.tls.enabled is
// set; the proxy app always serves plain HTTP. Errors are logged via the
// instance logger. startListening must be called after setupRoutes.
func (a *Application) startListening() {
	proxyAddr := fmt.Sprintf(":%d", a.cfg.Server.Proxy.Port)

	if a.adminApp == nil {
		// Single-port mode.
		a.log.LogAttrs(context.Background(), slog.LevelInfo, "starting server",
			slog.String("addr", proxyAddr),
			slog.String("mode", "combined"),
		)
		go func() {
			if err := a.proxyApp.Listen(proxyAddr); err != nil {
				a.log.LogAttrs(context.Background(), slog.LevelError, "proxy server stopped",
					slog.String("error", err.Error()),
				)
			}
		}()
		return
	}

	// Dual-port mode.
	adminAddr := fmt.Sprintf(":%d", a.cfg.Server.Admin.Port)
	adminTLS := a.cfg.Server.Admin.TLS
	a.log.LogAttrs(context.Background(), slog.LevelInfo, "starting servers",
		slog.String("proxy_addr", proxyAddr),
		slog.String("admin_addr", adminAddr),
		slog.String("mode", "split"),
		slog.Bool("admin_tls", adminTLS.Enabled),
	)
	go func() {
		if err := a.proxyApp.Listen(proxyAddr); err != nil {
			a.log.LogAttrs(context.Background(), slog.LevelError, "proxy server stopped",
				slog.String("error", err.Error()),
			)
		}
	}()
	go func() {
		// Without certificate paths Fiber serves plain HTTP. With them it
		// serves TLS only and fails if the key pair cannot be loaded.
		var listenCfg fiber.ListenConfig
		if adminTLS.Enabled {
			listenCfg.CertFile = adminTLS.Cert
			listenCfg.CertKeyFile = adminTLS.Key
		}
		err := a.adminApp.Listen(adminAddr, listenCfg)
		if err == nil {
			return
		}
		attrs := []slog.Attr{slog.String("error", err.Error())}
		if adminTLS.Enabled {
			attrs = append(attrs,
				slog.Bool("admin_tls", true),
				slog.String("tls_cert", adminTLS.Cert),
				slog.String("tls_key", adminTLS.Key),
			)
		}
		a.log.LogAttrs(context.Background(), slog.LevelError, "admin server stopped", attrs...)
	}()
}

// bodyLimitErrorHandler is the Fiber error handler of the proxy app and of the
// admin app in dual-port mode. A request over the body limit is rejected by the
// server before routing; it is answered with the JSON request_too_large error
// (the Anthropic envelope on /v1/messages paths) instead of Fiber's plain
// text, so clients and the Playground get a clear message. Everything else
// keeps Fiber's default handling.
func bodyLimitErrorHandler(c fiber.Ctx, err error) error {
	var fe *fiber.Error
	if errors.As(err, &fe) && fe.Code == fiber.StatusRequestEntityTooLarge {
		return apierror.SendProxy(c, fiber.StatusRequestEntityTooLarge,
			"request_too_large", "request body exceeds size limit")
	}
	return fiber.DefaultErrorHandler(c, err)
}

// panicRecovery returns middleware that turns a panic in any handler into a
// 500 response instead of ending the connection or the process. The log entry
// carries the request id, the type of the panic value and the stack trace; the
// value itself is never logged or returned, because it can carry request data.
func (a *Application) panicRecovery() fiber.Handler {
	return fiberrecover.New(fiberrecover.Config{
		PanicHandler: func(c fiber.Ctx, r any) error {
			a.log.LogAttrs(c.Context(), slog.LevelError, "request handler failed",
				slog.String("request_id", apierror.RequestIDFromCtx(c)),
				slog.String("panic_type", fmt.Sprintf("%T", r)),
				slog.String("stack", string(debug.Stack())))
			return apierror.InternalError(c, "internal error")
		},
	})
}
