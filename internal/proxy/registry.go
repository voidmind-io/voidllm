// Package proxy implements the LLM proxy core: model registry, request forwarding,
// streaming, and provider adapters.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/dropparams"
	"github.com/voidmind-io/voidllm/internal/modelpattern"
	"github.com/voidmind-io/voidllm/internal/provider"
	"github.com/voidmind-io/voidllm/pkg/sanitize"
)

// ErrModelNotFound is returned when a model name or alias cannot be resolved.
var ErrModelNotFound = errors.New("model not found")

// Deployment holds endpoint-specific configuration for one deployment
// within a multi-deployment model.
type Deployment struct {
	Name            string
	Provider        string
	BaseURL         string
	APIKey          string
	AzureDeployment string
	AzureAPIVersion string
	// GCPProject is the Google Cloud project ID. Required when Provider is "vertex".
	GCPProject string
	// GCPLocation is the Google Cloud region (e.g. "us-central1"). Required when Provider is "vertex".
	GCPLocation string
	// Region is the AWS region. Required when Provider is "bedrock".
	Region string
	// BedrockModelID is the Bedrock model ID, inference profile ID or ARN.
	// Required when Provider is "bedrock".
	BedrockModelID string
	// BedrockAuth is the Bedrock auth mode: "api_key" (or empty) or "iam".
	BedrockAuth string
	// BedrockRoleARN is the optional IAM role assumed in "iam" mode.
	BedrockRoleARN string
	Weight         int
	Priority       int
	// destPrivate is computed once at registry/config load time from the
	// deployment's BaseURL host. It is true when the host is a loopback address
	// (127.0.0.0/8, ::1), a private RFC-1918/ULA address (10/8, 172.16/12,
	// 192.168/16, fc00::/7), a link-local address (169.254/16, fe80::/10), or
	// the literal string "localhost". Named hosts other than "localhost" are
	// classified as non-private (public) because no DNS lookup is performed on
	// the hot path — the conservative default is to anonymize.
	//
	// The flag is immutable after registry load and read concurrently; it must
	// not be mutated after the Deployment is stored in the registry.
	destPrivate bool
	// PIIFilter explicitly enables or disables PII anonymization for requests
	// routed to this deployment. When non-nil it overrides both the model-level
	// PIIFilter and the network-based default (destPrivate). The pointer is
	// treated as immutable after registry load.
	PIIFilter *bool
	// FunctionalProbe overrides the model-level FunctionalProbe for this
	// deployment's functional health probe. Nil inherits the model value. The
	// pointer is treated as immutable after registry load.
	FunctionalProbe *bool
}

// LogValue implements slog.LogValuer to prevent the upstream API key from
// appearing in structured log output.
func (d Deployment) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("name", d.Name),
		slog.String("provider", d.Provider),
		slog.String("base_url", sanitize.URL(d.BaseURL)),
		slog.String("api_key", "[REDACTED]"),
	)
}

// Model holds a fully resolved model configuration ready for proxying.
type Model struct {
	// Name is the registry entry name. For a pattern entry it is the pattern
	// (for example "claude-*"). It is the stable key for routing, circuit
	// breaking, metrics and health, never the client-supplied model id.
	Name     string
	Provider string // "vllm" | "openai" | "anthropic" | "azure" | "ollama" | "custom"
	// "completion", "image", "audio_transcription", or "tts". Defaults to "chat".
	Type             string
	BaseURL          string
	APIKey           string // upstream provider's API key (plaintext, in-memory)
	Aliases          []string
	MaxContextTokens int
	Pricing          config.PricingConfig
	AzureDeployment  string
	AzureAPIVersion  string
	// GCPProject is the Google Cloud project ID. Required when Provider is "vertex".
	GCPProject string
	// GCPLocation is the Google Cloud region (e.g. "us-central1"). Required when Provider is "vertex".
	GCPLocation string
	// Region is the AWS region. Required when Provider is "bedrock".
	Region string
	// BedrockModelID is the Bedrock model ID, inference profile ID or ARN.
	// Required when Provider is "bedrock".
	BedrockModelID string
	// BedrockAuth is the Bedrock auth mode: "api_key" (or empty) or "iam".
	BedrockAuth string
	// BedrockRoleARN is the optional IAM role assumed in "iam" mode.
	BedrockRoleARN string
	// Timeout is the per-model upstream timeout. When non-zero it overrides the
	// global MaxStreamDuration and the context deadline used for non-streaming
	// requests. Zero means use the global default.
	Timeout time.Duration
	// DropParams lists top-level request body parameters removed before the
	// request is forwarded upstream. Normalized (lowercase, sorted, unique).
	DropParams []string
	// MatchPrefix marks the entry as a pattern entry (see IsPattern).
	MatchPrefix bool
	// UpstreamModel is the model id sent upstream. It is set on the per-request
	// copy of a pattern entry to the requested id; empty means Name.
	UpstreamModel string
	// ConcreteName is the concrete model id that served the request, used for
	// usage events and list-price lookups. It is set on the per-request copy
	// of a pattern entry to the requested id; empty means Name.
	ConcreteName string
	// ProbeModel is the concrete model id used for functional health probes of
	// a pattern entry. Empty means no functional probe.
	ProbeModel string
	// RoutingClass is set on a per-request copy of the model when its
	// deployment list was narrowed by endpoint capability. The router keys its
	// round-robin state by model and class, so the narrowed set rotates on its
	// own counter. Empty for the full deployment list.
	RoutingClass string
	// Strategy is the deployment selection strategy used when Deployments is
	// non-empty. Valid values: round-robin, least-latency, weighted, priority.
	Strategy string
	// MaxRetries is the number of times the proxy will retry a failed upstream
	// request across the available deployments. Must be >= 0.
	MaxRetries int
	// FallbackModelName is the canonical name of the fallback target.
	// Empty when no fallback is configured. It holds the configured value
	// whatever the license says: FallbackFor decides whether it is used.
	FallbackModelName string
	// Deployments is the list of backend endpoints for this model. When
	// non-empty, the model-level Provider, BaseURL, and APIKey are ignored
	// in favour of the per-deployment values.
	Deployments []Deployment
	// destPrivate is computed once at registry/config load time from the
	// model's BaseURL host (same rules as Deployment.destPrivate). It is used
	// when Deployments is empty and a single candidate is synthesized from the
	// model's own fields in tryModel. When Deployments is non-empty, the
	// per-deployment destPrivate flags govern PII body selection.
	//
	// The flag is immutable after registry load and must not be mutated
	// after the Model is stored in the registry.
	destPrivate bool
	// PIIFilter explicitly enables or disables PII anonymization for all
	// deployments of this model when no per-deployment PIIFilter is set.
	// When non-nil it overrides the network-based default (destPrivate).
	// A per-deployment PIIFilter takes precedence over this field.
	// The pointer is treated as immutable after registry load.
	PIIFilter *bool
	// FunctionalProbe controls functional health probes for this model. Nil
	// follows the global health_check.functional setting, true probes, false
	// never probes. A per-deployment value takes precedence. The pointer is
	// treated as immutable after registry load.
	FunctionalProbe *bool
}

// IsPattern reports whether the model is a pattern entry: it is marked
// MatchPrefix and its name ends with a single "*". A name that merely contains
// "*" is an exact name.
func (m Model) IsPattern() bool { return m.MatchPrefix && modelpattern.IsValidPattern(m.Name) }

// UpstreamID returns the model id to send upstream: the requested id for a
// resolved pattern entry, otherwise Name.
func (m Model) UpstreamID() string {
	if m.UpstreamModel != "" {
		return m.UpstreamModel
	}
	return m.Name
}

// ConcreteID returns the concrete model id of the request: the requested id
// for a resolved pattern entry, otherwise Name.
func (m Model) ConcreteID() string {
	if m.ConcreteName != "" {
		return m.ConcreteName
	}
	return m.Name
}

// servesPatterns reports whether m can back a pattern entry: its provider and
// every deployment provider take the requested model id as the upstream id.
func (m *Model) servesPatterns() bool {
	if len(m.Deployments) == 0 {
		return modelpattern.AllowedProvider(m.Provider)
	}
	for _, d := range m.Deployments {
		if !modelpattern.AllowedProvider(d.Provider) || d.Provider != m.Deployments[0].Provider {
			return false
		}
	}
	return true
}

// LogValue implements slog.LogValuer to prevent the upstream API key from
// appearing in structured log output.
func (m Model) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("name", m.Name),
		slog.String("provider", m.Provider),
		slog.String("base_url", sanitize.URL(m.BaseURL)),
		slog.String("api_key", "[REDACTED]"),
	)
}

// Registry holds the in-memory model registry and resolves model names/aliases
// for proxy requests. All methods are safe for concurrent use.
type Registry struct {
	mu      sync.RWMutex
	models  map[string]*Model // canonical name → model
	aliases map[string]string // alias → canonical name
	sorted  []*Model          // pre-sorted by name for List()
	// patterns holds the names of servable pattern entries, longest first.
	patterns []string
	// version counts the changes of the model set. Cached expansions are
	// valid for one version only.
	version uint64
	// expMu guards exp. It is never held while mu is held for writing.
	expMu sync.RWMutex
	// exp caches the expansion of the pattern entries.
	exp *expansionCache
	// upstream supplies upstream model lists for pattern entries; may be nil.
	upstream UpstreamModelSource
	// fallbackAllowed reports whether fallback chains may be used right now;
	// nil means always.
	fallbackAllowed func() bool
}

// classifyDestPrivate reports whether the destination host in rawURL is a
// private or loopback address. It returns true when the host is:
//   - the literal string "localhost"
//   - a loopback address (127.0.0.0/8 or ::1)
//   - a private address per net.IP.IsPrivate: RFC-1918 (10/8, 172.16/12,
//     192.168/16) and ULA (fc00::/7)
//   - a link-local unicast address (169.254/16 or fe80::/10)
//
// Named hosts other than "localhost" are classified as non-private (public)
// because no DNS lookup is performed on the hot path. The conservative default
// — anonymize when the classification is uncertain — means unknown named hosts
// are treated as external targets, so PII anonymization applies.
//
// The classification is derived entirely from the literal host string in
// rawURL. It is computed once at registry/config load time and stored on the
// Deployment or Model as an immutable bool so the hot path never re-derives it.
//
// The private-IP detection logic mirrors the SSRF protection in
// internal/mcp/http_transport.go (NewSSRFSafeTransport): both use
// ip.IsLoopback(), ip.IsPrivate(), and ip.IsLinkLocalUnicast() from the
// standard library so the classification is consistent across subsystems.
func classifyDestPrivate(rawURL string) bool {
	if rawURL == "" {
		return false // no URL configured → treat as public
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false // unparseable URL → treat as public
	}
	host := u.Hostname() // strips port
	if host == "" {
		return false
	}
	// Literal "localhost" is always private regardless of /etc/hosts overrides.
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		// Named host other than "localhost": no DNS lookup on the hot path.
		// Classify as public (conservative: anonymize when uncertain).
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// NewRegistry builds a Registry from a slice of ModelConfig values. It returns
// an error if any model name or alias is duplicated, or if an alias collides
// with any model name (including those defined later in the slice).
func NewRegistry(models []config.ModelConfig) (*Registry, error) {
	r := &Registry{
		models:  make(map[string]*Model, len(models)),
		aliases: make(map[string]string),
	}

	// Pass 1: register all canonical names.
	for i := range models {
		mc := &models[i]

		if _, exists := r.models[mc.Name]; exists {
			return nil, fmt.Errorf("duplicate model name %q", mc.Name)
		}

		aliases := make([]string, len(mc.Aliases))
		copy(aliases, mc.Aliases)

		var timeout time.Duration
		if mc.Timeout != "" {
			if d, err := time.ParseDuration(mc.Timeout); err == nil {
				timeout = d
			} else {
				slog.Warn("model: invalid timeout string, ignoring",
					slog.String("model", mc.Name),
					slog.String("timeout", mc.Timeout),
					slog.String("error", err.Error()),
				)
			}
		}

		modelType := mc.Type
		if modelType == "" {
			modelType = "chat"
		}

		dropParams, err := dropparams.Normalize(mc.DropParams)
		if err != nil {
			return nil, fmt.Errorf("model %q: %w", mc.Name, err)
		}

		deployments := make([]Deployment, len(mc.Deployments))
		for i, d := range mc.Deployments {
			depBaseURL := provider.EffectiveBaseURL(d.Provider, d.BaseURL, d.Region)
			deployments[i] = Deployment{
				Name:            d.Name,
				Provider:        d.Provider,
				BaseURL:         depBaseURL,
				APIKey:          d.APIKey,
				AzureDeployment: d.AzureDeployment,
				AzureAPIVersion: d.AzureAPIVersion,
				GCPProject:      d.GCPProject,
				GCPLocation:     d.GCPLocation,
				Region:          d.Region,
				BedrockModelID:  d.BedrockModelID,
				BedrockAuth:     d.BedrockAuth,
				BedrockRoleARN:  d.BedrockRoleARN,
				Weight:          d.Weight,
				Priority:        d.Priority,
				destPrivate:     classifyDestPrivate(depBaseURL),
				PIIFilter:       d.PIIFilter,
				FunctionalProbe: d.FunctionalProbe,
			}
		}

		baseURL := provider.EffectiveBaseURL(mc.Provider, mc.BaseURL, mc.Region)
		m := &Model{
			Name:              mc.Name,
			Provider:          mc.Provider,
			Type:              modelType,
			BaseURL:           baseURL,
			APIKey:            mc.APIKey,
			Aliases:           aliases,
			MaxContextTokens:  mc.MaxContextTokens,
			Pricing:           mc.Pricing,
			AzureDeployment:   mc.AzureDeployment,
			AzureAPIVersion:   mc.AzureAPIVersion,
			GCPProject:        mc.GCPProject,
			GCPLocation:       mc.GCPLocation,
			Region:            mc.Region,
			BedrockModelID:    mc.BedrockModelID,
			BedrockAuth:       mc.BedrockAuth,
			BedrockRoleARN:    mc.BedrockRoleARN,
			Timeout:           timeout,
			DropParams:        dropParams,
			Strategy:          mc.Strategy,
			MaxRetries:        mc.MaxRetries,
			Deployments:       deployments,
			FallbackModelName: mc.Fallback,
			destPrivate:       classifyDestPrivate(baseURL),
			PIIFilter:         mc.PIIFilter,
			FunctionalProbe:   mc.FunctionalProbe,
			ProbeModel:        mc.ProbeModel,
			MatchPrefix:       mc.IsPattern(),
		}
		r.models[mc.Name] = m
	}

	// Pass 2: register all aliases now that every canonical name is known.
	for i := range models {
		mc := &models[i]

		for _, alias := range mc.Aliases {
			if _, exists := r.aliases[alias]; exists {
				return nil, fmt.Errorf("duplicate alias %q", alias)
			}
			if _, exists := r.models[alias]; exists {
				return nil, fmt.Errorf("alias %q collides with model name", alias)
			}
			r.aliases[alias] = mc.Name
		}
	}

	r.rebuildSorted()

	return r, nil
}

// Resolve looks up a model by its canonical name, by an alias, or by the
// longest pattern entry whose prefix the id starts with, in that order. It
// returns a copy of the Model so callers cannot mutate the registry's internal
// state. A pattern match sets UpstreamModel and ConcreteName on the copy to the
// requested id; the id must pass modelpattern.ValidID. Asking for a pattern
// entry by its own name never resolves. ErrModelNotFound (wrapped) is returned
// when no match exists.
func (r *Registry) Resolve(nameOrAlias string) (Model, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if m, ok := r.models[nameOrAlias]; ok {
		if m.IsPattern() {
			return Model{}, fmt.Errorf("resolve %q: %w", nameOrAlias, ErrModelNotFound)
		}
		return copyModel(m), nil
	}
	if canonical, ok := r.aliases[nameOrAlias]; ok {
		if target := r.models[canonical]; !target.IsPattern() {
			return copyModel(target), nil
		}
		return Model{}, fmt.Errorf("resolve %q: %w", nameOrAlias, ErrModelNotFound)
	}
	if pattern, ok := modelpattern.Longest(r.patterns, nameOrAlias); ok {
		res := copyModel(r.models[pattern])
		res.UpstreamModel = nameOrAlias
		res.ConcreteName = nameOrAlias
		return res, nil
	}
	return Model{}, fmt.Errorf("resolve %q: %w", nameOrAlias, ErrModelNotFound)
}

// ResolveConfigured looks up a model by its entry name or alias only. Unlike
// Resolve it never matches a pattern entry, so it answers whether a name is
// already taken by a configured entry or alias.
func (r *Registry) ResolveConfigured(nameOrAlias string) (Model, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if m, ok := r.models[nameOrAlias]; ok {
		return copyModel(m), true
	}
	if canonical, ok := r.aliases[nameOrAlias]; ok {
		return copyModel(r.models[canonical]), true
	}
	return Model{}, false
}

// Entry returns a copy of the registry entry stored under name, which may be a
// pattern entry. Unlike Resolve it does no alias or pattern matching.
func (r *Registry) Entry(name string) (Model, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	m, ok := r.models[name]
	if !ok {
		return Model{}, false
	}
	return copyModel(m), true
}

// IsPatternEntry reports whether name is the name of a registered pattern
// entry that routing serves (a valid pattern name on providers and deployments
// that take the requested id upstream). Anything else is an exact name.
func (r *Registry) IsPatternEntry(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	m, ok := r.models[name]
	return ok && m.IsPattern() && m.servesPatterns()
}

// WarnWildcardNames logs an informational warning for every exact entry whose
// name contains "*". Such a name matches only itself; it is not a pattern
// entry unless it is marked as one.
func (r *Registry) WarnWildcardNames(log *slog.Logger) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, m := range r.sorted {
		if m.IsPattern() && !m.servesPatterns() {
			log.LogAttrs(context.Background(), slog.LevelWarn, "pattern entry is not routable: its provider or deployments cannot take the requested model id upstream, or its deployments use different providers",
				slog.String("model", m.Name),
			)
		}
		if modelpattern.ContainsWildcard(m.Name) && !m.IsPattern() {
			log.LogAttrs(context.Background(), slog.LevelWarn, "model name contains '*' and is an exact name; set match prefix to make it a pattern entry",
				slog.String("model", m.Name),
			)
		}
	}
}

// List returns all registered models sorted by name. Each element is a copy;
// callers may not mutate the registry's internal state through the returned slice.
// Use ListInfo when only public metadata is needed; List is for internal use only.
func (r *Registry) List() []Model {
	r.mu.RLock()
	defer r.mu.RUnlock()

	result := make([]Model, len(r.sorted))
	for i, m := range r.sorted {
		result[i] = copyModel(m)
	}
	return result
}

// ModelInfo holds model metadata safe for external exposure.
// It omits sensitive fields like APIKey and BaseURL. Deployment details
// (including API keys and endpoint URLs) are never included.
type ModelInfo struct {
	Name             string
	Provider         string
	Type             string `json:"type"`
	Aliases          []string
	MaxContextTokens int
	// Strategy is the deployment selection strategy. Empty for single-deployment models.
	Strategy string `json:"strategy,omitempty"`
	// DeploymentCount is the number of configured deployments. Zero for
	// single-deployment models.
	DeploymentCount int `json:"deployment_count,omitempty"`
	// Pattern is true for a wildcard entry such as "claude-*".
	Pattern bool `json:"pattern,omitempty"`
}

// ListInfo returns metadata for all registered models, omitting sensitive fields.
// The returned slice is sorted by name. Use this instead of List() wherever
// the caller does not need BaseURL or APIKey (e.g., the /v1/models endpoint).
func (r *Registry) ListInfo() []ModelInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()

	result := make([]ModelInfo, len(r.sorted))
	for i, m := range r.sorted {
		aliases := make([]string, len(m.Aliases))
		copy(aliases, m.Aliases)
		result[i] = ModelInfo{
			Name:             m.Name,
			Provider:         m.Provider,
			Type:             m.Type,
			Aliases:          aliases,
			MaxContextTokens: m.MaxContextTokens,
			Strategy:         m.Strategy,
			DeploymentCount:  len(m.Deployments),
			Pattern:          m.IsPattern(),
		}
	}
	return result
}

// AddModel adds or replaces a model in the registry and updates aliases and the
// sorted list. If a model with the same name already existed, its old aliases
// are removed before the new ones are registered.
func (r *Registry) AddModel(m Model) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.addModelLocked(m)
}

// ReplaceModel removes the model registered under oldName, together with its
// aliases, and adds m in a single critical section, so concurrent lookups never
// observe the model missing during a rename. When oldName equals m.Name it
// behaves like AddModel.
func (r *Registry) ReplaceModel(oldName string, m Model) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if old, exists := r.models[oldName]; exists && oldName != m.Name {
		for _, alias := range old.Aliases {
			delete(r.aliases, alias)
		}
		delete(r.models, oldName)
	}
	r.addModelLocked(m)
}

// ReplaceAll makes models the complete content of the registry. It changes
// nothing and returns false when the registry changed since version was read
// with Version. Content equal to the current one is kept without raising the
// version, so cached expansions stay valid. The fallback gate and the upstream
// model source are not affected.
func (r *Registry) ReplaceAll(version uint64, models []Model) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.version != version {
		return false
	}

	entries := make(map[string]*Model, len(models))
	aliases := make(map[string]string)
	for _, m := range models {
		entry := newEntry(m)
		entries[entry.Name] = entry
		for _, alias := range entry.Aliases {
			aliases[alias] = entry.Name
		}
	}
	if reflect.DeepEqual(entries, r.models) && reflect.DeepEqual(aliases, r.aliases) {
		return true
	}
	r.models, r.aliases = entries, aliases
	r.rebuildSorted()
	return true
}

// addModelLocked inserts or replaces m. It must be called with r.mu held for writing.
func (r *Registry) addModelLocked(m Model) {
	// Remove aliases belonging to the existing model with this name, if any.
	if old, exists := r.models[m.Name]; exists {
		for _, alias := range old.Aliases {
			delete(r.aliases, alias)
		}
	}

	entry := newEntry(m)
	r.models[m.Name] = entry

	for _, alias := range entry.Aliases {
		r.aliases[alias] = m.Name
	}

	r.rebuildSorted()
}

// newEntry builds the registry entry for m. It shares no slice with m, resolves
// the effective base URLs and classifies the destinations.
func newEntry(m Model) *Model {
	aliases := make([]string, len(m.Aliases))
	copy(aliases, m.Aliases)

	// Re-derive destPrivate from each deployment's BaseURL so that models
	// added via AddModel (e.g. from the Admin API) have the same classification
	// as those loaded from config at startup. PIIFilter is carried over from
	// the caller-supplied Deployment; the pointer is treated as immutable so
	// shallow copying the pointer is safe.
	deployments := make([]Deployment, len(m.Deployments))
	for i, d := range m.Deployments {
		d.BaseURL = provider.EffectiveBaseURL(d.Provider, d.BaseURL, d.Region)
		d.destPrivate = classifyDestPrivate(d.BaseURL)
		deployments[i] = d
	}

	baseURL := provider.EffectiveBaseURL(m.Provider, m.BaseURL, m.Region)
	return &Model{
		Name:              m.Name,
		Provider:          m.Provider,
		Type:              m.Type,
		BaseURL:           baseURL,
		APIKey:            m.APIKey,
		Aliases:           aliases,
		MaxContextTokens:  m.MaxContextTokens,
		Pricing:           m.Pricing,
		AzureDeployment:   m.AzureDeployment,
		AzureAPIVersion:   m.AzureAPIVersion,
		GCPProject:        m.GCPProject,
		GCPLocation:       m.GCPLocation,
		Region:            m.Region,
		BedrockModelID:    m.BedrockModelID,
		BedrockAuth:       m.BedrockAuth,
		BedrockRoleARN:    m.BedrockRoleARN,
		Timeout:           m.Timeout,
		DropParams:        slices.Clone(m.DropParams),
		Strategy:          m.Strategy,
		MaxRetries:        m.MaxRetries,
		Deployments:       deployments,
		FallbackModelName: m.FallbackModelName,
		destPrivate:       classifyDestPrivate(baseURL),
		PIIFilter:         m.PIIFilter,
		FunctionalProbe:   m.FunctionalProbe,
		ProbeModel:        m.ProbeModel,
		MatchPrefix:       m.MatchPrefix,
	}
}

// RemoveModel removes a model by name and all of its aliases from the registry.
// If the model does not exist, RemoveModel is a no-op.
func (r *Registry) RemoveModel(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	m, exists := r.models[name]
	if !exists {
		return
	}

	for _, alias := range m.Aliases {
		delete(r.aliases, alias)
	}
	delete(r.models, name)

	r.rebuildSorted()
}

// SetFallbackGate makes FallbackFor report no fallback while allowed returns
// false. It is asked at every lookup, so a change of the license applies at
// once and the configured fallbacks stay in the registry. allowed must be safe
// for concurrent use and cheap, and must not call back into the Registry.
func (r *Registry) SetFallbackGate(allowed func() bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fallbackAllowed = allowed
}

// AllModels returns copies of every model currently in the registry. The order
// is unspecified. Use this for batch operations such as license-gating rather
// than for serving hot-path requests.
func (r *Registry) AllModels() []Model {
	r.mu.RLock()
	defer r.mu.RUnlock()

	result := make([]Model, 0, len(r.models))
	for _, m := range r.models {
		result = append(result, copyModel(m))
	}
	return result
}

// FallbackFor returns the resolved fallback Model for the given current
// model name (or alias). Returns false if the fallback gate is closed (see
// SetFallbackGate), no fallback is configured, the target does not exist, or
// the target has been visited already in this chain (cycle protection at
// runtime). Every fallback decision goes through it.
func (r *Registry) FallbackFor(currentName string, visited map[string]bool) (Model, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if r.fallbackAllowed != nil && !r.fallbackAllowed() {
		return Model{}, false
	}

	// Resolve current to its canonical entry (handles aliases).
	canonical := currentName
	if alias, ok := r.aliases[currentName]; ok {
		canonical = alias
	}
	m, ok := r.models[canonical]
	if !ok || m.FallbackModelName == "" {
		return Model{}, false
	}

	// Resolve the fallback target.
	targetCanonical := m.FallbackModelName
	if alias, ok := r.aliases[targetCanonical]; ok {
		targetCanonical = alias
	}
	target, ok := r.models[targetCanonical]
	if !ok || target.IsPattern() {
		return Model{}, false
	}
	if visited[target.Name] {
		return Model{}, false // cycle
	}
	return copyModel(target), true
}

// copyModel returns a deep copy of m so callers cannot mutate the registry's
// internal state. Slices (Aliases, DropParams, Deployments) are copied into new backing
// arrays. PIIFilter, FunctionalProbe and their Deployment counterparts are pointer fields treated as
// immutable after registry load, so shallow pointer copies are safe — callers
// must not write through these pointers.
func copyModel(m *Model) Model {
	result := *m
	result.Aliases = make([]string, len(m.Aliases))
	copy(result.Aliases, m.Aliases)
	result.DropParams = slices.Clone(m.DropParams)
	result.Deployments = make([]Deployment, len(m.Deployments))
	copy(result.Deployments, m.Deployments)
	return result
}

// rebuildSorted rebuilds the pre-sorted slice of model pointers from the models map.
// It must be called with r.mu held for writing.
func (r *Registry) rebuildSorted() {
	r.version++
	r.patterns = r.patterns[:0]
	for name, m := range r.models {
		if m.IsPattern() && m.servesPatterns() {
			r.patterns = append(r.patterns, name)
		}
	}
	sort.Slice(r.patterns, func(i, j int) bool {
		if len(r.patterns[i]) != len(r.patterns[j]) {
			return len(r.patterns[i]) > len(r.patterns[j])
		}
		return r.patterns[i] < r.patterns[j]
	})

	r.sorted = make([]*Model, 0, len(r.models))
	for _, m := range r.models {
		r.sorted = append(r.sorted, m)
	}
	sort.Slice(r.sorted, func(i, j int) bool {
		return r.sorted[i].Name < r.sorted[j].Name
	})
}
