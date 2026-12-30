// Package health implements periodic upstream model health monitoring.
// It probes registered models at three configurable levels and exposes the
// results via GetHealth / GetAllHealth for the admin API and Prometheus metrics.
package health

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/metrics"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/internal/recovery"
)

// probeLevel identifies which probe produced a result so that the correct
// field on ModelHealth can be updated.
type probeLevel int

const (
	levelHealth probeLevel = iota
	levelModels
	levelFunctional
)

// probeTimeout is the per-request context deadline for all probe types.
const probeTimeout = 10 * time.Second

// probeTarget holds the endpoint-specific fields needed to execute a single
// probe. For single-deployment models key equals the model name; for
// multi-deployment models key is "modelName/deploymentName".
type probeTarget struct {
	// key is the sync.Map key and the Prometheus label value. It equals
	// modelName for single-deployment models or "modelName/deploymentName"
	// for each deployment within a multi-deployment model.
	key             string
	modelName       string
	provider        string
	baseURL         string
	apiKey          string
	modelType       string
	azureDeployment string
	azureAPIVersion string
	// gcpProject is the Google Cloud project ID. Non-empty only for provider "vertex".
	gcpProject string
	// gcpLocation is the Google Cloud region. Non-empty only for provider "vertex".
	gcpLocation string
	// region is the AWS region. Non-empty only for provider "bedrock".
	region string
	// bedrockModelID is the Bedrock model ID. Non-empty only for provider "bedrock".
	bedrockModelID string
	// bedrockAuth is the Bedrock auth mode. Non-empty only for provider "bedrock".
	bedrockAuth string
	// bedrockRoleARN is the optional IAM role assumed in "iam" mode.
	bedrockRoleARN string
	// pattern is true for a wildcard model entry. It has no concrete model id
	// of its own, so functional probes need functionalModel.
	pattern bool
	// functionalModel is the concrete model id functional probes of a pattern
	// entry send. Empty means the functional probe is skipped.
	functionalModel string
	// functionalDisabled is true when the effective functional_probe flag of
	// this target is false. The functional probe is then skipped with
	// ErrProbeNotApplicable so no billable request is sent.
	functionalDisabled bool
	// deployment is true for a deployment of a multi-deployment model.
	deployment bool
	// deploymentName is the name of that deployment, which can be empty. It
	// lets runOne find the live target again.
	deploymentName string
}

// functionalProbeDisabled reports whether the effective functional_probe flag
// is false. A deployment value overrides the model value; nil at both levels
// follows the global setting, which is the master switch and is applied by the
// scheduler (the functional level only runs when it is enabled).
func functionalProbeDisabled(model, deployment *bool) bool {
	if deployment != nil {
		return !*deployment
	}
	if model != nil {
		return !*model
	}
	return false
}

// asProbeTarget converts t to the exported ProbeTarget shape that
// BuildProbeRequest accepts. key and modelType are Checker-internal
// dispatch/labelling fields with no bearing on request construction and are
// intentionally not carried over.
func (t probeTarget) asProbeTarget() ProbeTarget {
	return ProbeTarget{
		ModelName:       t.modelName,
		Provider:        t.provider,
		BaseURL:         t.baseURL,
		APIKey:          t.apiKey,
		AzureDeployment: t.azureDeployment,
		AzureAPIVersion: t.azureAPIVersion,
		GCPProject:      t.gcpProject,
		GCPLocation:     t.gcpLocation,
		Region:          t.region,
		BedrockModelID:  t.bedrockModelID,
		BedrockAuth:     t.bedrockAuth,
		BedrockRoleARN:  t.bedrockRoleARN,
	}
}

// ModelHealth holds the most recent health state for a single upstream model.
type ModelHealth struct {
	// ModelName is the canonical registry name of the model.
	ModelName string `json:"name"`
	// Status is the overall health classification derived from all enabled
	// probe results: "healthy", "degraded", "unhealthy", or "unknown".
	Status string `json:"status"`
	// LastCheck is the UTC timestamp of the most recent probe cycle.
	LastCheck time.Time `json:"last_check"`
	// LastError is derived from HealthError, ModelsError, and FunctionalError
	// using the same health > models > functional priority as Status, for
	// consumers that display a single error value. It is empty when every
	// enabled and applicable probe is currently passing. Prefer HealthError,
	// ModelsError, and FunctionalError when it matters which probe produced
	// the message.
	LastError string `json:"last_error,omitempty"`
	// LatencyMs is the round-trip time of the most recent successful probe
	// in milliseconds. Zero when no probe has succeeded yet.
	LatencyMs int64 `json:"latency_ms"`
	// samples holds the last successful latency per probe level, indexed by
	// probeLevel. LatencyMs is derived from it, so retiring one level drops
	// only that level's sample.
	samples [3]latencySample
	// HealthOK is nil when the health probe is disabled; otherwise it reflects
	// whether the last GET / probe could reach the server.
	HealthOK *bool `json:"health_ok"`
	// ModelsOK is nil when the models probe is disabled; otherwise it reflects
	// whether the last GET /models probe returned a 2xx response.
	ModelsOK *bool `json:"models_ok"`
	// FunctionalOK is nil when the functional probe is disabled; otherwise it
	// reflects whether the last POST /chat/completions probe returned a 2xx
	// response.
	FunctionalOK *bool `json:"functional_ok"`
	// HealthError holds the sanitized error from the most recent health
	// probe. It is empty when the probe is disabled, has not yet run, or
	// last succeeded.
	HealthError string `json:"health_error,omitempty"`
	// ModelsError holds the sanitized error from the most recent models
	// probe. It is empty when the probe is disabled, not applicable to the
	// target's provider, has not yet run, or last succeeded.
	ModelsError string `json:"models_error,omitempty"`
	// FunctionalError holds the sanitized error from the most recent
	// functional probe. It is empty when the probe is disabled, not
	// applicable to the target's model type, has not yet run, or last
	// succeeded.
	FunctionalError string `json:"functional_error,omitempty"`
}

// Checker periodically probes all models registered in the proxy.Registry at
// up to three configurable levels and stores the results in memory. All methods
// are safe for concurrent use.
//
// results is a sync.Map so that GetHealth and GetAllHealth stay lock-free on
// the request hot path. mu protects only the load-copy-mutate-store sequence
// in runOne: up to three probe levels (health, models, functional) run on
// independent tickers and can race to update the same key, and without
// serialization one level's Store can silently overwrite a concurrent
// update from another level (a lost update, not a data race — copying the
// struct before mutating already prevents the latter). Readers never take
// mu: runOne stores a value only once it is fully populated, so whether a
// reader loads before or after a concurrent write it always observes a
// complete, internally consistent *ModelHealth.
type Checker struct {
	registry *proxy.Registry
	results  sync.Map // map[string]*ModelHealth — keyed by probeTarget.key, replaced atomically
	// mu serializes the read-modify-write sequence in runOne across
	// concurrently running probe levels. It is never held during network
	// I/O (execProbe) and is never taken by readers (GetHealth,
	// GetAllHealth) — see the Checker doc comment.
	mu     sync.Mutex
	cfg    config.HealthCheckConfig
	client *http.Client
	log    *slog.Logger
	// signer signs Bedrock IAM probe requests; nil makes such probes fail.
	signer proxy.BedrockSigner
}

// SetSigner configures the signer used for Bedrock models with bedrock_auth
// "iam". It must be called before Start.
func (c *Checker) SetSigner(signer proxy.BedrockSigner) {
	c.signer = signer
}

// NewChecker constructs a Checker that will probe the models in registry
// according to cfg. The http.Client used for probes relies on per-request
// context timeouts (probeTimeout) and does not follow redirects.
func NewChecker(registry *proxy.Registry, cfg config.HealthCheckConfig, log *slog.Logger) *Checker {
	return &Checker{
		registry: registry,
		cfg:      cfg,
		client: &http.Client{
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				TLSHandshakeTimeout: 10 * time.Second,
				IdleConnTimeout:     90 * time.Second,
			},
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		log: log,
	}
}

// GetHealth returns the most recent health state for the given key. For
// single-deployment models key is the model name; for a specific deployment
// within a multi-deployment model key is "modelName/deploymentName". It
// returns nil and false when the target has not yet been probed.
// The returned pointer is safe to read without further synchronization —
// stored values are never mutated after being placed in the map. This holds
// even though writers serialize on Checker.mu: GetHealth intentionally does
// not acquire it, since the map only ever holds fully-formed snapshots.
func (c *Checker) GetHealth(key string) (*ModelHealth, bool) {
	v, ok := c.results.Load(key)
	if !ok {
		return nil, false
	}
	return v.(*ModelHealth), true
}

// GetAllHealth returns a snapshot of health state for every probe target that
// has been probed at least once. For models with multiple deployments each
// deployment appears as a separate entry. The returned slice is unordered.
func (c *Checker) GetAllHealth() []ModelHealth {
	var result []ModelHealth
	c.results.Range(func(_, v any) bool {
		mh := v.(*ModelHealth)
		result = append(result, *mh)
		return true
	})
	return result
}

// Start launches the enabled probe tickers. It immediately runs a first probe
// cycle for all models before waiting for the first tick interval. The returned
// function stops all tickers and waits for their goroutines to exit.
func (c *Checker) Start() func() {
	var stopFuncs []func()

	if c.cfg.Health.Enabled {
		c.runAll(levelHealth)
		stopFuncs = append(stopFuncs, c.startTicker(c.cfg.Health.Interval, func() {
			c.runAll(levelHealth)
		}))
	}

	if c.cfg.Models.Enabled {
		c.runAll(levelModels)
		stopFuncs = append(stopFuncs, c.startTicker(c.cfg.Models.Interval, func() {
			c.runAll(levelModels)
		}))
	}

	if c.cfg.Functional.Enabled {
		c.runAll(levelFunctional)
		stopFuncs = append(stopFuncs, c.startTicker(c.cfg.Functional.Interval, func() {
			c.runAll(levelFunctional)
		}))
	}

	return func() {
		for _, stop := range stopFuncs {
			stop()
		}
	}
}

// deploymentKey returns the sync.Map and Prometheus label key for a probe
// target. It mirrors router.DeploymentKey to avoid an import cycle: health
// imports proxy, router imports health, so health must not import router.
// For single-deployment models the key is the model name. For a deployment
// within a multi-deployment model the key is "modelName/deploymentName".
func deploymentKey(modelName, deploymentName string) string {
	if deploymentName == modelName {
		return modelName
	}
	return modelName + "/" + deploymentName
}

// runAll executes the probe identified by level for every probe target derived
// from the registry. Single-deployment models produce one target keyed by the
// model name; multi-deployment models produce one target per deployment keyed
// by "modelName/deploymentName".
func (c *Checker) runAll(level probeLevel) {
	models := c.pruneRemoved()
	for _, m := range models {
		if len(m.Deployments) == 0 {
			// Single-deployment: probe using model-level fields.
			t := probeTarget{
				key:             m.Name,
				modelName:       m.Name,
				provider:        m.Provider,
				baseURL:         m.BaseURL,
				apiKey:          m.APIKey,
				modelType:       m.Type,
				azureDeployment: m.AzureDeployment,
				azureAPIVersion: m.AzureAPIVersion,
				gcpProject:      m.GCPProject,
				gcpLocation:     m.GCPLocation,
				region:          m.Region,
				bedrockModelID:  m.BedrockModelID,
				bedrockAuth:     m.BedrockAuth,
				bedrockRoleARN:  m.BedrockRoleARN,
				pattern:         m.IsPattern(),
				functionalModel: m.ProbeModel,

				functionalDisabled: functionalProbeDisabled(m.FunctionalProbe, nil),
			}
			c.runOne(t, level)
			continue
		}
		// Multi-deployment: one goroutine per deployment.
		for _, d := range m.Deployments {
			t := probeTarget{
				key:             deploymentKey(m.Name, d.Name),
				deployment:      true,
				deploymentName:  d.Name,
				modelName:       m.Name,
				provider:        d.Provider,
				baseURL:         d.BaseURL,
				apiKey:          d.APIKey,
				modelType:       m.Type,
				azureDeployment: d.AzureDeployment,
				azureAPIVersion: d.AzureAPIVersion,
				gcpProject:      d.GCPProject,
				gcpLocation:     d.GCPLocation,
				region:          d.Region,
				bedrockModelID:  d.BedrockModelID,
				bedrockAuth:     d.BedrockAuth,
				bedrockRoleARN:  d.BedrockRoleARN,
				pattern:         m.IsPattern(),
				functionalModel: m.ProbeModel,

				functionalDisabled: functionalProbeDisabled(m.FunctionalProbe, d.FunctionalProbe),
			}
			c.runOne(t, level)
		}
	}
}

// pruneRemoved drops the results and metric series of targets that are no
// longer in the registry and returns the current models.
func (c *Checker) pruneRemoved() []proxy.Model {
	c.mu.Lock()
	defer c.mu.Unlock()

	models := c.registry.List()
	keys := make(map[string]struct{}, len(models))
	for _, m := range models {
		if len(m.Deployments) == 0 {
			keys[m.Name] = struct{}{}
			continue
		}
		for _, d := range m.Deployments {
			keys[deploymentKey(m.Name, d.Name)] = struct{}{}
		}
	}
	c.results.Range(func(k, _ any) bool {
		key := k.(string)
		if _, ok := keys[key]; !ok {
			c.results.Delete(key)
			deleteMetrics(key)
		}
		return true
	})
	return models
}

// registered reports whether the model or deployment of t is still in the
// registry.
func (c *Checker) registered(t probeTarget) bool {
	m, ok := c.registry.Entry(t.modelName)
	if !ok {
		return false
	}
	if !t.deployment {
		return len(m.Deployments) == 0
	}
	return slices.ContainsFunc(m.Deployments, func(d proxy.Deployment) bool {
		return d.Name == t.deploymentName
	})
}

// functionalDisabledNow re-resolves the effective functional_probe flag of t
// from the live registry. It returns true when the flag is now false, so an
// admin change made during a probe pass stops the remaining billable requests.
// A target that is no longer in the registry keeps the flag it was built with.
func (c *Checker) functionalDisabledNow(t probeTarget) bool {
	m, ok := c.registry.Entry(t.modelName)
	if !ok {
		return false
	}
	if !t.deployment {
		return functionalProbeDisabled(m.FunctionalProbe, nil)
	}
	for _, d := range m.Deployments {
		if d.Name == t.deploymentName {
			return functionalProbeDisabled(m.FunctionalProbe, d.FunctionalProbe)
		}
	}
	return false
}

// latencySample is one successful probe latency and when it was taken.
type latencySample struct {
	ms int64
	at time.Time
}

// routingLatency returns the most recent positive latency sample over all
// levels, or 0 when none is left, which latency-based routing treats as no data.
func routingLatency(mh *ModelHealth) int64 {
	var best latencySample
	for _, s := range mh.samples {
		if s.ms > 0 && (best.ms == 0 || s.at.After(best.at)) {
			best = s
		}
	}
	return best.ms
}

// runOne executes a single probe for the given target at the given level and
// atomically replaces the stored ModelHealth using copy-on-write. A target
// that left the registry is neither probed nor stored.
func (c *Checker) runOne(t probeTarget, level probeLevel) {
	// The other targets of the round are still probed.
	defer recovery.Handle(c.log, "health.model_probe", func() { c.markProbeFailed(t, level) })

	if !c.registered(t) {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()

	if level == levelFunctional && !t.functionalDisabled && c.functionalDisabledNow(t) {
		t.functionalDisabled = true
	}

	latencyMs, err := execProbe(ctx, c.client, c.signer, t, level)

	// From here on we only touch in-memory state — no network I/O — so hold
	// mu for the remainder of the function. Health, models, and functional
	// probes run on independent tickers and can reach this point for the
	// same key concurrently; without the lock, two levels could both load
	// the same old snapshot and the second Store would silently discard the
	// first level's update (a lost update). Copy-on-write alone prevents a
	// data race on the struct fields, but not this lost-update race between
	// levels — mu is what serializes the load-copy-mutate-store sequence.
	c.mu.Lock()
	defer c.mu.Unlock()

	// The target may have been removed while it was probed.
	if !c.registered(t) {
		return
	}

	// Load existing or create a zero value to copy from.
	existing, _ := c.results.LoadOrStore(t.key, &ModelHealth{ModelName: t.key, Status: "unknown"})
	old := existing.(*ModelHealth)

	// Copy-on-write: mutate the copy, then store atomically, so a concurrent
	// reader that already holds the old pointer (see GetHealth) never
	// observes a partially-updated struct.
	updated := *old
	updated.LastCheck = time.Now().UTC().Truncate(time.Second)

	if errors.Is(err, ErrProbeNotApplicable) {
		// This probe has no meaningful equivalent for the target's provider
		// or model type (e.g. a models-list probe against Gemini, or a
		// functional probe against an image model). Leave the level's field
		// nil — deriveStatus already treats nil as "not checked" — rather
		// than recording a success that never actually ran, or a failure
		// that would wrongly drag the status to degraded/unhealthy. Also
		// clear the level's own error field: a probe that just became
		// not-applicable (e.g. after a model type edit) must not keep
		// displaying a stale failure from when it was still applicable.
		//
		// levelHealth never appears here: probeHealth pings the bare server
		// root directly and never routes through BuildProbeRequest, so it
		// can never return ErrProbeNotApplicable.
		switch level {
		case levelModels:
			updated.ModelsOK = nil
			updated.ModelsError = ""
		case levelFunctional:
			updated.FunctionalOK = nil
			updated.FunctionalError = ""
		}
		// A level that stopped applying must not leave a frozen latency
		// behind for latency-based routing; the other levels keep theirs.
		updated.samples[level] = latencySample{}
		updated.LatencyMs = routingLatency(&updated)
		updated.LastError = deriveLastError(&updated)
		updated.Status = deriveStatus(&updated)
		c.results.Store(t.key, &updated)
		updateMetrics(t.key, &updated)
		return
	}

	ok := err == nil
	var sanitized string
	if ok {
		updated.samples[level] = latencySample{ms: latencyMs, at: time.Now()}
		updated.LatencyMs = routingLatency(&updated)
	} else {
		sanitized = sanitizeError(err)
		c.log.LogAttrs(ctx, slog.LevelDebug, "health probe failed",
			slog.String("key", t.key),
			slog.String("error", sanitized),
		)
	}

	// Each level owns its own error field. Assigning sanitized (empty on
	// success) here, rather than sharing one field across levels, ensures a
	// successful run of one probe never wipes a genuine failure recorded by
	// another.
	switch level {
	case levelHealth:
		updated.HealthOK = &ok
		updated.HealthError = sanitized
	case levelModels:
		updated.ModelsOK = &ok
		updated.ModelsError = sanitized
	case levelFunctional:
		updated.FunctionalOK = &ok
		updated.FunctionalError = sanitized
	}

	updated.LastError = deriveLastError(&updated)
	updated.Status = deriveStatus(&updated)
	c.results.Store(t.key, &updated)

	updateMetrics(t.key, &updated)
}

// markProbeFailed stores t as unhealthy, checked now, after a probe at level
// failed without a result. A target that left the registry is not stored.
func (c *Checker) markProbeFailed(t probeTarget, level probeLevel) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.registered(t) {
		return
	}

	updated := ModelHealth{ModelName: t.key}
	if old, ok := c.results.Load(t.key); ok {
		updated = *old.(*ModelHealth)
	}
	failed, reason := false, "health probe failed"
	switch level {
	case levelHealth:
		updated.HealthOK, updated.HealthError = &failed, reason
	case levelModels:
		updated.ModelsOK, updated.ModelsError = &failed, reason
	case levelFunctional:
		updated.FunctionalOK, updated.FunctionalError = &failed, reason
	}
	updated.LastCheck = time.Now().UTC().Truncate(time.Second)
	updated.LastError = deriveLastError(&updated)
	updated.Status = deriveStatus(&updated)
	c.results.Store(t.key, &updated)
	updateMetrics(t.key, &updated)
}

// execProbe dispatches to the appropriate probe function for the given level.
func execProbe(ctx context.Context, client *http.Client, signer proxy.BedrockSigner, t probeTarget, level probeLevel) (int64, error) {
	switch level {
	case levelHealth:
		return probeHealth(ctx, client, t)
	case levelModels:
		return probeModels(ctx, client, signer, t)
	case levelFunctional:
		return probeFunctional(ctx, client, signer, t)
	default:
		return 0, fmt.Errorf("unknown probe level %d", level)
	}
}

// upstreamHTTPStatusPattern extracts the numeric HTTP status from every
// error message format an upstream-status failure can currently reach
// sanitizeError under, across both probe paths sanitizeError serves:
//
//   - "http %d" (checker.go's own doProbeRequest, the LLM proxy's
//     models-list/functional probes) — matched by the literal "http" branch.
//   - "upstream returned HTTP %d[ with JSON-RPC error %d| with no valid
//     JSON-RPC result]" (internal/mcp: doCall, and legacyClientDialect.Warmup
//     via Call's "warmup: %w"/"session could not be re-established after
//     retry: %v" wrapping) — matched by the "returned HTTP" branch.
//   - "unexpected server/discover status %d" / "unexpected initialize status
//     %d" (internal/mcp/probe.go's probeEra/probeLegacy, reached via Call's
//     "resolve protocol era: %w" wrapping when era detection itself gets a
//     status neither branch recognizes, e.g. every request — including the
//     probe — failing auth) — matched by the "unexpected ... status" branch.
//
// The third branch is deliberately anchored to the exact "unexpected KNOWN-
// METHOD status" phrasing probe.go uses, rather than a bare "status \d+",
// so a future, unrelated error message that happens to contain the word
// "status" followed by some other three-digit number is never misread as an
// HTTP status here.
//
// Same-line alternation, rather than three separate regexps each re-run
// against the full message, keeps this to one pass; MustCompile panics only
// on a malformed pattern, which is a startup-time programming error, not a
// runtime input this function ever needs to recover from.
var upstreamHTTPStatusPattern = regexp.MustCompile(`(?:^http |upstream returned HTTP |unexpected (?:server/discover|initialize) status )(\d{3})\b`)

// jsonRPCErrorCodePattern extracts the numeric JSON-RPC error code from
// legacyClientDialect.Warmup's "... with JSON-RPC error %d" suffix (see
// upstreamHTTPStatusPattern's doc). Unlike the upstream's own free-form
// JSON-RPC error MESSAGE — deliberately never embedded in any error string
// that reaches this function (docs/mcp-v2.md §11.2/§11.5) — the numeric code
// alone identifies no content and is safe to surface alongside the HTTP
// status.
var jsonRPCErrorCodePattern = regexp.MustCompile(`JSON-RPC error (-?\d+)`)

// sanitizeError converts a raw error message to a safe, low-information string
// that does not expose internal URLs, IP addresses, or stack details.
func sanitizeError(err error) string {
	if errors.Is(err, ErrBedrockCredentials) {
		return ErrBedrockCredentials.Error()
	}
	msg := err.Error()
	if strings.Contains(msg, "connection refused") {
		return "connection refused"
	}
	if strings.Contains(msg, "connection reset") {
		return "connection reset"
	}
	if strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded") {
		return "request timeout"
	}
	if strings.Contains(msg, "no such host") {
		return "dns resolution failed"
	}
	if strings.Contains(msg, "tls") || strings.Contains(msg, "certificate") {
		return "tls error"
	}
	if m := upstreamHTTPStatusPattern.FindStringSubmatch(msg); m != nil {
		// Only the numeric status (and, if present, the numeric JSON-RPC
		// code) ever leaves this function — never msg itself, which may carry
		// upstream-controlled text elsewhere in the string (e.g. a wrapped
		// "legacy warmup: initialize: ..." prefix) even though the specific
		// upstreamHTTPStatusPattern branch that matched carries none.
		out := "http " + m[1]
		if rpc := jsonRPCErrorCodePattern.FindStringSubmatch(msg); rpc != nil {
			out += " (json-rpc " + rpc[1] + ")"
		}
		return out
	}
	return "probe failed"
}

// serverRoot extracts the scheme + host from a base URL, stripping any path
// like "/v1". This gives us the actual server root for health pings.
func serverRoot(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil {
		return strings.TrimRight(baseURL, "/")
	}
	return u.Scheme + "://" + u.Host
}

// probeHealth performs a GET to the target's server root. Any HTTP response —
// even 4xx or 5xx — is treated as success because receiving a response means
// the server is reachable. Only connection-level errors (refused, timeout,
// DNS failure) indicate an unhealthy host. The request carries no credential:
// the server root is not the address the provider key was entered for.
func probeHealth(ctx context.Context, client *http.Client, t probeTarget) (int64, error) {
	rawURL := serverRoot(t.baseURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}

	start := time.Now()
	resp, err := client.Do(req)
	latencyMs := time.Since(start).Milliseconds()
	if latencyMs == 0 {
		latencyMs = 1 // sub-millisecond response, show as 1ms rather than 0
	}
	if err != nil {
		return 0, fmt.Errorf("connection failed: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	// Any HTTP response means the server is reachable — healthy.
	return latencyMs, nil
}

// probeModels performs a GET to the provider's model-listing endpoint (built
// by BuildProbeRequest, provider-aware) and returns success on any 2xx HTTP
// response. It returns ErrProbeNotApplicable for providers whose adapter has
// no meaningful model-listing endpoint (azure, vertex, gemini) — see
// BuildProbeRequest's doc for the full rationale.
func probeModels(ctx context.Context, client *http.Client, signer proxy.BedrockSigner, t probeTarget) (int64, error) {
	return probeWithIntent(ctx, client, signer, IntentModelsList, t)
}

// probeFunctional dispatches to the appropriate functional probe based on the
// target's model type. A target with functional_probe disabled is skipped
// first. Image, audio_transcription, and tts models are skipped
// (ErrProbeNotApplicable) because they are too expensive or require special
// binary input to probe meaningfully.
func probeFunctional(ctx context.Context, client *http.Client, signer proxy.BedrockSigner, t probeTarget) (int64, error) {
	if t.functionalDisabled {
		return 0, ErrProbeNotApplicable
	}
	if t.pattern {
		// A pattern entry has no concrete model to call. Without a probe
		// model the functional probe is skipped, never sent with the pattern
		// as the model id.
		if t.functionalModel == "" {
			return 0, ErrProbeNotApplicable
		}
		t.modelName = t.functionalModel
	}
	switch t.modelType {
	case "embedding":
		return probeWithIntent(ctx, client, signer, IntentEmbeddings, t)
	case "reranking", "image", "audio_transcription", "tts":
		// Skip — incompatible endpoint or too expensive to probe.
		return 0, ErrProbeNotApplicable
	default: // "chat", "completion", ""
		return probeWithIntent(ctx, client, signer, IntentChat, t)
	}
}

// probeWithIntent builds a provider-aware probe request for intent via
// BuildProbeRequest and executes it, returning ErrProbeNotApplicable
// unchanged so callers (probeFunctional, runOne) can distinguish "skipped"
// from "failed".
func probeWithIntent(ctx context.Context, client *http.Client, signer proxy.BedrockSigner, intent ProbeIntent, t probeTarget) (int64, error) {
	req, err := BuildProbeRequest(ctx, intent, t.asProbeTarget())
	if err != nil {
		if errors.Is(err, ErrProbeNotApplicable) {
			return 0, err
		}
		return 0, fmt.Errorf("build request: %w", err)
	}
	if signErr := SignProbeRequest(ctx, signer, req, t.asProbeTarget()); signErr != nil {
		return 0, signErr
	}
	return doProbeRequest(client, req)
}

// doProbeRequest executes req and returns success on any 2xx HTTP response.
// It is shared by every probe that treats "2xx" as the pass/fail boundary
// (models-list, functional chat, functional embeddings).
func doProbeRequest(client *http.Client, req *http.Request) (int64, error) {
	start := time.Now()
	resp, err := client.Do(req)
	latencyMs := time.Since(start).Milliseconds()
	if err != nil {
		return 0, fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("http %d", resp.StatusCode)
	}
	return latencyMs, nil
}

// deriveLastError picks the single error message to expose as LastError for
// consumers that show one value. It follows the same precedence as
// deriveStatus: a failed reachability probe outranks a failed models probe,
// which outranks a failed functional probe, so the reported message always
// describes the most severe current failure. It returns an empty string when
// every enabled and applicable probe is passing.
func deriveLastError(h *ModelHealth) string {
	if h.HealthError != "" {
		return h.HealthError
	}
	if h.ModelsError != "" {
		return h.ModelsError
	}
	return h.FunctionalError
}

// deriveStatus computes the overall status from the individual probe results.
func deriveStatus(h *ModelHealth) string {
	// If the health (reachability) probe was checked and failed → unhealthy.
	if h.HealthOK != nil && !*h.HealthOK {
		return "unhealthy"
	}
	// If any checked probe failed → degraded.
	if (h.ModelsOK != nil && !*h.ModelsOK) || (h.FunctionalOK != nil && !*h.FunctionalOK) {
		return "degraded"
	}
	// If at least one probe was checked and all passed → healthy.
	if h.HealthOK != nil || h.ModelsOK != nil || h.FunctionalOK != nil {
		return "healthy"
	}
	return "unknown"
}

// healthStatuses are the values of the status label of the health gauge.
var healthStatuses = [...]string{"healthy", "degraded", "unhealthy", "unknown"}

// updateMetrics refreshes the Prometheus gauges for the given key after a
// probe cycle completes. All status label values are reset to zero before
// setting the current status to avoid stale time series.
func updateMetrics(key string, mh *ModelHealth) {
	// Reset all status labels to avoid stale series from previous status values.
	for _, s := range healthStatuses {
		metrics.ModelHealthStatus.WithLabelValues(key, s).Set(0)
	}

	var val float64
	switch mh.Status {
	case "healthy":
		val = 1
	case "degraded":
		val = 0.5
	default: // "unhealthy" or "unknown"
		val = 0
	}
	metrics.ModelHealthStatus.WithLabelValues(key, mh.Status).Set(val)

	if mh.LatencyMs <= 0 {
		metrics.ModelHealthLatencySeconds.DeleteLabelValues(key)
	} else {
		metrics.ModelHealthLatencySeconds.WithLabelValues(key).Set(float64(mh.LatencyMs) / 1000)
	}
}

// deleteMetrics removes the Prometheus series of the given key.
func deleteMetrics(key string) {
	for _, s := range healthStatuses {
		metrics.ModelHealthStatus.DeleteLabelValues(key, s)
	}
	metrics.ModelHealthLatencySeconds.DeleteLabelValues(key)
}

// startTicker runs fn on the given interval and returns a stop function that
// signals the goroutine to exit and waits for it to finish.
func (c *Checker) startTicker(interval time.Duration, fn func()) func() {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				fn()
			case <-done:
				return
			}
		}
	}()
	return func() { close(done); wg.Wait() }
}
