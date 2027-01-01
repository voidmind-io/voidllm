package admin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/dropparams"
	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/modelpattern"
	"github.com/voidmind-io/voidllm/internal/provider"
	"github.com/voidmind-io/voidllm/internal/proxy"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
	"github.com/voidmind-io/voidllm/pkg/crypto"
	"github.com/voidmind-io/voidllm/pkg/sanitize"
)

// createModelRequest is the JSON body accepted by CreateModel.
type createModelRequest struct {
	Name             string  `json:"name"`
	Provider         string  `json:"provider"`
	Type             string  `json:"type"`
	BaseURL          string  `json:"base_url"`
	APIKey           string  `json:"api_key,omitempty"`
	MaxContextTokens int     `json:"max_context_tokens"`
	InputPricePer1M  float64 `json:"input_price_per_1m"`
	OutputPricePer1M float64 `json:"output_price_per_1m"`
	// CachedInputPricePer1M is the price per million cached-read prompt
	// tokens. Omit or pass 0 to fall back to InputPricePer1M for that bucket.
	CachedInputPricePer1M float64 `json:"cached_input_price_per_1m,omitempty"`
	// CacheWritePricePer1M is the price per million cache-write prompt
	// tokens (Anthropic only). Omit or pass 0 to fall back to InputPricePer1M.
	CacheWritePricePer1M float64 `json:"cache_write_price_per_1m,omitempty"`
	AzureDeployment      string  `json:"azure_deployment,omitempty"`
	AzureAPIVersion      string  `json:"azure_api_version,omitempty"`
	// GCPProject is the Google Cloud project ID. Required when provider is "vertex".
	GCPProject string `json:"gcp_project,omitempty"`
	// GCPLocation is the Google Cloud region (e.g. "us-central1"). Required when provider is "vertex".
	GCPLocation string `json:"gcp_location,omitempty"`
	// Region is the AWS region (e.g. "eu-central-1"). Required when provider is "bedrock".
	Region string `json:"region,omitempty"`
	// BedrockModelID is the Bedrock model ID, inference profile ID or ARN. Required when provider is "bedrock".
	BedrockModelID string `json:"bedrock_model_id,omitempty"`
	// BedrockAuth selects the Bedrock auth mode: "api_key" (default) or "iam".
	BedrockAuth string `json:"bedrock_auth,omitempty"`
	// BedrockRoleARN is an optional IAM role to assume. Only valid with bedrock_auth "iam".
	BedrockRoleARN string `json:"bedrock_role_arn,omitempty"`
	// Aliases are optional short names that resolve to this model in proxy requests.
	Aliases []string `json:"aliases"`
	// Timeout is the per-model upstream timeout as a Go duration string (e.g. "30s",
	// "2m"). When non-empty it overrides the global stream/response timeout for
	// this model. Omit or pass an empty string to use the global default.
	Timeout string `json:"timeout,omitempty"`
	// DropParams lists request parameters removed from the request body before
	// it is forwarded upstream (e.g. ["temperature", "top_p", "top_k"]). Allowed
	// values: temperature, top_p, top_k, frequency_penalty, presence_penalty,
	// seed, stop, logit_bias, logprobs, top_logprobs, n, parallel_tool_calls.
	DropParams []string `json:"drop_params"`
	// Strategy is the load balancing strategy used when multiple deployments are
	// configured. Valid values: "round-robin", "weighted", "priority". Omit or
	// pass an empty string for single-deployment (legacy) mode.
	Strategy string `json:"strategy,omitempty"`
	// MaxRetries is the maximum number of deployments to attempt before returning
	// an error. 0 means try all available deployments.
	MaxRetries int `json:"max_retries,omitempty"`
	// FallbackModelName is the name of the model to try if all deployments of
	// this model are unavailable. Requires an Enterprise license with the
	// fallback_chains feature. Leave empty to disable fallback.
	FallbackModelName string `json:"fallback_model_name,omitempty"`
	// PIIFilter explicitly enables or disables the PII filter for requests
	// routed to this model. When omitted the network-level default is used.
	// Pass true to force the filter on, false to force it off.
	PIIFilter *bool `json:"pii_filter,omitempty"`
	// FunctionalProbe controls functional health probes (real, billable
	// requests) for this model. Omit to follow the global health check
	// setting; true probes, false never probes.
	FunctionalProbe *bool `json:"functional_probe,omitempty"`
	// ProbeModel is the concrete model id used for functional health probes of
	// a pattern entry (a name ending with "*"). It must match the pattern.
	// Only valid for pattern entries.
	ProbeModel string `json:"probe_model,omitempty"`
	// MatchPrefix makes the model a pattern entry: its name must end with a
	// single "*" and it serves every requested model id with that prefix.
	MatchPrefix bool `json:"match_prefix,omitempty"`
}

// updateModelRequest is the JSON body accepted by UpdateModel.
// All fields are optional; a nil pointer means the field is left unchanged.
type updateModelRequest struct {
	Name             *string  `json:"name"`
	Provider         *string  `json:"provider"`
	Type             *string  `json:"type"`
	BaseURL          *string  `json:"base_url"`
	APIKey           *string  `json:"api_key"`
	MaxContextTokens *int     `json:"max_context_tokens"`
	InputPricePer1M  *float64 `json:"input_price_per_1m"`
	OutputPricePer1M *float64 `json:"output_price_per_1m"`
	// CachedInputPricePer1M, when non-nil, replaces the stored cached-read
	// price. 0 means "no cache discount": cached reads are then billed at the
	// base input rate, the same effective result as leaving the price unset.
	CachedInputPricePer1M *float64 `json:"cached_input_price_per_1m"`
	// CacheWritePricePer1M, when non-nil, replaces the stored cache-write
	// price. 0 behaves like CachedInputPricePer1M: cache writes fall back to
	// the base input rate.
	CacheWritePricePer1M *float64 `json:"cache_write_price_per_1m"`
	AzureDeployment      *string  `json:"azure_deployment"`
	AzureAPIVersion      *string  `json:"azure_api_version"`
	// GCPProject, when non-nil, replaces the Google Cloud project ID.
	GCPProject *string `json:"gcp_project"`
	// GCPLocation, when non-nil, replaces the Google Cloud region.
	GCPLocation *string `json:"gcp_location"`
	// Region, when non-nil, replaces the AWS region.
	Region *string `json:"region"`
	// BedrockModelID, when non-nil, replaces the Bedrock model ID.
	BedrockModelID *string `json:"bedrock_model_id"`
	// BedrockAuth, when non-nil, replaces the Bedrock auth mode.
	BedrockAuth *string `json:"bedrock_auth"`
	// BedrockRoleARN, when non-nil, replaces the Bedrock role ARN. An empty
	// string unsets it.
	BedrockRoleARN *string `json:"bedrock_role_arn"`
	// Aliases, when non-nil, replaces the full set of aliases for the model.
	// Pass an empty slice to remove all aliases.
	Aliases *[]string `json:"aliases"`
	// Timeout, when non-nil, replaces the per-model timeout. Pass a pointer to
	// an empty string to clear the timeout and revert to the global default.
	Timeout *string `json:"timeout"`
	// DropParams, when non-nil, replaces the list of request parameters removed
	// before forwarding. Pass an empty list to clear it.
	DropParams *[]string `json:"drop_params"`
	// Strategy, when non-nil, replaces the load balancing strategy. Pass a
	// pointer to an empty string to revert to single-deployment mode.
	Strategy *string `json:"strategy"`
	// MaxRetries, when non-nil, replaces the maximum deployment retry count.
	MaxRetries *int `json:"max_retries"`
	// FallbackModelName, when non-nil, replaces the fallback model. Pass a
	// pointer to an empty string to clear the fallback. Requires Enterprise
	// license with the fallback_chains feature when setting a non-empty value.
	FallbackModelName *string `json:"fallback_model_name"`
	// PIIFilter, when non-nil, replaces the PII filter override for this
	// model. Pass true to force the filter on, false to force it off, or
	// omit the field entirely to leave the existing setting unchanged.
	// Send the JSON key with a null value to clear the override and revert to
	// the network-level default (NULL in the DB).
	PIIFilter *bool `json:"pii_filter"`
	// FunctionalProbe, when non-nil, replaces the functional health probe
	// override. true probes, false never probes. Omit the field to leave it
	// unchanged; send null to clear it and follow the global setting.
	FunctionalProbe *bool `json:"functional_probe" extensions:"x-nullable"`
	// ProbeModel, when non-nil, replaces the probe model of a pattern entry.
	// Pass a pointer to an empty string to clear it.
	ProbeModel *string `json:"probe_model"`
	// MatchPrefix, when non-nil, turns the pattern flag on or off. The name
	// must end with a single "*" while it is on.
	MatchPrefix *bool `json:"match_prefix"`
}

// parsePIIFilterField inspects raw JSON bytes to determine how the pii_filter
// key was supplied. It returns (present=false, isNull=false) when the key is
// absent — the caller must not change the stored value. It returns
// (present=true, isNull=true) when the key exists with a JSON null value —
// the caller must clear the column to NULL. It returns (present=true,
// isNull=false) when the key holds a concrete bool — the caller must write
// that bool value. Standard JSON null bytes.Equal is used; no need for
// constant-time comparison on a non-secret value.
func parsePIIFilterField(body []byte) (present bool, isNull bool) {
	return parseTriStateField(body, "pii_filter")
}

// parseTriStateField reports how the named nullable-bool key was supplied in
// the raw JSON body, with the same semantics as parsePIIFilterField.
func parseTriStateField(body []byte, key string) (present bool, isNull bool) {
	var raw map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(body, &raw); err != nil {
		return false, false
	}
	v, ok := raw[key]
	if !ok {
		return false, false
	}
	// encoding/json and sonic both represent JSON null as the four bytes "null".
	return true, string(v) == "null"
}

// modelResponse is the JSON representation of a model returned by the API.
// It omits the encrypted API key; the plaintext is never returned after creation.
type modelResponse struct {
	ID               string  `json:"id"`
	Name             string  `json:"name"`
	Provider         string  `json:"provider"`
	Type             string  `json:"type"`
	BaseURL          string  `json:"base_url"`
	MaxContextTokens int     `json:"max_context_tokens"`
	InputPricePer1M  float64 `json:"input_price_per_1m"`
	OutputPricePer1M float64 `json:"output_price_per_1m"`
	// CachedInputPricePer1M is the price per million cached-read prompt
	// tokens. 0 means not configured.
	CachedInputPricePer1M float64 `json:"cached_input_price_per_1m,omitempty"`
	// CacheWritePricePer1M is the price per million cache-write prompt
	// tokens (Anthropic only). 0 means not configured.
	CacheWritePricePer1M float64 `json:"cache_write_price_per_1m,omitempty"`
	AzureDeployment      string  `json:"azure_deployment,omitempty"`
	AzureAPIVersion      string  `json:"azure_api_version,omitempty"`
	// GCPProject is the Google Cloud project ID. Non-empty only for provider "vertex".
	GCPProject string `json:"gcp_project,omitempty"`
	// GCPLocation is the Google Cloud region. Non-empty only for provider "vertex".
	GCPLocation string `json:"gcp_location,omitempty"`
	// Region is the AWS region. Non-empty only for provider "bedrock".
	Region string `json:"region,omitempty"`
	// BedrockModelID is the Bedrock model ID. Non-empty only for provider "bedrock".
	BedrockModelID string `json:"bedrock_model_id,omitempty"`
	// BedrockAuth is the Bedrock auth mode. Non-empty only for provider "bedrock".
	BedrockAuth string `json:"bedrock_auth,omitempty"`
	// BedrockRoleARN is the optional IAM role. Non-empty only for provider "bedrock" with iam auth.
	BedrockRoleARN string `json:"bedrock_role_arn,omitempty"`
	IsActive       bool   `json:"is_active"`
	Source         string `json:"source"`
	// InConfigFile is true for a model with source "yaml" whose name is in the
	// voidllm.yaml this instance was started with. Such a model is created
	// again at the next start when it is deleted.
	InConfigFile bool     `json:"in_config_file"`
	Aliases      []string `json:"aliases"`
	// Timeout is the per-model upstream timeout (e.g. "30s", "2m").
	// An empty string means the global default is used.
	Timeout string `json:"timeout,omitempty"`
	// DropParams lists request parameters removed from the request body before
	// it is forwarded upstream. Always an array; empty when none are configured.
	DropParams []string `json:"drop_params"`
	// Strategy is the load balancing strategy used when multiple deployments
	// are configured (e.g. "round-robin", "weighted", "priority"). An empty
	// string means single-deployment (legacy) mode.
	Strategy string `json:"strategy,omitempty"`
	// MaxRetries is the maximum number of deployments to attempt before
	// returning an error. 0 means try all available deployments.
	MaxRetries int `json:"max_retries,omitempty"`
	// FallbackModelName is the name of the fallback model, or empty when none
	// is configured.
	FallbackModelName string `json:"fallback_model_name,omitempty"`
	// PIIFilter is the per-model PII filter override. Nil means the
	// network-level default is used; true forces the filter on; false off.
	PIIFilter *bool `json:"pii_filter,omitempty"`
	// FunctionalProbe is the per-model functional health probe override. Nil
	// follows the global setting; true probes; false never probes.
	FunctionalProbe *bool `json:"functional_probe,omitempty"`
	// IsPattern is true for a pattern entry (match_prefix with a name ending in
	// "*") that serves every model id starting with the text before the "*".
	IsPattern bool `json:"is_pattern"`
	// MatchPrefix is the stored pattern flag.
	MatchPrefix bool `json:"match_prefix"`
	// ProbeModel is the concrete model id used for functional health probes of
	// a pattern entry. Empty when none is set.
	ProbeModel string `json:"probe_model,omitempty"`
	// HasAPIKey is true when an upstream API key is stored for the model. The
	// key itself is never returned.
	HasAPIKey bool `json:"has_api_key"`
	// Deployments contains the model's deployment entries when present.
	Deployments []deploymentResponse `json:"deployments,omitempty"`
	CreatedAt   string               `json:"created_at"`
	UpdatedAt   string               `json:"updated_at"`
}

// paginatedModelsResponse wraps a page of models with pagination metadata.
type paginatedModelsResponse struct {
	Data    []modelResponse `json:"data"`
	HasMore bool            `json:"has_more"`
	Cursor  string          `json:"next_cursor,omitempty"`
}

// validModelTypes is the canonical set of supported model type values.
var validModelTypes = map[string]bool{
	"chat":                true,
	"embedding":           true,
	"reranking":           true,
	"completion":          true,
	"image":               true,
	"audio_transcription": true,
	"tts":                 true,
}

// testClient is the shared HTTP client used by TestModelConnection.
// Redirects are disabled to prevent redirect-based SSRF bypass; the caller
// receives the first response as-is regardless of its Location header.
var testClient = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// modelToResponse converts a db.Model to its API wire representation.
// fallbackName is the resolved canonical name of the fallback model; pass an
// empty string when the model has no fallback or the caller has not resolved it.
func (h *Handler) modelToResponse(m *db.Model, fallbackName string) modelResponse {
	aliases := []string{}
	if m.Aliases != "" {
		aliases = strings.Split(m.Aliases, ",")
	}
	modelType := m.ModelType
	if modelType == "" {
		modelType = "chat"
	}
	dropParams := m.DropParams
	if dropParams == nil {
		dropParams = []string{}
	}
	_, named := h.ConfigFileModels[m.Name]
	return modelResponse{
		InConfigFile:          named && m.Source == "yaml",
		ID:                    m.ID,
		Name:                  m.Name,
		Provider:              m.Provider,
		Type:                  modelType,
		BaseURL:               m.BaseURL,
		MaxContextTokens:      m.MaxContextTokens,
		InputPricePer1M:       m.InputPricePer1M,
		OutputPricePer1M:      m.OutputPricePer1M,
		CachedInputPricePer1M: db.Float64Value(m.CachedInputPricePer1M),
		CacheWritePricePer1M:  db.Float64Value(m.CacheWritePricePer1M),
		AzureDeployment:       m.AzureDeployment,
		AzureAPIVersion:       m.AzureAPIVersion,
		GCPProject:            m.GCPProject,
		GCPLocation:           m.GCPLocation,
		Region:                m.Region,
		BedrockModelID:        m.BedrockModelID,
		BedrockAuth:           bedrockAuthForProvider(m.Provider, m.BedrockAuth),
		BedrockRoleARN:        m.BedrockRoleARN,
		IsActive:              m.IsActive,
		Source:                m.Source,
		Aliases:               aliases,
		Timeout:               m.Timeout,
		DropParams:            dropParams,
		Strategy:              m.Strategy,
		MaxRetries:            m.MaxRetries,
		FallbackModelName:     fallbackName,
		PIIFilter:             m.PIIFilter,
		FunctionalProbe:       m.FunctionalProbe,
		IsPattern:             m.MatchPrefix && modelpattern.IsValidPattern(m.Name),
		MatchPrefix:           m.MatchPrefix,
		ProbeModel:            m.ProbeModel,
		HasAPIKey:             m.APIKeyEncrypted != nil,
		CreatedAt:             db.CanonicalTimestamp(m.CreatedAt),
		UpdatedAt:             db.CanonicalTimestamp(m.UpdatedAt),
	}
}

// reloadModelsBestEffort asks the in-process loader to rebuild the registry
// from the database so it converges after a failed incremental update. A nil
// ReloadModels is a no-op; failures are logged only.
func (h *Handler) reloadModelsBestEffort(ctx context.Context, op string) {
	if h.ReloadModels == nil {
		return
	}
	if err := h.ReloadModels(ctx); err != nil {
		h.Log.ErrorContext(ctx, op+": reload models", slog.String("error", err.Error()))
	}
}

// registryModel builds the live registry entry for a database model, including
// strategy, retry count and active deployments with decrypted keys, exactly as
// the startup load does. apiKeyPlaintext is the decrypted model-level key (empty
// when none); fallbackName is the resolved fallback model name (empty when none).
func (h *Handler) registryModel(ctx context.Context, m *db.Model, apiKeyPlaintext, fallbackName string) (proxy.Model, error) {
	return proxy.ModelFromDB(ctx, h.DB, h.EncryptionKey, m, apiKeyPlaintext, fallbackName, h.Log)
}

// validateAndJoinAliases validates the provided alias slice and returns the
// comma-separated string suitable for storage. It checks for empty values,
// commas within individual aliases, intra-list duplicates, and conflicts with
// any name or alias already present in the registry (excluding excludeName, so
// that an update can keep its own existing aliases without false conflicts).
// It also queries the database to catch inactive models whose names would
// conflict when they are later reactivated.
// On the first violation it returns an empty string and a non-empty error
// message suitable for a 400 response. On success it returns the joined string
// and an empty message; an empty slice yields an empty string.
func (h *Handler) validateAndJoinAliases(ctx context.Context, aliases []string, excludeName string) (string, string) {
	if len(aliases) == 0 {
		return "", ""
	}
	seen := make(map[string]struct{}, len(aliases))
	cleaned := make([]string, 0, len(aliases))
	for _, a := range aliases {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if strings.Contains(a, ",") {
			return "", "alias must not contain a comma: " + a
		}
		if _, dup := seen[a]; dup {
			return "", "duplicate alias: " + a
		}
		seen[a] = struct{}{}
		// Allow the alias if it resolves only to the model being updated.
		if modelpattern.ContainsWildcard(a) {
			return "", "alias must not contain \"*\": " + a
		}
		if resolved, found := h.Registry.ResolveConfigured(a); found && resolved.Name != excludeName {
			return "", "alias conflicts with existing model or alias: " + a
		}
		// Also check the DB for inactive models with this name so that
		// reactivating them later does not produce a conflict.
		if dbModel, err := h.DB.GetModelByName(ctx, a); err == nil && dbModel.Name != excludeName {
			return "", "alias conflicts with existing model name: " + a
		}
		cleaned = append(cleaned, a)
	}
	return strings.Join(cleaned, ","), ""
}

// hasNonBlank reports whether any element of values is not blank.
func hasNonBlank(values []string) bool {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// validateModelPattern checks the pattern rules of a model entry and returns
// a message suitable for a 400 response, or an empty string when the entry is
// valid. A pattern entry (matchPrefix) needs a name ending with a single "*"
// and must run on providers that take the requested model id as the upstream
// id (not bedrock or azure) with all deployments on one provider. It carries no
// aliases, and an optional probe model must match the pattern. probe_model is
// not valid on an exact entry. A name containing "*" without matchPrefix is
// only accepted when legacyName is true (an existing exact name). providerName
// may be empty in deployment mode, where the endpoints live on deployments
// listed in deploymentProviders.
func validateModelPattern(name string, matchPrefix, legacyName bool, providerName, probeModel string, hasAliases bool, deploymentProviders []string) string {
	if !matchPrefix {
		if modelpattern.ContainsWildcard(name) && !legacyName {
			return "name: a name containing \"*\" needs match_prefix true and a single trailing \"*\" such as \"claude-*\""
		}
		if probeModel != "" {
			return "probe_model is only valid for a pattern entry (match_prefix)"
		}
		return ""
	}
	if err := modelpattern.Validate(name); err != nil || !modelpattern.IsPattern(name) {
		return "name: match_prefix needs a name ending with a single \"*\" such as \"claude-*\", using letters, digits and . _ : / @ -"
	}
	if hasAliases {
		return "a pattern entry cannot have aliases"
	}
	if providerName != "" && !modelpattern.AllowedProvider(providerName) {
		return "provider " + providerName + " cannot back a pattern entry; its upstream model id is not the requested id"
	}
	for _, dp := range deploymentProviders {
		if !modelpattern.AllowedProvider(dp) {
			return "deployment provider " + dp + " cannot back a pattern entry; its upstream model id is not the requested id"
		}
		if dp != deploymentProviders[0] {
			return "all deployments of a pattern entry must use the same provider"
		}
	}
	if probeModel != "" && !modelpattern.Match(name, probeModel) {
		return "probe_model must be a model id that matches " + name
	}
	return ""
}

// patternUpdate is the outcome of validating the pattern rules of an update.
type patternUpdate struct {
	// msg is a 400 message; empty when the update is valid.
	msg string
	// conflict is a 409 message; empty when there is none.
	conflict string
	// matchPrefix is the pattern flag the model has after the update.
	matchPrefix bool
	// clearProbe is true when the stored probe model must be cleared because
	// the model is no longer a pattern entry.
	clearProbe bool
}

// validateUpdatedPattern applies validateModelPattern to the model as it will
// look after the update: the merged name, pattern flag, provider, aliases,
// probe model and, in deployment mode, the providers of its stored
// deployments. A model that becomes a pattern entry must not be the fallback
// target of another model. A non-nil error is a storage failure.
func (h *Handler) validateUpdatedPattern(ctx context.Context, existing *db.Model, req *updateModelRequest, effectiveStrategy string) (patternUpdate, error) {
	name := existing.Name
	if req.Name != nil {
		name = *req.Name
	}
	matchPrefix := existing.MatchPrefix
	if req.MatchPrefix != nil {
		matchPrefix = *req.MatchPrefix
	}
	providerName := existing.Provider
	if req.Provider != nil {
		providerName = *req.Provider
	}
	probe := existing.ProbeModel
	if req.ProbeModel != nil {
		probe = *req.ProbeModel
	}
	out := patternUpdate{matchPrefix: matchPrefix}
	if !matchPrefix && req.ProbeModel == nil && probe != "" {
		probe = ""
		out.clearProbe = true
	}
	hasAliases := existing.Aliases != ""
	if req.Aliases != nil {
		hasAliases = hasNonBlank(*req.Aliases)
	}
	var depProviders []string
	if effectiveStrategy != "" {
		providerName = ""
		if matchPrefix {
			deps, err := h.DB.ListDeployments(ctx, existing.ID)
			if err != nil {
				return out, fmt.Errorf("list deployments: %w", err)
			}
			for i := range deps {
				depProviders = append(depProviders, deps[i].Provider)
			}
		}
	}
	legacyName := name == existing.Name
	out.msg = validateModelPattern(name, matchPrefix, legacyName, providerName, probe, hasAliases, depProviders)
	if out.msg == "" && matchPrefix && (!existing.MatchPrefix || name != existing.Name) {
		target, err := h.DB.IsFallbackTarget(ctx, existing.ID)
		if err != nil {
			return out, err
		}
		if target {
			out.conflict = "this model is the fallback target of another model and cannot become a pattern entry"
		}
	}
	return out, nil
}

// fallbackTargetIsPattern reports whether the fallback target with the given ID
// is a pattern entry.
func (h *Handler) fallbackTargetIsPattern(ctx context.Context, targetID string) (bool, error) {
	target, err := h.DB.GetModel(ctx, targetID)
	if err != nil {
		return false, fmt.Errorf("get fallback target: %w", err)
	}
	return target.MatchPrefix && modelpattern.IsValidPattern(target.Name), nil
}

// modelAAD returns the additional authenticated data used when encrypting or
// decrypting a model's upstream API key. The model ID is used as AAD because
// it is immutable — renames do not require re-encryption of the stored key.
func modelAAD(id string) []byte {
	return []byte("model:" + id)
}

// upstreamTarget holds the stored fields of a model or deployment that decide
// where its upstream API key is sent.
type upstreamTarget struct {
	provider, baseURL, region string
}

// destination returns the address t points to.
func (t upstreamTarget) destination() provider.Destination {
	return provider.NewDestination(t.provider, t.baseURL, t.region)
}

// apply returns t with the non-nil request fields applied.
func (t upstreamTarget) apply(providerName, baseURL, region *string) upstreamTarget {
	if providerName != nil {
		t.provider = *providerName
	}
	if baseURL != nil {
		t.baseURL = *baseURL
	}
	if region != nil {
		t.region = *region
	}
	return t
}

// apiKeyRequiredMessage is the response to a change of destination that leaves
// a stored API key without a decision about it.
const apiKeyRequiredMessage = "the api_key has to be entered again when the provider or the address, " +
	"including its path, changes: send it as api_key, or send an empty api_key to remove the stored one"

// upstreamPathForbidden lists what a value that becomes part of the upstream
// URL path must not contain, so that it stays a single path segment below the
// configured address. Control characters and the value "." are refused too.
var upstreamPathForbidden = []string{"/", `\`, "?", "#", "%", ".."}

// validateUpstreamPathFields returns a non-empty error message when one of the
// request values that become part of the upstream URL path holds a character
// that is not allowed there. A nil value is a field the request does not set.
// Stored values are not checked, so existing entries can still be edited.
func validateUpstreamPathFields(azureDeployment, gcpProject, gcpLocation *string) string {
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"azure_deployment", azureDeployment},
		{"gcp_project", gcpProject},
		{"gcp_location", gcpLocation},
	} {
		if field.value == nil {
			continue
		}
		v := *field.value
		forbidden := func(s string) bool { return strings.Contains(v, s) }
		if v == "." || strings.ContainsFunc(v, unicode.IsControl) ||
			slices.ContainsFunc(upstreamPathForbidden, forbidden) {
			return field.name + ` must not contain / \ ? # % .. or control characters, and must not be "."`
		}
	}
	return ""
}

// guardKeyDestination applies the rule that a stored upstream API key belongs
// to the destination it was entered for to a partial update. stored is the row
// as read, keyStored whether it holds a key, and providerName, baseURL, region
// and apiKey are the request fields (nil when absent).
//
// refused is true when the update changes the destination of a stored key
// without an api_key field. Otherwise the returned guard, nil when the update
// touches neither the destination nor the key, must be passed to the database
// so that the decision still holds at the time of the write.
func guardKeyDestination(stored upstreamTarget, keyStored bool, providerName, baseURL, region, apiKey *string) (guard *db.DestinationGuard, refused bool) {
	writesTarget := providerName != nil || baseURL != nil || region != nil
	if !writesTarget && (apiKey == nil || *apiKey == "") {
		return nil, false
	}
	moved := stored.destination() != stored.apply(providerName, baseURL, region).destination()
	if moved && keyStored && apiKey == nil {
		return nil, true
	}
	return &db.DestinationGuard{
		Provider: stored.provider,
		BaseURL:  stored.baseURL,
		Region:   stored.region,
		NoAPIKey: moved && apiKey == nil,
	}, false
}

// decryptModelAPIKey decrypts the stored encrypted API key for m.
// It returns an empty string when the model has no API key set.
func (h *Handler) decryptModelAPIKey(m *db.Model) (string, error) {
	if m.APIKeyEncrypted == nil || (m.Provider == provider.Bedrock && m.BedrockAuth == provider.BedrockAuthIAM) {
		return "", nil
	}
	plaintext, err := crypto.DecryptString(*m.APIKeyEncrypted, h.EncryptionKey, modelAAD(m.ID))
	if err != nil {
		return "", err
	}
	return plaintext, nil
}

// checkFallbackCycle returns db.ErrFallbackCycle when a fallback from sourceID
// to targetID would close a cycle. A failed lookup is returned as another error,
// so callers can answer 500 instead of judging the chain.
func (h *Handler) checkFallbackCycle(ctx context.Context, sourceID, targetID string) error {
	return db.FallbackCycle(sourceID, targetID, func(id string) (string, error) {
		m, err := h.DB.GetModel(ctx, id)
		switch {
		case errors.Is(err, db.ErrNotFound):
			return "", nil
		case err != nil:
			return "", fmt.Errorf("walk fallback chain: %w", err)
		case m.FallbackModelID == nil:
			return "", nil
		}
		return *m.FallbackModelID, nil
	})
}

// resolveFallbackName looks up the canonical name for the model with the given
// ID. It returns an empty string when id is nil or empty, and an empty string
// (without error) when the model has been soft-deleted — the caller gets a
// graceful degradation rather than a hard failure.
func (h *Handler) resolveFallbackName(ctx context.Context, fallbackModelID *string) string {
	if fallbackModelID == nil || *fallbackModelID == "" {
		return ""
	}
	m, err := h.DB.GetModel(ctx, *fallbackModelID)
	if err != nil {
		return ""
	}
	return m.Name
}

// buildFallbackIDNameMap builds an id→name lookup table from a slice of models.
// It is used on list endpoints to resolve FallbackModelID without an N+1 query.
func buildFallbackIDNameMap(models []db.Model) map[string]string {
	m := make(map[string]string, len(models))
	for i := range models {
		m[models[i].ID] = models[i].Name
	}
	return m
}

// resolveMissingFallbackNames ensures every FallbackModelID referenced by the
// current page of models is present in idToName. IDs that point to models on a
// different page (or soft-deleted models) are resolved via individual GetModel
// calls. Typically 0–5 extra queries per page.
func (h *Handler) resolveMissingFallbackNames(ctx context.Context, models []db.Model, idToName map[string]string) error {
	missing := []string{}
	for _, m := range models {
		if m.FallbackModelID != nil && *m.FallbackModelID != "" {
			if _, ok := idToName[*m.FallbackModelID]; !ok {
				missing = append(missing, *m.FallbackModelID)
			}
		}
	}
	if len(missing) == 0 {
		return nil
	}
	// Look up each missing ID individually via GetModel (existing method).
	// N extra queries where N = unique cross-page fallback references.
	// Typically 0-5 per page.
	for _, id := range missing {
		m, err := h.DB.GetModel(ctx, id)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				continue // fallback pointing to deleted model — show empty name
			}
			return fmt.Errorf("resolve cross-page fallback: %w", err)
		}
		idToName[id] = m.Name
	}
	return nil
}

// CreateModel handles POST /api/v1/models.
// It persists a new model to the database and, when the model is active,
// adds it to the in-memory registry so proxy requests can immediately use it.
//
// @Summary      Create a model
// @Description  Persists a new model and adds it to the live registry. The API key is encrypted at rest. Requires system admin. azure_deployment, gcp_project and gcp_location must not contain / \ ? # % .. or control characters, and must not be a single dot (400).
// @Tags         models
// @Accept       json
// @Produce      json
// @Param        body  body      createModelRequest  true  "Model parameters"
// @Success      201   {object}  modelResponse
// @Failure      400   {object}  swaggerErrorResponse
// @Failure      401   {object}  swaggerErrorResponse
// @Failure      403   {object}  swaggerErrorResponse
// @Failure      409   {object}  swaggerErrorResponse
// @Failure      500   {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models [post]
//
// An API key is encrypted with the model ID as AES-GCM additional authenticated
// data (AAD), which binds the ciphertext to the immutable ID rather than the
// mutable name. The model and its key are stored by one insert: a failure
// leaves no model behind.
func (h *Handler) CreateModel(c fiber.Ctx) error {
	ctx := c.Context()

	var req createModelRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	if strings.TrimSpace(req.Name) == "" {
		return apierror.BadRequest(c, "name is required")
	}
	if db.ContainsTombstoneMarker(req.Name) {
		return apierror.BadRequest(c, `name must not contain ":deleted:"`)
	}
	// provider and base_url are required only in single-endpoint mode (no strategy).
	// When a strategy is set the endpoints live on the model's deployments.
	if req.Strategy == "" {
		if req.Provider == "" {
			return apierror.BadRequest(c, "provider is required")
		}
		if req.BaseURL == "" && req.Provider != provider.Bedrock {
			return apierror.BadRequest(c, "base_url is required")
		}
	}
	if req.Provider != "" && !provider.ValidProviders[req.Provider] {
		return apierror.BadRequest(c, "provider must be one of: "+strings.Join(provider.Names(), ", "))
	}
	if msg := validateUpstreamPathFields(&req.AzureDeployment, &req.GCPProject, &req.GCPLocation); msg != "" {
		return apierror.BadRequest(c, msg)
	}
	if msg := validateModelPattern(req.Name, req.MatchPrefix, false, req.Provider, req.ProbeModel, hasNonBlank(req.Aliases), nil); msg != "" {
		return apierror.BadRequest(c, msg)
	}
	if req.Provider != provider.Bedrock && (req.BedrockAuth != "" || req.BedrockRoleARN != "") {
		return apierror.BadRequest(c, "bedrock_auth and bedrock_role_arn are only valid for the bedrock provider")
	}
	if req.Strategy == "" && req.Provider == provider.Bedrock {
		if msg := validateBedrockFields(req.Region, req.BedrockModelID, req.Type); msg != "" {
			return apierror.BadRequest(c, msg)
		}
		if msg := provider.ValidateBedrockAuth(req.BedrockAuth, req.BedrockRoleARN, req.APIKey != ""); msg != "" {
			return apierror.BadRequest(c, msg)
		}
		if req.BaseURL != "" && !hasHTTPScheme(req.BaseURL) {
			return apierror.BadRequest(c, "base_url must begin with http:// or https://")
		}
		if !provider.ValidBedrockBaseURLShape(req.BaseURL) {
			return apierror.BadRequest(c, "base_url must not contain a query string or fragment")
		}
		if msg := bedrockIAMEndpointMessage(req.BedrockAuth, req.BaseURL, req.Region); msg != "" {
			return apierror.BadRequest(c, msg)
		}
	}
	if req.Timeout != "" {
		if _, err := time.ParseDuration(req.Timeout); err != nil {
			return apierror.BadRequest(c, "timeout must be a valid Go duration string (e.g. \"30s\", \"2m\")")
		}
	}
	dropParams, dpErr := dropparams.Normalize(req.DropParams)
	if dpErr != nil {
		return apierror.BadRequest(c, dpErr.Error())
	}
	if req.Type != "" && !validModelTypes[req.Type] {
		return apierror.BadRequest(c, "type must be one of: chat, embedding, reranking, completion, image, audio_transcription, tts")
	}
	if req.Strategy != "" {
		validStrategies := map[string]bool{
			"round-robin": true, "least-latency": true,
			"weighted": true, "priority": true,
		}
		if !validStrategies[req.Strategy] {
			return apierror.Send(c, fiber.StatusBadRequest, "invalid_strategy",
				"strategy must be one of: round-robin, least-latency, weighted, priority")
		}
	}

	aliasStr, aliasMsg := h.validateAndJoinAliases(ctx, req.Aliases, "")
	if aliasMsg != "" {
		return apierror.BadRequest(c, aliasMsg)
	}

	// Validate and resolve the fallback model when provided.
	var fallbackModelID *string
	if req.FallbackModelName != "" {
		lic := h.License.Load()
		if !lic.HasFeature(license.FeatureFallbackChains) {
			return apierror.Send(c, fiber.StatusForbidden, "feature_unavailable",
				"model fallback chains require an Enterprise license")
		}
		fbID, fbErr := h.DB.GetModelIDByName(ctx, req.FallbackModelName)
		if fbErr != nil {
			if errors.Is(fbErr, db.ErrNotFound) {
				return apierror.BadRequest(c, "fallback target model not found")
			}
			h.Log.ErrorContext(ctx, "create model: resolve fallback model", slog.String("error", fbErr.Error()))
			return apierror.InternalError(c, "failed to resolve fallback model")
		}
		if isPattern, pErr := h.fallbackTargetIsPattern(ctx, fbID); pErr != nil {
			h.Log.ErrorContext(ctx, "create model: load fallback model", slog.String("error", pErr.Error()))
			return apierror.InternalError(c, "failed to resolve fallback model")
		} else if isPattern {
			return apierror.BadRequest(c, "a pattern entry cannot be a fallback target")
		}
		// Self-reference check: the new model's ID is not known yet so we can
		// only check by name (the model is being created, so no ID exists yet).
		if req.FallbackModelName == req.Name {
			return apierror.BadRequest(c, "model cannot reference itself as fallback")
		}
		// A brand-new model has no ID yet, so nothing in the DB can point back
		// to it — no cycle is possible on create. Cycle checks are only
		// meaningful on update (when the model already exists in the chain).
		fallbackModelID = &fbID
	}

	keyInfo := auth.KeyInfoFromCtx(c)
	var createdBy *string
	if keyInfo != nil && keyInfo.UserID != "" {
		createdBy = &keyInfo.UserID
	}

	// Serialize fallback mutations to prevent concurrent creates from racing
	// past each other's implicit cycle check. Acquired only when a fallback is
	// being set; plain creates do not contend on the mutex.
	//
	// Multi-instance cluster-wide serialization would require DB-level locking
	// (SELECT FOR UPDATE / advisory lock). For single-instance and typical
	// enterprise deployments the process-level mutex is sufficient.
	if fallbackModelID != nil {
		h.fallbackMu.Lock()
		defer h.fallbackMu.Unlock()
	}

	reqType := req.Type
	var sealKey db.KeySealer
	if req.APIKey != "" {
		sealKey = func(id string) (string, error) {
			return crypto.EncryptString(req.APIKey, h.EncryptionKey, modelAAD(id))
		}
	}
	m, err := h.DB.CreateModel(ctx, db.CreateModelParams{
		Name:                  req.Name,
		Provider:              req.Provider,
		ModelType:             &reqType,
		BaseURL:               req.BaseURL,
		SealAPIKey:            sealKey,
		MaxContextTokens:      req.MaxContextTokens,
		InputPricePer1M:       req.InputPricePer1M,
		OutputPricePer1M:      req.OutputPricePer1M,
		CachedInputPricePer1M: req.CachedInputPricePer1M,
		CacheWritePricePer1M:  req.CacheWritePricePer1M,
		AzureDeployment:       req.AzureDeployment,
		AzureAPIVersion:       req.AzureAPIVersion,
		GCPProject:            req.GCPProject,
		GCPLocation:           req.GCPLocation,
		Region:                req.Region,
		BedrockModelID:        req.BedrockModelID,
		BedrockAuth:           req.BedrockAuth,
		BedrockRoleARN:        req.BedrockRoleARN,
		Source:                "api",
		CreatedBy:             createdBy,
		Aliases:               aliasStr,
		Timeout:               req.Timeout,
		DropParams:            dropParams,
		Strategy:              &req.Strategy,
		MaxRetries:            &req.MaxRetries,
		FallbackModelID:       fallbackModelID,
		PIIFilter:             req.PIIFilter,
		FunctionalProbe:       req.FunctionalProbe,
		ProbeModel:            req.ProbeModel,
		MatchPrefix:           req.MatchPrefix,
	})
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "a model with this name already exists")
		}
		if errors.Is(err, db.ErrReservedValue) {
			return apierror.BadRequest(c, `name must not contain ":deleted:"`)
		}
		h.Log.ErrorContext(ctx, "create model: store", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to create model")
	}

	if m.IsActive {
		entry, entryErr := h.registryModel(ctx, m, req.APIKey, req.FallbackModelName)
		if entryErr != nil {
			h.Log.ErrorContext(ctx, "create model: build registry entry", slog.String("error", entryErr.Error()))
		} else {
			h.Registry.AddModel(entry)
		}
	}
	h.reloadModelsBestEffort(ctx, "create model")

	if h.Redis != nil {
		if pubErr := h.Redis.PublishInvalidation(ctx, voidredis.ChannelModels, "reload"); pubErr != nil {
			h.Log.ErrorContext(ctx, "create model: publish invalidation", slog.String("error", pubErr.Error()))
		}
	}

	return c.Status(fiber.StatusCreated).JSON(h.modelToResponse(m, req.FallbackModelName))
}

// ListModels handles GET /api/v1/models.
// Supports cursor-based pagination and an include_inactive query parameter.
//
// @Summary      List models
// @Description  Returns a cursor-paginated list of models. Requires system admin.
// @Tags         models
// @Produce      json
// @Param        limit             query     int     false  "Page size (default 20, max 100)"
// @Param        cursor            query     string  false  "Pagination cursor (UUIDv7 of the last seen model)"
// @Param        include_inactive  query     bool    false  "Include inactive models"
// @Success      200               {object}  paginatedModelsResponse
// @Failure      400               {object}  swaggerErrorResponse
// @Failure      401               {object}  swaggerErrorResponse
// @Failure      403               {object}  swaggerErrorResponse
// @Failure      500               {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models [get]
func (h *Handler) ListModels(c fiber.Ctx) error {
	p, err := parsePagination(c)
	if err != nil {
		return apierror.BadRequest(c, err.Error())
	}

	includeInactive := c.Query("include_inactive") == "true"

	models, err := h.DB.ListModels(c.Context(), p.Cursor, p.Limit+1, includeInactive)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "list models", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list models")
	}

	hasMore := len(models) > p.Limit
	if hasMore {
		models = models[:p.Limit]
	}

	modelIDs := make([]string, len(models))
	for i := range models {
		modelIDs[i] = models[i].ID
	}
	depsByModel, depsErr := h.DB.ListDeploymentsByModelIDs(c.Context(), modelIDs)
	if depsErr != nil {
		h.Log.ErrorContext(c.Context(), "list models: fetch deployments",
			slog.String("error", depsErr.Error()))
	}

	// Build an id→name map from the current page to resolve FallbackModelID
	// without extra DB round-trips. Cross-page fallback targets (models on a
	// different page) are resolved by resolveMissingFallbackNames via individual
	// GetModel calls — typically 0 extra queries per page.
	idToName := buildFallbackIDNameMap(models)
	if resolveErr := h.resolveMissingFallbackNames(c.Context(), models, idToName); resolveErr != nil {
		h.Log.ErrorContext(c.Context(), "list models: resolve cross-page fallback names",
			slog.String("error", resolveErr.Error()))
		// Non-fatal: the affected models will show an empty fallback name in the
		// response rather than failing the entire list request.
	}

	resp := paginatedModelsResponse{
		Data:    make([]modelResponse, len(models)),
		HasMore: hasMore,
	}
	for i := range models {
		var fallbackName string
		if models[i].FallbackModelID != nil && *models[i].FallbackModelID != "" {
			fallbackName = idToName[*models[i].FallbackModelID]
		}
		resp.Data[i] = h.modelToResponse(&models[i], fallbackName)
		if deps := depsByModel[models[i].ID]; len(deps) > 0 {
			resp.Data[i].Deployments = make([]deploymentResponse, len(deps))
			for j := range deps {
				resp.Data[i].Deployments[j] = deploymentToResponse(&deps[j])
			}
		}
	}
	if hasMore && len(models) > 0 {
		resp.Cursor = models[len(models)-1].ID
	}

	return c.JSON(resp)
}

// GetModel handles GET /api/v1/models/:model_id.
//
// @Summary      Get a model
// @Description  Returns a single model by ID. Requires system admin.
// @Tags         models
// @Produce      json
// @Param        model_id  path      string  true  "Model ID"
// @Success      200       {object}  modelResponse
// @Failure      401       {object}  swaggerErrorResponse
// @Failure      403       {object}  swaggerErrorResponse
// @Failure      404       {object}  swaggerErrorResponse
// @Failure      500       {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models/{model_id} [get]
func (h *Handler) GetModel(c fiber.Ctx) error {
	ctx := c.Context()
	modelID := c.Params("model_id")

	m, err := h.DB.GetModel(ctx, modelID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		h.Log.ErrorContext(ctx, "get model", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get model")
	}

	fallbackName := h.resolveFallbackName(ctx, m.FallbackModelID)
	resp := h.modelToResponse(m, fallbackName)

	deps, err := h.DB.ListDeployments(ctx, modelID)
	if err != nil {
		h.Log.ErrorContext(ctx, "get model: list deployments", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get model deployments")
	}
	resp.Deployments = make([]deploymentResponse, len(deps))
	for i := range deps {
		resp.Deployments[i] = deploymentToResponse(&deps[i])
	}

	return c.JSON(resp)
}

// UpdateModel handles PATCH /api/v1/models/:model_id.
// Only non-nil fields are updated. When the API key is changed the new value
// is encrypted using the stable model ID as AAD — renames do not require
// re-encryption. The registry is refreshed after every successful update.
//
// @Summary      Update a model
// @Description  Updates model fields and refreshes the live registry. Requires system admin. The API key has to be entered again when the provider or the address changes: a change of provider, scheme, host, port or path of base_url, including its query or fragment (for Bedrock without base_url also of region), on a model with a stored key is refused with 400 api_key_required unless the request carries api_key, where an empty string removes the stored key. azure_deployment, gcp_project and gcp_location must not contain / \ ? # % .. or control characters, and must not be a single dot (400). 409 is returned when the destination was changed concurrently.
// @Tags         models
// @Accept       json
// @Produce      json
// @Param        model_id  path      string              true  "Model ID"
// @Param        body      body      updateModelRequest  true  "Fields to update"
// @Success      200       {object}  modelResponse
// @Failure      400       {object}  swaggerErrorResponse
// @Failure      401       {object}  swaggerErrorResponse
// @Failure      403       {object}  swaggerErrorResponse
// @Failure      404       {object}  swaggerErrorResponse
// @Failure      409       {object}  swaggerErrorResponse
// @Failure      500       {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models/{model_id} [patch]
func (h *Handler) UpdateModel(c fiber.Ctx) error {
	ctx := c.Context()
	modelID := c.Params("model_id")

	existing, err := h.DB.GetModel(ctx, modelID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		h.Log.ErrorContext(ctx, "update model: get", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get model")
	}

	var req updateModelRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	// Capture body bytes before any further processing. c.Body() is safe to
	// call after Bind().JSON() — Fiber retains the raw bytes on the request
	// context throughout the handler lifetime.
	rawBody := append([]byte(nil), c.Body()...)
	piiPresent, piiIsNull := parsePIIFilterField(rawBody)
	fpPresent, fpIsNull := parseTriStateField(rawBody, "functional_probe")

	// Determine the effective strategy after this update so we know whether
	// provider/base_url are required. If strategy is being cleared (pointer to
	// empty string) we stay in single-endpoint mode; if it is being set we enter
	// deployment mode; otherwise the existing value governs.
	effectiveStrategy := existing.Strategy
	if req.Strategy != nil {
		effectiveStrategy = *req.Strategy
	}

	if req.Name != nil && strings.TrimSpace(*req.Name) == "" {
		return apierror.BadRequest(c, "name is required")
	}
	if req.Name != nil && db.ContainsTombstoneMarker(*req.Name) {
		return apierror.BadRequest(c, `name must not contain ":deleted:"`)
	}
	if req.Provider != nil && *req.Provider != "" && !provider.ValidProviders[*req.Provider] {
		return apierror.BadRequest(c, "provider must be one of: "+strings.Join(provider.Names(), ", "))
	}
	if msg := validateUpstreamPathFields(req.AzureDeployment, req.GCPProject, req.GCPLocation); msg != "" {
		return apierror.BadRequest(c, msg)
	}
	// In single-endpoint mode, explicitly setting provider or base_url to an
	// empty string is not meaningful. In deployment mode it is fine — the
	// endpoints live on the deployments, not the model row.
	if effectiveStrategy == "" {
		if req.Provider != nil && *req.Provider == "" {
			return apierror.BadRequest(c, "provider must not be empty in single-endpoint mode")
		}
		mergedProvider := existing.Provider
		if req.Provider != nil {
			mergedProvider = *req.Provider
		}
		mergedBaseURL := existing.BaseURL
		if req.BaseURL != nil {
			mergedBaseURL = *req.BaseURL
		}
		if mergedBaseURL == "" && mergedProvider != provider.Bedrock {
			if req.BaseURL != nil {
				return apierror.BadRequest(c, "base_url must not be empty in single-endpoint mode")
			}
			return apierror.BadRequest(c, "base_url is required")
		}
		if mergedProvider == provider.Bedrock {
			mergedRegion := existing.Region
			if req.Region != nil {
				mergedRegion = *req.Region
			}
			mergedModelID := existing.BedrockModelID
			if req.BedrockModelID != nil {
				mergedModelID = *req.BedrockModelID
			}
			mergedType := existing.ModelType
			if req.Type != nil {
				mergedType = *req.Type
			}
			if msg := validateBedrockFields(mergedRegion, mergedModelID, mergedType); msg != "" {
				return apierror.BadRequest(c, msg)
			}
			if mergedBaseURL != "" && !hasHTTPScheme(mergedBaseURL) {
				return apierror.BadRequest(c, "base_url must begin with http:// or https://")
			}
			if !provider.ValidBedrockBaseURLShape(mergedBaseURL) {
				return apierror.BadRequest(c, "base_url must not contain a query string or fragment")
			}
			if msg := validateBedrockAuthUpdate(
				existing.BedrockAuth, existing.BedrockRoleARN, existing.APIKeyEncrypted != nil,
				req.Provider != nil && existing.Provider != provider.Bedrock,
				req.BedrockAuth, req.BedrockRoleARN, req.APIKey,
			); msg != "" {
				return apierror.BadRequest(c, msg)
			}
			mergedAuth := existing.BedrockAuth
			if req.BedrockAuth != nil {
				mergedAuth = *req.BedrockAuth
			}
			if msg := bedrockIAMEndpointMessage(mergedAuth, mergedBaseURL, mergedRegion); msg != "" {
				return apierror.BadRequest(c, msg)
			}
		} else if (req.BedrockAuth != nil && *req.BedrockAuth != "") || (req.BedrockRoleARN != nil && *req.BedrockRoleARN != "") {
			return apierror.BadRequest(c, "bedrock_auth and bedrock_role_arn are only valid for the bedrock provider")
		}
	}
	// A load-balanced model keeps its endpoints on deployments; a bedrock
	// deployment only supports chat, so a non-chat effective type is rejected.
	if effectiveStrategy != "" {
		effectiveType := existing.ModelType
		if req.Type != nil {
			effectiveType = *req.Type
		}
		if effectiveType != "" && effectiveType != "chat" {
			deps, depsErr := h.DB.ListDeployments(ctx, modelID)
			if depsErr != nil {
				h.Log.ErrorContext(ctx, "update model: list deployments", slog.String("error", depsErr.Error()))
				return apierror.InternalError(c, "failed to get model deployments")
			}
			for i := range deps {
				if deps[i].Provider == provider.Bedrock {
					return apierror.BadRequest(c, "bedrock supports only chat models")
				}
			}
		}
	}
	if req.Timeout != nil && *req.Timeout != "" {
		if _, err := time.ParseDuration(*req.Timeout); err != nil {
			return apierror.BadRequest(c, "timeout must be a valid Go duration string (e.g. \"30s\", \"2m\")")
		}
	}
	patternState, patternErr := h.validateUpdatedPattern(ctx, existing, &req, effectiveStrategy)
	if patternErr != nil {
		h.Log.ErrorContext(ctx, "update model: validate pattern", slog.String("error", patternErr.Error()))
		return apierror.InternalError(c, "failed to validate model")
	}
	if patternState.msg != "" {
		return apierror.BadRequest(c, patternState.msg)
	}
	if patternState.conflict != "" {
		return apierror.Conflict(c, patternState.conflict)
	}
	var dropParams *[]string
	if req.DropParams != nil {
		normalized, dpErr := dropparams.Normalize(*req.DropParams)
		if dpErr != nil {
			return apierror.BadRequest(c, dpErr.Error())
		}
		dropParams = &normalized
	}
	if req.Type != nil && !validModelTypes[*req.Type] {
		return apierror.BadRequest(c, "type must be one of: chat, embedding, reranking, completion, image, audio_transcription, tts")
	}
	if req.Strategy != nil && *req.Strategy != "" {
		validStrategies := map[string]bool{
			"round-robin": true, "least-latency": true,
			"weighted": true, "priority": true,
		}
		if !validStrategies[*req.Strategy] {
			return apierror.Send(c, fiber.StatusBadRequest, "invalid_strategy",
				"strategy must be one of: round-robin, least-latency, weighted, priority")
		}
	}

	// Resolve the tri-state pii_filter semantics:
	//   - key absent in JSON  → do not touch the column (piiPresent=false)
	//   - key present, null   → clear column to NULL    (piiIsNull=true)
	//   - key present, bool   → write the bool value
	var piiFilter *bool
	var clearPIIFilter bool
	if piiPresent {
		if piiIsNull {
			clearPIIFilter = true
		} else {
			piiFilter = req.PIIFilter
		}
	}

	// Resolve the tri-state functional_probe semantics exactly like pii_filter.
	var functionalProbe *bool
	var clearFunctionalProbe bool
	if fpPresent {
		if fpIsNull {
			clearFunctionalProbe = true
		} else {
			functionalProbe = req.FunctionalProbe
		}
	}

	stored := upstreamTarget{provider: existing.Provider, baseURL: existing.BaseURL, region: existing.Region}
	guard, refused := guardKeyDestination(stored, existing.APIKeyEncrypted != nil,
		req.Provider, req.BaseURL, req.Region, req.APIKey)
	if refused {
		return apierror.Send(c, fiber.StatusBadRequest, "api_key_required", apiKeyRequiredMessage)
	}

	params := db.UpdateModelParams{
		Guard:                 guard,
		Name:                  req.Name,
		Provider:              req.Provider,
		ModelType:             req.Type,
		BaseURL:               req.BaseURL,
		MaxContextTokens:      req.MaxContextTokens,
		InputPricePer1M:       req.InputPricePer1M,
		OutputPricePer1M:      req.OutputPricePer1M,
		CachedInputPricePer1M: req.CachedInputPricePer1M,
		CacheWritePricePer1M:  req.CacheWritePricePer1M,
		AzureDeployment:       req.AzureDeployment,
		AzureAPIVersion:       req.AzureAPIVersion,
		GCPProject:            req.GCPProject,
		GCPLocation:           req.GCPLocation,
		Region:                req.Region,
		BedrockModelID:        req.BedrockModelID,
		BedrockAuth:           req.BedrockAuth,
		BedrockRoleARN:        req.BedrockRoleARN,
		Timeout:               req.Timeout,
		DropParams:            dropParams,
		Strategy:              req.Strategy,
		MaxRetries:            req.MaxRetries,
		PIIFilter:             piiFilter,
		ClearPIIFilter:        clearPIIFilter,
		FunctionalProbe:       functionalProbe,
		ClearFunctionalProbe:  clearFunctionalProbe,
		ProbeModel:            req.ProbeModel,
		MatchPrefix:           req.MatchPrefix,
	}
	if patternState.clearProbe {
		noProbe := ""
		params.ProbeModel = &noProbe
	}

	if params.BedrockAuth != nil && *params.BedrockAuth == "" {
		apiKeyMode := provider.BedrockAuthAPIKey
		params.BedrockAuth = &apiKeyMode
	}
	if req.Provider != nil && *req.Provider != provider.Bedrock && existing.Provider == provider.Bedrock {
		// Leaving bedrock: reset the bedrock-only auth settings.
		apiKeyMode, noRole := provider.BedrockAuthAPIKey, ""
		params.BedrockAuth = &apiKeyMode
		params.BedrockRoleARN = &noRole
	}

	if req.Aliases != nil {
		aliasStr, aliasMsg := h.validateAndJoinAliases(ctx, *req.Aliases, existing.Name)
		if aliasMsg != "" {
			return apierror.BadRequest(c, aliasMsg)
		}
		params.Aliases = &aliasStr
	}

	// newFallbackName tracks what name to use when refreshing the registry and
	// building the response. It is set when req.FallbackModelName is non-nil.
	var newFallbackName string
	if req.FallbackModelName != nil {
		if *req.FallbackModelName == "" {
			// Clearing the fallback — store an empty-string pointer so UpdateModel
			// sets the column to NULL.
			empty := ""
			params.FallbackModelID = &empty
		} else {
			lic := h.License.Load()
			if !lic.HasFeature(license.FeatureFallbackChains) {
				return apierror.Send(c, fiber.StatusForbidden, "feature_unavailable",
					"model fallback chains require an Enterprise license")
			}
			fbID, fbErr := h.DB.GetModelIDByName(ctx, *req.FallbackModelName)
			if fbErr != nil {
				if errors.Is(fbErr, db.ErrNotFound) {
					return apierror.BadRequest(c, "fallback target model not found")
				}
				h.Log.ErrorContext(ctx, "update model: resolve fallback model", slog.String("error", fbErr.Error()))
				return apierror.InternalError(c, "failed to resolve fallback model")
			}
			if isPattern, pErr := h.fallbackTargetIsPattern(ctx, fbID); pErr != nil {
				h.Log.ErrorContext(ctx, "update model: load fallback model", slog.String("error", pErr.Error()))
				return apierror.InternalError(c, "failed to resolve fallback model")
			} else if isPattern {
				return apierror.BadRequest(c, "a pattern entry cannot be a fallback target")
			}
			if fbID == modelID {
				return apierror.BadRequest(c, "model cannot reference itself as fallback")
			}
			params.FallbackModelID = &fbID
			newFallbackName = *req.FallbackModelName
		}
	} else {
		// FallbackModelName not provided — resolve existing fallback name for
		// registry and response population.
		newFallbackName = h.resolveFallbackName(ctx, existing.FallbackModelID)
	}

	if req.APIKey != nil && *req.APIKey == "" {
		// An explicitly empty api_key clears the stored key.
		params.ClearAPIKey = true
	} else if req.APIKey != nil {
		// The model ID is the AAD — immutable, so no re-encryption is needed on rename.
		enc, encErr := crypto.EncryptString(*req.APIKey, h.EncryptionKey, modelAAD(modelID))
		if encErr != nil {
			h.Log.ErrorContext(ctx, "update model: encrypt api key", slog.String("error", encErr.Error()))
			return apierror.InternalError(c, "failed to encrypt api key")
		}
		params.APIKeyEncrypted = &enc
	}

	// Serialize fallback mutations to make the cycle-check + DB write atomic at
	// the process level, preventing a TOCTOU race where two concurrent requests
	// could each pass the cycle check before either commits, resulting in a cycle
	// in the stored chain.
	//
	// Multi-instance cluster-wide serialization would require DB-level locking
	// (SELECT FOR UPDATE / advisory lock). For single-instance and typical
	// enterprise deployments the process-level mutex is sufficient.
	var updated *db.Model
	if req.FallbackModelName != nil && *req.FallbackModelName != "" {
		h.fallbackMu.Lock()
		defer h.fallbackMu.Unlock()

		// Re-check for cycles under the lock. params.FallbackModelID was set
		// above before acquiring the lock; we use its value directly.
		if cycErr := h.checkFallbackCycle(ctx, modelID, *params.FallbackModelID); cycErr != nil {
			if !errors.Is(cycErr, db.ErrFallbackCycle) {
				h.Log.ErrorContext(ctx, "update model: check fallback cycle", slog.String("error", cycErr.Error()))
				return apierror.InternalError(c, "failed to check fallback cycle")
			}
			return apierror.BadRequest(c, "fallback chain forms a cycle")
		}

		updated, err = h.DB.UpdateModel(ctx, modelID, params)
	} else {
		updated, err = h.DB.UpdateModel(ctx, modelID, params)
	}
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "a model with this name already exists")
		}
		if errors.Is(err, db.ErrReservedValue) {
			return apierror.BadRequest(c, `name must not contain ":deleted:"`)
		}
		if errors.Is(err, db.ErrDestinationChanged) {
			return apierror.Conflict(c, "server destination changed, retry")
		}
		h.Log.ErrorContext(ctx, "update model", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update model")
	}

	if updated.IsActive {
		// When the fallback was cleared, newFallbackName is already empty.
		if req.FallbackModelName != nil && *req.FallbackModelName == "" {
			newFallbackName = ""
		}
		// Build the new entry before touching the registry: on any failure the
		// previous entry stays in place and the reload lets the registry converge
		// with the committed row. The old name is removed only once the entry
		// under the new name exists.
		plaintext, decErr := h.decryptModelAPIKey(updated)
		var entry proxy.Model
		var entryErr error
		if decErr != nil {
			entryErr = fmt.Errorf("decrypt api key: %w", decErr)
		} else {
			entry, entryErr = h.registryModel(ctx, updated, plaintext, newFallbackName)
		}
		if entryErr != nil {
			h.Log.ErrorContext(ctx, "update model: build registry entry", slog.String("error", entryErr.Error()))
		} else {
			h.Registry.ReplaceModel(existing.Name, entry)
		}
	} else {
		h.Registry.RemoveModel(existing.Name)
	}
	// Also brings the fallback names of other models up to date.
	h.reloadModelsBestEffort(ctx, "update model")

	if h.Redis != nil {
		if pubErr := h.Redis.PublishInvalidation(ctx, voidredis.ChannelModels, "reload"); pubErr != nil {
			h.Log.ErrorContext(ctx, "update model: publish invalidation", slog.String("error", pubErr.Error()))
		}
	}

	return c.JSON(h.modelToResponse(updated, newFallbackName))
}

// DeleteModel handles DELETE /api/v1/models/:model_id.
// The model is soft-deleted in the database and removed from the registry.
//
// @Summary      Delete a model
// @Description  Soft-deletes the model and removes it from the live registry. A model with in_config_file true is created again at the next start. Requires system admin.
// @Tags         models
// @Produce      json
// @Param        model_id  path  string  true  "Model ID"
// @Success      204       "No Content"
// @Failure      401       {object}  swaggerErrorResponse
// @Failure      403       {object}  swaggerErrorResponse
// @Failure      404       {object}  swaggerErrorResponse
// @Failure      500       {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models/{model_id} [delete]
func (h *Handler) DeleteModel(c fiber.Ctx) error {
	ctx := c.Context()
	modelID := c.Params("model_id")

	m, err := h.DB.GetModel(ctx, modelID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		h.Log.ErrorContext(ctx, "delete model: get", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get model")
	}

	if err := h.DB.DeleteModel(ctx, m.ID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "delete blocked: another row occupies the reserved deleted-name for this record; rename it and retry")
		}
		h.Log.ErrorContext(ctx, "delete model", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to delete model")
	}

	h.Registry.RemoveModel(m.Name)
	h.reloadModelsBestEffort(ctx, "delete model")

	if h.Redis != nil {
		if pubErr := h.Redis.PublishInvalidation(ctx, voidredis.ChannelModels, "reload"); pubErr != nil {
			h.Log.ErrorContext(ctx, "delete model: publish invalidation", slog.String("error", pubErr.Error()))
		}
	}

	return c.SendStatus(fiber.StatusNoContent)
}

// ActivateModel handles PATCH /api/v1/models/:model_id/activate.
// It sets is_active = true and adds the model to the in-memory registry.
//
// @Summary      Activate a model
// @Description  Marks the model as active and adds it to the live registry so proxy requests can use it immediately. Requires system admin.
// @Tags         models
// @Produce      json
// @Param        model_id  path      string  true  "Model ID"
// @Success      200       {object}  modelResponse
// @Failure      401       {object}  swaggerErrorResponse
// @Failure      403       {object}  swaggerErrorResponse
// @Failure      404       {object}  swaggerErrorResponse
// @Failure      500       {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models/{model_id}/activate [patch]
func (h *Handler) ActivateModel(c fiber.Ctx) error {
	ctx := c.Context()
	modelID := c.Params("model_id")

	// Build the registry entry before committing the activation so a failure
	// leaves both the database and the registry untouched.
	m, err := h.DB.GetModel(ctx, modelID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		h.Log.ErrorContext(ctx, "activate model: get", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to retrieve model")
	}

	plaintext, err := h.decryptModelAPIKey(m)
	if err != nil {
		h.Log.ErrorContext(ctx, "activate model: decrypt api key", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to decrypt model api key")
	}

	fallbackName := h.resolveFallbackName(ctx, m.FallbackModelID)
	entry, err := h.registryModel(ctx, m, plaintext, fallbackName)
	if err != nil {
		h.Log.ErrorContext(ctx, "activate model: build registry entry", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load model into registry")
	}

	if err := h.DB.ActivateModel(ctx, modelID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		h.Log.ErrorContext(ctx, "activate model", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to activate model")
	}
	h.Registry.AddModel(entry)
	h.reloadModelsBestEffort(ctx, "activate model")

	if h.Redis != nil {
		if pubErr := h.Redis.PublishInvalidation(ctx, voidredis.ChannelModels, "reload"); pubErr != nil {
			h.Log.ErrorContext(ctx, "activate model: publish invalidation", slog.String("error", pubErr.Error()))
		}
	}

	m, err = h.DB.GetModel(ctx, modelID)
	if err != nil {
		h.Log.ErrorContext(ctx, "activate model: get after activate", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to retrieve model after activation")
	}

	return c.JSON(h.modelToResponse(m, fallbackName))
}

// DeactivateModel handles PATCH /api/v1/models/:model_id/deactivate.
// It sets is_active = false and removes the model from the in-memory registry.
//
// @Summary      Deactivate a model
// @Description  Marks the model as inactive and removes it from the live registry. In-flight requests are not affected. Requires system admin.
// @Tags         models
// @Produce      json
// @Param        model_id  path      string  true  "Model ID"
// @Success      200       {object}  modelResponse
// @Failure      401       {object}  swaggerErrorResponse
// @Failure      403       {object}  swaggerErrorResponse
// @Failure      404       {object}  swaggerErrorResponse
// @Failure      500       {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models/{model_id}/deactivate [patch]
func (h *Handler) DeactivateModel(c fiber.Ctx) error {
	ctx := c.Context()
	modelID := c.Params("model_id")

	m, err := h.DB.GetModel(ctx, modelID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		h.Log.ErrorContext(ctx, "deactivate model: get", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get model")
	}

	if err := h.DB.DeactivateModel(ctx, m.ID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		h.Log.ErrorContext(ctx, "deactivate model", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to deactivate model")
	}

	h.Registry.RemoveModel(m.Name)
	h.reloadModelsBestEffort(ctx, "deactivate model")

	if h.Redis != nil {
		if pubErr := h.Redis.PublishInvalidation(ctx, voidredis.ChannelModels, "reload"); pubErr != nil {
			h.Log.ErrorContext(ctx, "deactivate model: publish invalidation", slog.String("error", pubErr.Error()))
		}
	}

	m.IsActive = false
	fallbackName := h.resolveFallbackName(ctx, m.FallbackModelID)
	return c.JSON(h.modelToResponse(m, fallbackName))
}

// GetModelHealth handles GET /api/v1/models/health.
// It returns the most recent health probe results for all registered models.
// When health monitoring is not enabled, an empty list is returned.
//
// @Summary      Get upstream model health
// @Description  Returns the latest health check results for all registered models. Requires member role or above.
// @Tags         models
// @Produce      json
// @Success      200  {object}  map[string]any
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      403  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models/health [get]
func (h *Handler) GetModelHealth(c fiber.Ctx) error {
	if h.HealthChecker == nil {
		return c.JSON(fiber.Map{"models": []any{}})
	}
	return c.JSON(fiber.Map{"models": h.HealthChecker.GetAllHealth()})
}

// testConnectionRequest is the JSON body accepted by TestModelConnection.
type testConnectionRequest struct {
	Provider string `json:"provider"`
	BaseURL  string `json:"base_url"`
	APIKey   string `json:"api_key"`
	// ModelID names the saved model that is being tested. When api_key is
	// absent or empty, the stored key of that model is used, but only for the
	// provider and address it is stored with. Absent gcp_project, gcp_location
	// and probe_model are taken from the model when the provider is its own.
	ModelID string `json:"model_id,omitempty"`
	// ModelName is the model identifier a chat probe names in its URL or body.
	// It is required when Provider is "gemini" or "vertex". Azure probes name
	// AzureDeployment and bedrock probes BedrockModelID instead, and providers
	// tested via the models list (openai, anthropic, vllm, custom) ignore it.
	ModelName string `json:"model_name,omitempty"`
	// ProbeModel is the model a chat probe calls when ModelName is the name of
	// a pattern entry (ends with "*"). It must match that pattern.
	ProbeModel string `json:"probe_model,omitempty"`
	// AzureDeployment is the Azure OpenAI deployment name. Required to build
	// a working probe URL when Provider is "azure".
	AzureDeployment string `json:"azure_deployment,omitempty"`
	// AzureAPIVersion overrides the default Azure OpenAI API version used by
	// the probe. Only meaningful when Provider is "azure".
	AzureAPIVersion string `json:"azure_api_version,omitempty"`
	// GCPProject is the Google Cloud project ID. Required to build a working
	// probe URL when Provider is "vertex".
	GCPProject string `json:"gcp_project,omitempty"`
	// GCPLocation is the Google Cloud region (e.g. "us-central1"). Required
	// to build a working probe URL when Provider is "vertex".
	GCPLocation string `json:"gcp_location,omitempty"`
	// Region is the AWS region. Required when Provider is "bedrock".
	Region string `json:"region,omitempty"`
	// BedrockModelID is the Bedrock model ID, inference profile ID or ARN.
	// Required when Provider is "bedrock".
	BedrockModelID string `json:"bedrock_model_id,omitempty"`
	// BedrockAuth is the Bedrock auth mode: "api_key" (default) or "iam".
	BedrockAuth string `json:"bedrock_auth,omitempty"`
	// BedrockRoleARN is the optional IAM role assumed in "iam" mode.
	BedrockRoleARN string `json:"bedrock_role_arn,omitempty"`
}

// testConnectionResponse is the JSON response returned by TestModelConnection.
//
// The request itself succeeded whenever a response is returned, so the HTTP
// status is 200 and Success carries the outcome of the probe.
type testConnectionResponse struct {
	// Success reports whether the upstream answered the probe successfully.
	Success bool `json:"success"`
	// Message describes the outcome.
	Message string `json:"message"`
	// Models lists the model ids the upstream reported, sorted and capped at
	// 500. Only present when a models-list probe ran and its response parsed.
	Models []string `json:"models,omitempty"`
	// Total is the number of distinct valid model ids the upstream reported,
	// before the cap. Present (0 when the response held no valid ids) only
	// when a models-list probe ran; absent for chat probes.
	Total     *int  `json:"total,omitempty"`
	Truncated *bool `json:"truncated,omitempty"`
}

// storedKeyElsewhereMessage answers a connection test that would take the
// stored API key of a model to another provider or address.
const storedKeyElsewhereMessage = "Enter the API key to test a changed provider or address. " +
	"The stored key is only used for the saved one."

const (
	// testConnectionMaxBody is the most bytes of a probe response that are read.
	testConnectionMaxBody = 1 << 20
	// testConnectionMaxModels caps the number of model ids returned.
	testConnectionMaxModels = 500
)

// modelIDsFromList returns the distinct valid model ids of a models-list
// response, sorted and capped at testConnectionMaxModels, and the number of
// distinct valid ids before the cap. Ids that are not valid model ids
// (modelpattern.ValidID, which also bounds the length) are skipped: they come
// from the upstream and are not trusted.
func modelIDsFromList(ids []string) (capped []string, total int) {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !modelpattern.ValidID(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Strings(out)
	total = len(out)
	if len(out) > testConnectionMaxModels {
		out = out[:testConnectionMaxModels]
	}
	return out, total
}

// needsSavedModel reports whether the probe of req depends on its saved model
// even with a typed key: for a field the request leaves out, or to tell a
// pattern entry from an exact name that ends with "*".
func needsSavedModel(req testConnectionRequest) bool {
	switch req.Provider {
	case "vertex":
		return req.GCPProject == "" || req.GCPLocation == "" || modelpattern.IsPattern(req.ModelName)
	case "gemini":
		return modelpattern.IsPattern(req.ModelName)
	}
	return false
}

// fillStoredProbeFields completes req from the saved model m, as far as the
// request leaves fields out and names the provider of the model. None of these
// fields changes the host a stored key is sent to.
func fillStoredProbeFields(req *testConnectionRequest, m *db.Model) {
	if req.Provider != m.Provider {
		return
	}
	req.GCPProject = cmp.Or(req.GCPProject, m.GCPProject)
	req.GCPLocation = cmp.Or(req.GCPLocation, m.GCPLocation)
	req.ProbeModel = cmp.Or(req.ProbeModel, m.ProbeModel)
}

// validateProviderIdentity checks that req carries the identity fields required
// to build a meaningful probe request for req.Provider. Vertex, Gemini, and
// Azure each embed an identifier (project/location, model name, or deployment
// name) directly in the probe URL; if that identifier is missing the request
// still gets built and sent, producing an unhelpful 404 from a URL with an
// empty path segment instead of a clear explanation. It returns an empty
// message and ok=true when req.Provider requires no additional identity
// fields or all required fields are present; otherwise it returns a specific,
// actionable message and ok=false.
func validateProviderIdentity(req testConnectionRequest) (message string, ok bool) {
	switch req.Provider {
	case "vertex":
		switch {
		case req.GCPProject == "" && req.GCPLocation == "":
			return "gcp_project and gcp_location are required for vertex", false
		case req.GCPProject == "":
			return "gcp_project is required for vertex", false
		case req.GCPLocation == "":
			return "gcp_location is required for vertex", false
		case req.ModelName == "":
			return "model_name is required for vertex", false
		}
	case "gemini":
		if req.ModelName == "" {
			return "model_name is required for gemini", false
		}
	case "azure":
		if req.AzureDeployment == "" {
			return "azure_deployment is required for azure", false
		}
	case "bedrock":
		switch {
		case req.Region == "":
			return "region is required for bedrock", false
		case !provider.ValidBedrockRegion(req.Region):
			return "region is not a valid AWS region", false
		case req.BedrockModelID == "":
			return "bedrock_model_id is required for bedrock", false
		case !provider.ValidBedrockModelID(req.BedrockModelID):
			return "bedrock_model_id is invalid", false
		case req.BedrockAuth != "" && req.BedrockAuth != provider.BedrockAuthAPIKey && req.BedrockAuth != provider.BedrockAuthIAM:
			return "bedrock_auth must be api_key or iam", false
		case req.BedrockAuth == provider.BedrockAuthIAM && req.BedrockRoleARN != "" && !provider.ValidBedrockRoleARN(req.BedrockRoleARN):
			return "bedrock_role_arn is invalid", false
		}
	}
	return "", true
}

// bedrockAuthForProvider returns auth for bedrock models and the empty string
// for every other provider, so responses omit the field for non-bedrock rows.
func bedrockAuthForProvider(providerName, auth string) string {
	if providerName != provider.Bedrock {
		return ""
	}
	return provider.NormalizeBedrockAuth(auth)
}

// bedrockIAMEndpointMessage returns an error message when auth is iam and the
// effective endpoint (baseURL, or the regional default derived from region) is
// not an AWS https host that signed requests may be sent to. It returns the
// empty string for other auth modes and when the region is invalid (reported
// by the region validation instead).
func bedrockIAMEndpointMessage(auth, baseURL, region string) string {
	if provider.NormalizeBedrockAuth(auth) != provider.BedrockAuthIAM {
		return ""
	}
	if baseURL == "" && !provider.ValidBedrockRegion(region) {
		return ""
	}
	if err := provider.ValidBedrockIAMEndpoint(provider.EffectiveBaseURL(provider.Bedrock, baseURL, region), region); err != nil {
		return "base_url must be a Bedrock Runtime endpoint for the configured region when bedrock_auth is iam"
	}
	return ""
}

// validateBedrockAuthUpdate validates the Bedrock auth combination that results
// from applying a partial update on top of the stored values. It returns an
// empty string when the update does not touch auth-related fields and the
// provider is unchanged (so unrelated edits to legacy rows keep working).
// providerSwitched reports that the update changes the provider to bedrock.
// reqKey is the api_key from the request: nil leaves the stored key, an empty
// string clears it.
func validateBedrockAuthUpdate(storedAuth, storedRole string, storedHasKey, providerSwitched bool, reqAuth, reqRole, reqKey *string) string {
	if reqAuth == nil && reqRole == nil && reqKey == nil && !providerSwitched {
		return ""
	}
	auth := storedAuth
	if reqAuth != nil {
		auth = *reqAuth
	}
	role := storedRole
	if reqRole != nil {
		role = *reqRole
	}
	hasKey := storedHasKey
	if reqKey != nil {
		hasKey = *reqKey != ""
	}
	if provider.NormalizeBedrockAuth(auth) == provider.BedrockAuthIAM && hasKey && reqKey == nil {
		return "bedrock_auth iam requires clearing the stored api_key: send api_key as an empty string"
	}
	return provider.ValidateBedrockAuth(auth, role, hasKey)
}

// hasHTTPScheme reports whether rawURL begins with http:// or https://.
func hasHTTPScheme(rawURL string) bool {
	return strings.HasPrefix(rawURL, "http://") || strings.HasPrefix(rawURL, "https://")
}

// validateBedrockFields returns a non-empty error message when the bedrock
// specific fields of a model or deployment are missing or invalid. modelType
// is the type of the owning model; an empty value is treated as chat.
func validateBedrockFields(region, modelID, modelType string) string {
	switch {
	case region == "":
		return "region is required for bedrock"
	case !provider.ValidBedrockRegion(region):
		return "region is not a valid AWS region"
	case modelID == "":
		return "bedrock_model_id is required for bedrock"
	case !provider.ValidBedrockModelID(modelID):
		return "bedrock_model_id is invalid"
	case modelType != "" && modelType != "chat":
		return "bedrock supports only chat models"
	}
	return ""
}

// TestModelConnection handles POST /api/v1/models/test-connection.
// It probes the upstream provider, with GET /models where it has a models list
// and with a minimal chat request otherwise (azure, vertex, gemini, bedrock),
// to verify connectivity and authentication without persisting any data. A
// request with model_id and
// without api_key is probed with the stored key of that model, provided the
// request points to the destination the key is stored for.
//
// @Summary      Test upstream provider connectivity
// @Description  Probes the provider to verify URL and API key without persisting any data: with its models list, or for azure, vertex, gemini and bedrock with a minimal chat request. model_name is required for gemini and vertex (for a pattern entry the probe calls probe_model, which must match it), azure_deployment for azure, bedrock_model_id for bedrock. With model_id and without api_key (absent or empty) the stored key of that model is used, only when provider and address (for Bedrock without base_url also region) are the saved ones, compared as on saving; if a key is stored and they differ, no request is sent and success is false. A model without a stored key is tested without one. In this case an unknown or deleted model_id answers 404; with an api_key an unknown model_id is ignored. A typed api_key always wins. With model_id, absent gcp_project, gcp_location and probe_model are taken from the saved model when provider is its own. Testing changes nothing. Redirects are not followed: a 3xx answer is reported with success false. azure_deployment, gcp_project and gcp_location must not contain / \ ? # % .. or control characters, and must not be a single dot (400). The HTTP status is 200 whenever the probe could be run; success tells whether the upstream accepted it. When the provider returned a model list, models holds its valid ids (sorted, at most 500), total the number of distinct valid ids and truncated whether models was cut off. Requires system admin.
// @Tags         models
// @Accept       json
// @Produce      json
// @Param        body  body      testConnectionRequest   true  "Connection parameters"
// @Success      200   {object}  testConnectionResponse
// @Failure      400   {object}  swaggerErrorResponse
// @Failure      401   {object}  swaggerErrorResponse
// @Failure      403   {object}  swaggerErrorResponse
// @Failure      404   {object}  swaggerErrorResponse
// @Failure      500   {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models/test-connection [post]
//
// Security notes:
//   - Only http and https URL schemes are accepted; file://, gopher://, etc. are rejected.
//   - HTTP redirects are not followed (testClient.CheckRedirect) to prevent redirect-based SSRF
//     and so that no API key is sent to another address.
//   - A stored API key is only sent to the destination it is stored for (upstreamTarget) and
//     appears in no response, log line or error text.
//   - Raw error details are never returned to the caller. Server-side logs carry
//     only scheme and host of the URL and a static error text.
//   - Private and loopback addresses are intentionally NOT blocked because self-hosted
//     deployments (Ollama, vLLM) commonly run on localhost or RFC-1918 addresses, and
//     this endpoint is restricted to system_admin only.
func (h *Handler) TestModelConnection(c fiber.Ctx) error {
	ctx := c.Context()

	var req testConnectionRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	// keyModel is the saved model whose stored key stands in for the api_key the
	// request lacks. It stays nil when there is no key to use.
	var keyModel *db.Model
	// literalName is true when model_name is the name of a saved exact entry:
	// it is probed as it is, also when it ends with "*".
	literalName := false
	if req.ModelID != "" && (req.APIKey == "" || needsSavedModel(req)) {
		m, err := h.DB.GetModel(ctx, req.ModelID)
		switch {
		case errors.Is(err, db.ErrNotFound):
			// With a typed key the model only completes the request, and a
			// missing one is reported by the checks below.
			if req.APIKey == "" {
				return apierror.NotFound(c, "model not found")
			}
		case err != nil:
			h.Log.ErrorContext(ctx, "test-connection: get model", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to get model")
		default:
			fillStoredProbeFields(&req, m)
			literalName = !m.MatchPrefix && req.ModelName == m.Name
			requestIAM := req.Provider == provider.Bedrock && req.BedrockAuth == provider.BedrockAuthIAM
			storedIAM := m.Provider == provider.Bedrock && m.BedrockAuth == provider.BedrockAuthIAM
			if req.APIKey == "" && m.APIKeyEncrypted != nil && !requestIAM && !storedIAM {
				keyModel = m
			}
		}
	}
	// Checked after the saved model has filled its fields in, so that values
	// from the config file are checked as well.
	if msg := validateUpstreamPathFields(&req.AzureDeployment, &req.GCPProject, &req.GCPLocation); msg != "" {
		return apierror.BadRequest(c, msg)
	}
	if req.BaseURL == "" && req.Provider == provider.Bedrock {
		// Surface missing or invalid region/model ID with a specific message
		// before falling back to the generic base_url error.
		if msg, ok := validateProviderIdentity(req); !ok {
			return c.JSON(testConnectionResponse{Success: false, Message: msg})
		}
	}
	if req.Provider == provider.Bedrock {
		// Same auth rules as create, applied before any probe is sent.
		if msg, ok := validateProviderIdentity(req); !ok {
			return c.JSON(testConnectionResponse{Success: false, Message: msg})
		}
		if msg := provider.ValidateBedrockAuth(req.BedrockAuth, req.BedrockRoleARN, req.APIKey != "" || keyModel != nil); msg != "" {
			return apierror.BadRequest(c, msg)
		}
		if !provider.ValidBedrockBaseURLShape(req.BaseURL) {
			return apierror.BadRequest(c, "base_url must not contain a query string or fragment")
		}
		if msg := bedrockIAMEndpointMessage(req.BedrockAuth, req.BaseURL, req.Region); msg != "" {
			return apierror.BadRequest(c, msg)
		}
	}
	req.BaseURL = provider.EffectiveBaseURL(req.Provider, req.BaseURL, req.Region)
	if req.BaseURL == "" {
		return apierror.BadRequest(c, "base_url is required")
	}

	// Validate scheme — only http and https are permitted.
	parsed, err := url.Parse(req.BaseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return c.JSON(testConnectionResponse{
			Success: false,
			Message: "base_url must use http or https",
		})
	}

	// Reject providers whose probe URL requires an identity field (project,
	// location, model name, or deployment name) that was not supplied, before
	// issuing a doomed upstream call built from empty path segments.
	if msg, ok := validateProviderIdentity(req); !ok {
		return c.JSON(testConnectionResponse{
			Success: false,
			Message: msg,
		})
	}

	// The stored key is read last, when everything that decides where the probe
	// goes is final, and compared the way saving compares.
	if keyModel != nil {
		saved := upstreamTarget{provider: keyModel.Provider, baseURL: keyModel.BaseURL, region: keyModel.Region}
		probed := upstreamTarget{provider: req.Provider, baseURL: req.BaseURL, region: req.Region}
		if saved.destination() != probed.destination() {
			return c.JSON(testConnectionResponse{Success: false, Message: storedKeyElsewhereMessage})
		}
		plaintext, err := h.decryptModelAPIKey(keyModel)
		if err != nil {
			h.Log.ErrorContext(ctx, "test-connection: decrypt api key", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to decrypt model api key")
		}
		req.APIKey = plaintext
	}

	// A chat probe names its model in the URL, so for a pattern entry it calls
	// the probe model. Probes with the models list name no model.
	probeModelName := req.ModelName
	if (req.Provider == "gemini" || req.Provider == "vertex") && !literalName && modelpattern.IsPattern(req.ModelName) {
		if !modelpattern.Match(req.ModelName, req.ProbeModel) {
			return c.JSON(testConnectionResponse{
				Success: false,
				Message: "a pattern entry is tested with its probe model: set a probe_model that matches the pattern",
			})
		}
		probeModelName = req.ProbeModel
	}

	// Use a background context with an explicit timeout so the outbound request
	// is not cancelled if the Fiber request context is recycled.
	reqCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	target := health.ProbeTarget{
		ModelName:       probeModelName,
		Provider:        req.Provider,
		BaseURL:         req.BaseURL,
		APIKey:          req.APIKey,
		AzureDeployment: req.AzureDeployment,
		AzureAPIVersion: req.AzureAPIVersion,
		GCPProject:      req.GCPProject,
		GCPLocation:     req.GCPLocation,
		Region:          req.Region,
		BedrockModelID:  req.BedrockModelID,
		BedrockAuth:     req.BedrockAuth,
		BedrockRoleARN:  req.BedrockRoleARN,
	}
	if req.Provider != provider.Bedrock {
		target.BedrockAuth = ""
		target.BedrockRoleARN = ""
	}

	// Probe the provider the same way the proxy hot path would actually talk
	// to it. A models-list probe is preferred (it needs no model identity and
	// mirrors the historical behaviour for OpenAI-compatible providers and
	// Anthropic); providers with no meaningful models-list equivalent (azure,
	// vertex, gemini) fall back to a minimal chat probe. isModelsListProbe
	// records which intent actually built the request, explicitly, at the
	// point the choice is made — the response is later parsed for a model
	// count only when this is true, rather than inferring probe intent from
	// httpReq.Method (an implementation detail of BuildProbeRequest that a
	// future GET-based intent could misparse).
	isModelsListProbe := true
	httpReq, err := health.BuildProbeRequest(reqCtx, health.IntentModelsList, target)
	if errors.Is(err, health.ErrProbeNotApplicable) {
		isModelsListProbe = false
		httpReq, err = health.BuildProbeRequest(reqCtx, health.IntentChat, target)
	}
	if err != nil {
		h.Log.WarnContext(ctx, "test-connection: build request failed",
			slog.String("url", sanitize.URL(req.BaseURL)),
			slog.String("error", "invalid request URL"),
		)
		return c.JSON(testConnectionResponse{
			Success: false,
			Message: "Invalid base URL format",
		})
	}

	if signErr := health.SignProbeRequest(reqCtx, h.AWSSigner, httpReq, target); signErr != nil {
		h.Log.WarnContext(ctx, "test-connection: bedrock iam signing failed",
			slog.String("provider", req.Provider),
		)
		return c.JSON(testConnectionResponse{
			Success: false,
			Message: "Bedrock IAM credentials unavailable",
		})
	}

	resp, err := testClient.Do(httpReq)
	if err != nil {
		h.Log.WarnContext(ctx, "test-connection: request failed",
			slog.String("url", sanitize.URL(req.BaseURL)),
			slog.String("error", proxy.TransportErrText(err)),
		)
		return c.JSON(testConnectionResponse{
			Success: false,
			Message: "Unable to reach the provided URL",
		})
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return c.JSON(testConnectionResponse{
			Success: false,
			Message: "authentication failed (HTTP " + strconv.Itoa(resp.StatusCode) + ")",
		})
	}

	// A redirect is not followed, so neither the address nor the key has been
	// verified. The Location header is not repeated: it can carry credentials.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return c.JSON(testConnectionResponse{
			Success: false,
			Message: "the address redirects (HTTP " + strconv.Itoa(resp.StatusCode) +
				"), which is not followed; enter the final address",
		})
	}

	if resp.StatusCode >= 400 {
		return c.JSON(testConnectionResponse{
			Success: false,
			Message: "server returned HTTP " + strconv.Itoa(resp.StatusCode),
		})
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, testConnectionMaxBody))
	if readErr != nil {
		h.Log.WarnContext(ctx, "test-connection: read response failed",
			slog.String("url", sanitize.URL(req.BaseURL)),
			slog.String("error", proxy.TransportErrText(readErr)),
		)
		return c.JSON(testConnectionResponse{
			Success: true,
			Message: "connected successfully.",
		})
	}

	// Only a models-list probe response has the OpenAI models-list envelope;
	// a chat-probe fallback response (issued for azure/vertex/gemini) has a
	// different shape and is not parsed for a model count.
	if isModelsListProbe {
		var modelsResp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			HasMore bool `json:"has_more"`
		}

		total, truncated := 0, false
		if err := jsonx.Unmarshal(body, &modelsResp); err == nil && len(modelsResp.Data) > 0 {
			ids := make([]string, len(modelsResp.Data))
			for i, d := range modelsResp.Data {
				ids[i] = d.ID
			}
			models, n := modelIDsFromList(ids)
			if n > 0 {
				truncated = n > len(models) || modelsResp.HasMore
				msg := fmt.Sprintf("connected successfully. %d models available.", n)
				if modelsResp.HasMore {
					msg = fmt.Sprintf("connected successfully. at least %d models available.", n)
				}
				return c.JSON(testConnectionResponse{
					Success:   true,
					Message:   msg,
					Models:    models,
					Total:     &n,
					Truncated: &truncated,
				})
			}
		}
		return c.JSON(testConnectionResponse{
			Success:   true,
			Message:   "connected successfully.",
			Total:     &total,
			Truncated: &truncated,
		})
	}

	return c.JSON(testConnectionResponse{
		Success: true,
		Message: "connected successfully.",
	})
}
