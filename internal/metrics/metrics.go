// Package metrics defines application-level Prometheus metrics for VoidLLM.
// All vars are registered with the default Prometheus registry via promauto,
// so they appear automatically on the /metrics endpoint served by the health
// package without any additional wiring.
package metrics

import (
	"database/sql"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// UpstreamRequestsTotal counts requests successfully dispatched to upstream
// providers, partitioned by model name, upstream provider, and the HTTP status
// code returned by the upstream. Requests rejected before the upstream call
// (auth failures, rate limits, model not found, etc.) are not counted here.
var UpstreamRequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "voidllm_upstream_requests_total",
	Help: "Total requests dispatched to upstream providers.",
}, []string{"model", "provider", "status"})

// ProxyDurationSeconds observes the end-to-end wall-clock duration of each
// proxied request in seconds, labelled by model name and whether the response
// was streamed ("true") or buffered ("false").
var ProxyDurationSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "voidllm_proxy_duration_seconds",
	Help:    "Duration of proxied requests in seconds.",
	Buckets: []float64{0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300},
}, []string{"model", "stream"})

// ProxyTTFTSeconds observes the time-to-first-token latency for streaming
// requests in seconds, labelled by model name. Non-streaming requests are not
// recorded here; use ProxyDurationSeconds for those.
var ProxyTTFTSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "voidllm_proxy_ttft_seconds",
	Help:    "Time to first token for streaming requests in seconds.",
	Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10},
}, []string{"model"})

// TokensTotal counts tokens processed by the proxy, partitioned by model name
// and direction: "prompt" for input tokens, "completion" for output tokens,
// "cached_read" for the subset of prompt tokens served from an upstream
// prompt cache, and "cache_write" for prompt tokens written to an upstream
// prompt cache (Anthropic only; always zero for other providers). The
// cached_read and cache_write values are informational subsets already
// included in "prompt" — they are not additional tokens.
var TokensTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "voidllm_tokens_total",
	Help: "Total tokens processed by the proxy.",
}, []string{"model", "direction"})

// ActiveStreams is a gauge tracking the number of currently active streaming
// SSE connections. It is incremented when a streaming goroutine starts and
// decremented when it exits.
var ActiveStreams = promauto.NewGauge(prometheus.GaugeOpts{
	Name: "voidllm_active_streams",
	Help: "Number of currently active streaming connections.",
})

// UpstreamErrorsTotal counts transport-level failures when contacting upstream
// providers (i.e. the HTTP client returned a non-nil error), partitioned by
// model name and provider.
var UpstreamErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "voidllm_upstream_errors_total",
	Help: "Total upstream provider errors.",
}, []string{"model", "provider"})

// RateLimitRejectionsTotal counts requests rejected before being proxied due
// to rate or budget limits, partitioned by scope: "request" for
// requests-per-minute/day limits, "tpm" for tokens-per-minute limits, "token"
// for daily/monthly token budgets and "cost" for daily/monthly cost budgets. A request that exceeds token and cost
// budgets together counts as "token".
var RateLimitRejectionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "voidllm_ratelimit_rejections_total",
	Help: "Total requests rejected by rate limiting.",
}, []string{"scope"})

// BudgetBackendErrorsTotal counts failures of the shared (Redis) budget
// counter backend, partitioned by operation: "check" for a failed budget read
// before a request (the check falls back to the local counters), "snapshot"
// for a failed read of the usage overview, "flush" for a failed write of this
// instance's totals (they are written again with the next flush), "refresh"
// for a failed read of the persisted usage from the database, "start" for
// Redis not answering when the counter started, and "probe" for Redis still
// not answering when an idle degraded counter checked on it.
var BudgetBackendErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "voidllm_budget_backend_errors_total",
	Help: "Total errors of the shared budget counter backend.",
}, []string{"op"})

// CircuitBreakerRejectionsTotal counts requests rejected because the circuit
// breaker for a model is in the open state, partitioned by model name.
var CircuitBreakerRejectionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "voidllm_circuitbreaker_rejections_total",
	Help: "Total requests rejected because the circuit breaker was open.",
}, []string{"model"})

// CacheSize tracks the number of entries in each in-memory cache. The "cache"
// label identifies which cache is being measured: "keys", "models", "access",
// or "aliases". Updated periodically by a background ticker in app.Start.
var CacheSize = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "voidllm_cache_size",
	Help: "Number of entries in each in-memory cache.",
}, []string{"cache"})

// ModelHealthStatus tracks the current health status of each upstream model as
// a gauge value: 1 = healthy, 0.5 = degraded, 0 = unhealthy or unknown.
// The "status" label carries the string status ("healthy", "degraded",
// "unhealthy", "unknown") alongside the numeric value for easy querying.
var ModelHealthStatus = promauto.NewGaugeVec(
	prometheus.GaugeOpts{
		Namespace: "voidllm",
		Name:      "model_health_status",
		Help:      "Current health status of upstream models (1=healthy, 0.5=degraded, 0=unhealthy).",
	},
	[]string{"model", "status"},
)

// ModelHealthLatencySeconds tracks the most recently observed health check
// round-trip latency in seconds, labelled by model name. Updated after each
// successful probe cycle.
var ModelHealthLatencySeconds = promauto.NewGaugeVec(
	prometheus.GaugeOpts{
		Namespace: "voidllm",
		Name:      "model_health_latency_seconds",
		Help:      "Last health check latency in seconds per model.",
	},
	[]string{"model"},
)

// RoutingRetriesTotal counts the number of retry attempts during
// multi-deployment load balancing, partitioned by model name and routing
// strategy. It is incremented each time the proxy abandons a failing
// deployment candidate and moves on to the next one in the ordered list.
var RoutingRetriesTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "voidllm",
	Name:      "routing_retries_total",
	Help:      "Number of upstream retry attempts during load-balanced routing.",
}, []string{"model", "strategy"})

// RateLimitFailoversTotal counts requests that failed over to the next
// deployment candidate because the current one returned HTTP 429, partitioned
// by model name and deployment key. Unlike RoutingRetriesTotal (which also
// fires for 5xx retries), this metric isolates rate-limit-induced failover so
// operators can distinguish "upstream is broken" from "upstream is
// throttling us" without inspecting request content — only the model and
// deployment identifiers are recorded.
var RateLimitFailoversTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "voidllm",
	Name:      "rate_limit_failovers_total",
	Help:      "Number of requests that failed over to another deployment due to HTTP 429.",
}, []string{"model", "deployment"})

// RegisterDBCollectors registers database connection pool metrics against the
// default Prometheus registry. The gauges are implemented as GaugeFuncs that
// read live values from sql.DB.Stats() on each scrape, so they always reflect
// the current pool state without any additional polling.
// Must be called after the database is opened.
func RegisterDBCollectors(sqlDB *sql.DB) {
	prometheus.MustRegister(prometheus.NewGaugeFunc(
		prometheus.GaugeOpts{
			Name: "voidllm_db_open_connections",
			Help: "Number of open database connections.",
		},
		func() float64 { return float64(sqlDB.Stats().OpenConnections) },
	))
	prometheus.MustRegister(prometheus.NewGaugeFunc(
		prometheus.GaugeOpts{
			Name: "voidllm_db_idle_connections",
			Help: "Number of idle database connections.",
		},
		func() float64 { return float64(sqlDB.Stats().Idle) },
	))
	prometheus.MustRegister(prometheus.NewGaugeFunc(
		prometheus.GaugeOpts{
			Name: "voidllm_db_wait_count_total",
			Help: "Total number of connections waited for.",
		},
		func() float64 { return float64(sqlDB.Stats().WaitCount) },
	))
}

// PersonalMCPLabel is the label value that stands in for the server name and
// alias of every personal MCP server in Prometheus series. /metrics is
// unauthenticated, so a personal server's name and alias must never appear in
// it. The value contains a character that no server alias can contain, so it
// can never share a series with a shared server.
const PersonalMCPLabel = "~personal"

// MCPServerLabel returns the metric label value for an MCP server alias:
// PersonalMCPLabel for a personal server, alias otherwise.
func MCPServerLabel(alias string, personal bool) string {
	if personal {
		return PersonalMCPLabel
	}
	return alias
}

// MCPServerHealthStatus tracks the current health status of each registered MCP
// server as a gauge value: 1 = healthy, 0 = unhealthy or unknown.
// Labels: server (server name), alias (server alias).
var MCPServerHealthStatus = promauto.NewGaugeVec(
	prometheus.GaugeOpts{
		Namespace: "voidllm",
		Name:      "mcp_server_health_status",
		Help:      "Current health status of MCP servers (1=healthy, 0=unhealthy).",
	},
	[]string{"server", "alias"},
)

// MCPServerHealthLatency tracks the most recently observed health check
// round-trip latency in seconds, labelled by server name and alias. Updated
// after each successful probe cycle.
var MCPServerHealthLatency = promauto.NewGaugeVec(
	prometheus.GaugeOpts{
		Namespace: "voidllm",
		Name:      "mcp_server_health_latency_seconds",
		Help:      "Last health check latency in seconds per MCP server.",
	},
	[]string{"server", "alias"},
)

// MCPToolCallsTotal counts MCP tool calls proxied to external servers, partitioned
// by server alias, JSON-RPC method name, and call status ("success", "error", or
// "timeout"). The "method" label carries a method name (e.g. "tools/call",
// "resources/read") — validMCPMethods in internal/api/admin/mcp_proxy.go bounds
// it to a fixed set to prevent cardinality explosion — never an individual tool
// name: both call sites populate it with a method, not a tool. It was previously
// misnamed "tool", which claimed a tool-name breakdown ("get_weather", etc.)
// this metric has never actually provided; any alert or dashboard query written
// against a "tool" label value never matched anything and cannot depend on this
// rename, since it was never populated with tool names to begin with.
var MCPToolCallsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "voidllm",
	Name:      "mcp_tool_calls_total",
	Help:      "Total MCP tool calls proxied to external servers.",
}, []string{"server", "method", "status"})

// MCPToolCallDurationSeconds observes the round-trip duration of each proxied
// MCP tool call in seconds, labelled by server alias and JSON-RPC method name.
// The "method" label carries a method name (e.g. "tools/call",
// "resources/read") — never an individual tool name: both call sites (see
// MCPToolCallsTotal's own doc, which shares that call site) populate it with
// a method, not a tool. It was previously misnamed "tool", which claimed a
// tool-name breakdown this metric has never actually provided; any alert or
// dashboard query written against a "tool" label value never matched
// anything and cannot depend on this rename, since it was never populated
// with tool names to begin with.
var MCPToolCallDurationSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Namespace: "voidllm",
	Name:      "mcp_tool_call_duration_seconds",
	Help:      "Duration of proxied MCP tool calls.",
	Buckets:   []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10},
}, []string{"server", "method"})

// MCPTransportErrorsTotal counts transport-level failures when contacting
// external MCP servers (i.e. the HTTP client returned a non-nil error),
// partitioned by server alias and error type.
var MCPTransportErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "voidllm",
	Name:      "mcp_transport_errors_total",
	Help:      "Total MCP transport errors when proxying to external servers.",
}, []string{"server", "error_type"})

// UsageEventsDroppedTotal counts usage events discarded because the database
// rejected the batch even without its hourly rollup. A non-zero rate means
// usage data is being lost.
var UsageEventsDroppedTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "voidllm_usage_events_dropped_total",
	Help: "Usage events dropped after a failed database write.",
})

// UsageRollupFailuresTotal counts usage flushes whose hourly rollup could not
// be written. The events themselves were stored, so usage_events is complete
// while usage_hourly lacks those batches; a non-zero value means the hourly
// aggregates (dashboards) undercount until they are rebuilt from usage_events.
var UsageRollupFailuresTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "voidllm_usage_rollup_failures_total",
	Help: "Usage flushes stored without their hourly rollup (usage_hourly undercounts).",
})

// PII NER metrics. They hold counts and latency only, never content.

// PIINERDurationSeconds observes the time of one model detection call of a
// request, including the cache lookup and the helper round trip.
var PIINERDurationSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
	Namespace: "voidllm",
	Name:      "pii_ner_duration_seconds",
	Help:      "Time spent on model based PII detection per request.",
	Buckets:   []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 5},
})

// PIINERRequestsTotal counts model detection calls by result: ok, error (the
// helper answered with an error or an invalid response) or unavailable (the
// helper could not be reached in time).
var PIINERRequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "voidllm",
	Name:      "pii_ner_requests_total",
	Help:      "Model based PII detection calls by result.",
}, []string{"result"})

// PIINERWaitTotal counts helper calls that found the helper busy, by result:
// waited (the call succeeded after a wait), timed_out (the deadline of the
// request ended the wait) or full (too many calls were already waiting). A wait
// the client canceled, or one that ended in another error, is not counted.
var PIINERWaitTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "voidllm",
	Name:      "pii_ner_wait_total",
	Help:      "Helper calls that had to wait for a busy NER helper, by result.",
}, []string{"result"})

// PIINERCacheTotal counts texts looked up in the NER cache by result: hit or
// miss.
var PIINERCacheTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "voidllm",
	Name:      "pii_ner_cache_total",
	Help:      "NER cache lookups by result.",
}, []string{"result"})

// PIINERHelperRestartsTotal counts restarts of the managed NER helper after an
// unexpected exit.
var PIINERHelperRestartsTotal = promauto.NewCounter(prometheus.CounterOpts{
	Namespace: "voidllm",
	Name:      "pii_ner_helper_restarts_total",
	Help:      "Restarts of the managed NER helper process.",
})

// PIINERUp is 1 while the managed NER helper is ready and 0 otherwise.
var PIINERUp = promauto.NewGauge(prometheus.GaugeOpts{
	Namespace: "voidllm",
	Name:      "pii_ner_up",
	Help:      "1 when the managed NER helper is ready, 0 otherwise.",
})

// PIIDetectionsTotal counts the PII values replaced in forwarded requests by
// category. It has no org, team or model label, so its cardinality is bounded
// by the fixed set of categories. It holds counts only.
var PIIDetectionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "voidllm",
	Name:      "pii_detections_total",
	Help:      "PII values replaced in forwarded requests by type.",
}, []string{"type"})

// PIIRequestsTotal counts requests that PII anonymization applied to by
// result: masked (forwarded with at least one value replaced), clean
// (forwarded with nothing to replace) or blocked (refused by the PII policy
// with a 422 or 503).
var PIIRequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "voidllm",
	Name:      "pii_requests_total",
	Help:      "Requests the PII filter applied to, by result.",
}, []string{"result"})

// PIIRollupFailuresTotal counts batches of PII detection counts that could not
// be written to pii_usage_hourly. The usage tables are not affected; the
// statistics lack those counts.
var PIIRollupFailuresTotal = promauto.NewCounter(prometheus.CounterOpts{
	Namespace: "voidllm",
	Name:      "pii_rollup_failures_total",
	Help:      "PII detection count batches not written to pii_usage_hourly.",
})

// Code Mode metrics

// CodeModeExecutionsTotal counts Code Mode script executions by outcome.
var CodeModeExecutionsTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Namespace: "voidllm",
		Name:      "code_mode_executions_total",
		Help:      "Total Code Mode script executions by status.",
	},
	[]string{"status"}, // "success", "error", "timeout", "oom"
)

// CodeModeExecutionDurationSeconds observes the total wall-clock duration of
// Code Mode executions, including time spent on tool calls.
var CodeModeExecutionDurationSeconds = promauto.NewHistogram(
	prometheus.HistogramOpts{
		Namespace: "voidllm",
		Name:      "code_mode_execution_duration_seconds",
		Help:      "Code Mode total execution time including tool calls.",
		Buckets:   []float64{0.1, 0.5, 1, 2, 5, 10, 30},
	},
)

// CodeModeToolCallsPerExecution observes the number of MCP tool calls made
// within a single Code Mode execution.
var CodeModeToolCallsPerExecution = promauto.NewHistogram(
	prometheus.HistogramOpts{
		Namespace: "voidllm",
		Name:      "code_mode_tool_calls_per_execution",
		Help:      "Number of MCP tool calls per Code Mode execution.",
		Buckets:   []float64{1, 2, 3, 5, 10, 20, 50},
	},
)

// CodeModePoolAvailable tracks the number of idle QJS runtimes in the pool.
var CodeModePoolAvailable = promauto.NewGauge(
	prometheus.GaugeOpts{
		Namespace: "voidllm",
		Name:      "code_mode_pool_available",
		Help:      "Number of available QJS runtimes in the Code Mode pool.",
	},
)

// RegisterUsageCollector registers the usage buffer depth metric against the
// default Prometheus registry. The gauge is implemented as a GaugeFunc that
// reads the current channel length on each scrape.
// Must be called after the usage logger is constructed.
func RegisterUsageCollector(logger interface{ BufferLen() int }) {
	prometheus.MustRegister(prometheus.NewGaugeFunc(
		prometheus.GaugeOpts{
			Name: "voidllm_usage_buffer_depth",
			Help: "Number of events buffered in the usage logger.",
		},
		func() float64 { return float64(logger.BufferLen()) },
	))
}
