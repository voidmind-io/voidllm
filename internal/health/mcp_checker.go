package health

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/metrics"
	"github.com/voidmind-io/voidllm/internal/recovery"
)

// MCPServerHealth holds the most recent health state for a single registered
// MCP server. All fields are safe to read after being retrieved from
// MCPHealthChecker.GetHealth or MCPHealthChecker.GetAllHealth — stored values
// are never mutated in place.
type MCPServerHealth struct {
	// ServerID is the database ID of the MCP server.
	ServerID string `json:"server_id"`
	// ServerName is the display name of the MCP server.
	ServerName string `json:"server_name"`
	// Alias is the routing alias of the MCP server.
	Alias string `json:"alias"`
	// Status is the health classification from the most recent probe:
	// "healthy", "unhealthy", or "unknown".
	Status string `json:"status"`
	// LastCheck is the UTC timestamp of the most recent probe attempt.
	LastCheck time.Time `json:"last_check"`
	// LastError holds the sanitized error message from the most recently failed
	// probe, or is empty when the last probe succeeded.
	LastError string `json:"last_error,omitempty"`
	// LatencyMs is the round-trip duration of the most recent successful probe
	// in milliseconds. Zero when no probe has succeeded yet.
	LatencyMs int64 `json:"latency_ms"`
	// ToolCount is the number of tools reported by the server during the most
	// recent successful tools/list probe. Zero when no probe has succeeded yet.
	ToolCount int `json:"tool_count"`
	// Personal is true for a personal (user scoped) server. It is not
	// serialized, and a personal server never gets Prometheus series because
	// /metrics is unauthenticated and must not disclose its name or alias.
	Personal bool `json:"-"`
	// RequiresSignIn is true for a server whose users sign in with their own
	// account (auth type oauth_user). Such a server is probed without a
	// credential: a Bearer challenge counts as reachable and ToolCount stays
	// zero, because the listing depends on the user.
	RequiresSignIn bool `json:"requires_sign_in,omitempty"`
}

// MCPServerTarget holds the minimal fields needed to probe a single MCP
// server. The health checker receives targets via the servers callback,
// which the caller builds from the in-memory MCPServerCache so that no
// database I/O occurs during probe cycles. It carries no endpoint or
// authentication details — those live on the *mcp.HTTPTransport the checker
// resolves separately via the transportFor callback (see
// NewMCPHealthChecker), so this type only needs to identify the server and
// tell the checker how to label and route around it.
type MCPServerTarget struct {
	// ID is the database ID of the MCP server (used as the sync.Map key and
	// as the lookup key passed to transportFor).
	ID string
	// Name is the display name used in logs and health results.
	Name string
	// Alias is the routing alias used in Prometheus metric labels.
	Alias string
	// Source is the origin of the server definition: "api", "yaml", or "builtin".
	// Built-in servers are skipped during health probes.
	Source string
	// Personal is true for a personal (user scoped) server. No Prometheus
	// series are written for it.
	Personal bool
	// PerUserAuth is true for a server with per-user OAuth (auth type
	// oauth_user). It is probed without a credential.
	PerUserAuth bool
}

// MCPHealthChecker periodically probes registered MCP servers via
// *mcp.HTTPTransport.ListTools and stores the results in memory. All methods
// are safe for concurrent use.
//
// The checker does not speak JSON-RPC or HTTP itself. It resolves each
// target's *mcp.HTTPTransport through the transportFor callback and delegates
// the actual probe to ListTools, which already knows how to negotiate the
// protocol era, run the legacy handshake when needed, and set the required
// headers and _meta for the modern era (docs/mcp-v2.md §2, §4.2) — exactly
// what a health probe needs, including the tool count and latency. This
// keeps auth, SSRF hardening, body-size limiting, and redirect prohibition
// defined in exactly one place (internal/mcp) instead of being duplicated
// here.
//
// Two side effects of reusing ListTools are deliberate, not incidental:
//   - The first health probe of a newly registered server is also that
//     server's first era probe. By the time the proxy path serves its first
//     real request, the era binding is already resolved and cached on the
//     shared *mcp.HTTPTransport (see HTTPTransport.resolveBinding), so that
//     request never pays the probe cost itself.
//   - ListTools always calls Call with the empty SessionScope (tool
//     discovery is not performed on behalf of any one organization — see
//     ListTools's doc), which is the same scope health probing uses. A
//     legacy upstream's warmup handshake therefore runs at most once for
//     that scope's lifetime, shared between health probing and tool
//     discovery, rather than once per probe cycle.
type MCPHealthChecker struct {
	// servers is a callback that returns the current list of probe targets.
	// It is called at the start of every probe cycle so newly added or removed
	// servers are picked up without restarting the checker.
	servers func() []MCPServerTarget
	// transportFor returns the resolved transport for a server ID, or false
	// when the transport cache has no entry yet. Supplied as a callback so
	// this package stays independent of internal/proxy — the same reason the
	// servers callback exists.
	transportFor func(serverID string) (*mcp.HTTPTransport, bool)
	results      sync.Map // serverID -> *MCPServerHealth (replaced atomically)
	interval     time.Duration
	log          *slog.Logger
}

// NewMCPHealthChecker constructs an MCPHealthChecker that calls servers to
// retrieve the current list of targets, resolves each target's transport via
// transportFor, and probes each one at the given interval. interval must be
// positive; the caller is responsible for reading the configured value from
// config.MCPHealthConfig.
func NewMCPHealthChecker(servers func() []MCPServerTarget, transportFor func(serverID string) (*mcp.HTTPTransport, bool), interval time.Duration, log *slog.Logger) *MCPHealthChecker {
	return &MCPHealthChecker{
		servers:      servers,
		transportFor: transportFor,
		interval:     interval,
		log:          log,
	}
}

// GetHealth returns the most recent health state for the server identified by
// serverID. It returns a zero MCPServerHealth with Status "unknown" when the
// server has not yet been probed.
// The returned value is safe to read without further synchronization.
func (c *MCPHealthChecker) GetHealth(serverID string) MCPServerHealth {
	v, ok := c.results.Load(serverID)
	if !ok {
		return MCPServerHealth{ServerID: serverID, Status: "unknown"}
	}
	return *v.(*MCPServerHealth)
}

// GetAllHealth returns a snapshot of health state for every MCP server that
// has been probed at least once. The returned slice is unordered.
func (c *MCPHealthChecker) GetAllHealth() []MCPServerHealth {
	var out []MCPServerHealth
	c.results.Range(func(_, v any) bool {
		h := v.(*MCPServerHealth)
		out = append(out, *h)
		return true
	})
	return out
}

// Start immediately runs a first probe cycle for all current targets and then
// starts a ticker that repeats the cycle at the configured interval. The
// returned function stops the background goroutine and waits for it to exit.
func (c *MCPHealthChecker) Start() func() {
	c.runAll()

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(c.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				c.runAll()
			case <-done:
				return
			}
		}
	}()
	return func() { close(done); wg.Wait() }
}

// maxProbeConcurrency is the maximum number of concurrent health probes run
// during a single cycle. This prevents a large number of registered MCP
// servers from overwhelming the network or the runtime scheduler.
const maxProbeConcurrency = 5

// runAll probes every target returned by the servers callback with bounded
// concurrency (up to maxProbeConcurrency simultaneous probes). After all
// active targets have been probed, health records and Prometheus metrics for
// servers that are no longer present are removed.
func (c *MCPHealthChecker) runAll() {
	targets := c.servers()
	active := make(map[string]struct{}, len(targets))

	sem := make(chan struct{}, maxProbeConcurrency)
	var wg sync.WaitGroup
	for _, t := range targets {
		active[t.ID] = struct{}{}
		if t.Source == "builtin" {
			c.results.Store(t.ID, &MCPServerHealth{
				ServerID: t.ID, ServerName: t.Name, Alias: t.Alias, Personal: t.Personal,
				Status: "healthy", LastCheck: time.Now().UTC().Truncate(time.Second),
			})
			if !t.Personal {
				updateMCPMetrics(t.Name, t.Alias, &MCPServerHealth{Status: "healthy"})
			}
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(target MCPServerTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			c.runOne(target)
		}(t)
	}
	wg.Wait()

	// Remove health records for servers that are no longer in the active set.
	// This keeps the sync.Map and Prometheus metrics consistent with the
	// current server registry without requiring a restart.
	c.results.Range(func(key, value any) bool {
		id := key.(string)
		if _, ok := active[id]; !ok {
			c.results.Delete(key)
			h := value.(*MCPServerHealth)
			if !h.Personal {
				metrics.MCPServerHealthStatus.DeleteLabelValues(h.ServerName, h.Alias)
				metrics.MCPServerHealthLatency.DeleteLabelValues(h.ServerName, h.Alias)
			}
		}
		return true
	})
}

// markProbeFailed records t as unhealthy after a probe that could not finish,
// so that an older healthy result does not stay in place.
func (c *MCPHealthChecker) markProbeFailed(t MCPServerTarget) {
	h := MCPServerHealth{ServerID: t.ID, ServerName: t.Name, Alias: t.Alias, Personal: t.Personal, RequiresSignIn: t.PerUserAuth}
	// The server is described as it is now; what earlier probes measured stays.
	if old, ok := c.results.Load(t.ID); ok {
		prev := old.(*MCPServerHealth)
		h.LatencyMs, h.ToolCount = prev.LatencyMs, prev.ToolCount
	}
	h.Status = "unhealthy"
	h.LastError = "health probe failed"
	h.LastCheck = time.Now().UTC().Truncate(time.Second)
	c.results.Store(t.ID, &h)
	if !t.Personal {
		updateMCPMetrics(t.Name, t.Alias, &h)
	}
}

// runOne resolves t's transport via transportFor and, when found, probes it
// with ListTools, storing the result using copy-on-write to avoid data races
// with concurrent readers.
//
// When transportFor reports no transport for t.ID — a cold start, or a
// server registered between two transport-cache refreshes — this probe cycle
// skips t entirely: no result is stored or updated, and t's existing record
// (if any) is left exactly as it was. A server that has never been probed
// therefore keeps reporting Status "unknown" via GetHealth's zero-value
// fallback, which is deliberately distinct from "unhealthy": VoidLLM has not
// checked it yet, which is not the same claim as having checked it and found
// it broken. The next probe cycle tries again once the transport cache has
// caught up.
func (c *MCPHealthChecker) runOne(t MCPServerTarget) {
	defer recovery.Handle(c.log, "health.mcp_probe", func() { c.markProbeFailed(t) })

	transport, ok := c.transportFor(t.ID)
	if !ok {
		c.log.LogAttrs(context.Background(), slog.LevelDebug, "mcp health probe skipped: transport not cached yet",
			slog.String("server_id", t.ID),
			slog.String("alias", t.Alias),
		)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()

	start := time.Now()
	var listing *mcp.ToolListing
	var err error
	if t.PerUserAuth {
		err = transport.ProbeReachable(ctx)
		listing = &mcp.ToolListing{}
	} else {
		listing, err = transport.ListTools(ctx)
	}
	latencyMs := time.Since(start).Milliseconds()
	if latencyMs == 0 {
		latencyMs = 1
	}

	// Load existing state or seed a zero value so the copy-on-write always
	// starts from a consistent base.
	existing, _ := c.results.LoadOrStore(t.ID, &MCPServerHealth{
		ServerID:   t.ID,
		ServerName: t.Name,
		Alias:      t.Alias,
		Personal:   t.Personal,
		Status:     "unknown",
	})
	old := existing.(*MCPServerHealth)

	updated := *old
	updated.ServerID = t.ID
	updated.ServerName = t.Name
	updated.Alias = t.Alias
	updated.Personal = t.Personal
	updated.RequiresSignIn = t.PerUserAuth
	updated.LastCheck = time.Now().UTC().Truncate(time.Second)

	if err == nil {
		updated.Status = "healthy"
		updated.LatencyMs = latencyMs
		updated.ToolCount = len(listing.Tools)
		updated.LastError = ""
	} else {
		updated.Status = "unhealthy"
		// sanitizeError strips upstream-controlled text; ListTools itself
		// already reduces a JSON-RPC error to its numeric code rather than
		// the upstream's free-form message (see ListTools's doc), so this
		// never has upstream text to strip in the first place — but every
		// other failure returned by ListTools (a transport error, an HTTP
		// status) still goes through the same sanitizer for consistency.
		updated.LastError = sanitizeError(err)
		c.log.LogAttrs(ctx, slog.LevelDebug, "mcp health probe failed",
			slog.String("server_id", t.ID),
			slog.String("alias", t.Alias),
			slog.String("error", updated.LastError),
		)
	}

	c.results.Store(t.ID, &updated)
	if !t.Personal {
		updateMCPMetrics(t.Name, t.Alias, &updated)
	}
}

// updateMCPMetrics refreshes the Prometheus gauges for the given MCP server
// after a probe cycle completes.
func updateMCPMetrics(name, alias string, mh *MCPServerHealth) {
	var statusVal float64
	if mh.Status == "healthy" {
		statusVal = 1
	}
	metrics.MCPServerHealthStatus.WithLabelValues(name, alias).Set(statusVal)

	if mh.LatencyMs > 0 {
		metrics.MCPServerHealthLatency.WithLabelValues(name, alias).Set(float64(mh.LatencyMs) / 1000)
	}
}
