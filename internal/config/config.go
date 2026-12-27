// Package config handles loading, environment variable interpolation, defaulting,
// and validation of the VoidLLM configuration file (voidllm.yaml).
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/internal/provider"
	"github.com/voidmind-io/voidllm/pkg/sanitize"
	"gopkg.in/yaml.v3"
)

// Config is the top-level configuration structure for VoidLLM.
type Config struct {
	Server     ServerConfig      `yaml:"server"`
	Database   DatabaseConfig    `yaml:"database"`
	Cache      CacheConfig       `yaml:"cache"`
	Redis      RedisConfig       `yaml:"redis"`
	Models     []ModelConfig     `yaml:"models"`
	MCPServers []MCPServerConfig `yaml:"mcp_servers"`
	Settings   SettingsConfig    `yaml:"settings"`
	Logging    LoggingConfig     `yaml:"logging"`
}

// ServerConfig holds configuration for both the proxy and admin HTTP servers.
type ServerConfig struct {
	Proxy ProxyConfig `yaml:"proxy"`
	Admin AdminConfig `yaml:"admin"`
	// TrustedProxies lists the reverse proxies whose forwarded client address
	// is believed. Entries are IP addresses, CIDR ranges, or the keywords
	// "private", "loopback" and "linklocal". Every address inside a listed
	// range is skipped when the forwarded header is read, so list only the
	// proxies themselves. Empty (the default) means the TCP
	// peer address is always used as the client address.
	TrustedProxies []string `yaml:"trusted_proxies"`
	// ProxyHeader is the request header that carries the client address when
	// TrustedProxies is set. Default "X-Forwarded-For".
	ProxyHeader string `yaml:"proxy_header"`
	// PublicURL is the externally reachable base URL of this VoidLLM
	// instance, for example "https://llm.example.com". It is optional. Per-user
	// OAuth login to MCP servers needs it, because the OAuth redirect URI and
	// client metadata document are derived from it. When set it must be an
	// https URL with a host and no path, query, fragment or trailing slash.
	PublicURL string `yaml:"public_url"`
	// OAuthClientMetadataURL is the https URL where the OAuth client metadata
	// document of this instance is hosted when it cannot be fetched from
	// public_url, for example because the instance is internal. The hosted
	// document must equal what VoidLLM serves at /oauth/client-metadata.json
	// (with this URL as its client_id). Optional; requires public_url.
	OAuthClientMetadataURL string `yaml:"oauth_client_metadata_url"`
}

// DefaultProxyHeader is the default server.proxy_header.
const DefaultProxyHeader = "X-Forwarded-For"

// TrustedProxySet is the parsed form of server.trusted_proxies.
type TrustedProxySet struct {
	// Addresses holds the IP and CIDR entries as written.
	Addresses []string
	// Private, Loopback and LinkLocal are set by the matching keywords.
	Private, Loopback, LinkLocal bool
}

// IsHeaderToken reports whether s is a valid HTTP field name, which RFC 9110
// section 5.6.2 defines as a non-empty token of tchar characters.
func IsHeaderToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", ch) >= 0:
		default:
			return false
		}
	}
	return true
}

// ParseTrustedProxies validates the entries of server.trusted_proxies and
// splits them into explicit addresses and keyword flags.
func ParseTrustedProxies(entries []string) (TrustedProxySet, error) {
	var set TrustedProxySet
	var errs []error
	for i, raw := range entries {
		e := strings.TrimSpace(raw)
		switch strings.ToLower(e) {
		case "private":
			set.Private = true
			continue
		case "loopback":
			set.Loopback = true
			continue
		case "linklocal":
			set.LinkLocal = true
			continue
		}
		if e == "" {
			errs = append(errs, fmt.Errorf("server.trusted_proxies[%d]: must not be empty", i))
			continue
		}
		if strings.Contains(e, "/") {
			if _, _, err := net.ParseCIDR(e); err != nil {
				errs = append(errs, fmt.Errorf("server.trusted_proxies[%d]: invalid CIDR %q", i, e))
				continue
			}
		} else if net.ParseIP(e) == nil {
			errs = append(errs, fmt.Errorf("server.trusted_proxies[%d]: %q is not an IP address, CIDR range or one of private, loopback, linklocal", i, e))
			continue
		}
		set.Addresses = append(set.Addresses, e)
	}
	if err := errors.Join(errs...); err != nil {
		return TrustedProxySet{}, err
	}
	return set, nil
}

// ProxyConfig holds configuration for the proxy (hot path) HTTP server.
type ProxyConfig struct {
	Port              int           `yaml:"port"`
	ReadTimeout       time.Duration `yaml:"read_timeout"`
	WriteTimeout      time.Duration `yaml:"write_timeout"`
	IdleTimeout       time.Duration `yaml:"idle_timeout"`
	MaxRequestBody    int           `yaml:"max_request_body"`    // bytes, 0 = use default
	MaxResponseBody   int           `yaml:"max_response_body"`   // bytes, 0 = use default
	MaxStreamDuration time.Duration `yaml:"max_stream_duration"` // 0 = use default (5m)
	DrainTimeout      time.Duration `yaml:"drain_timeout"`       // graceful shutdown drain window; default 25s
}

// DefaultAdminMaxRequestBody is the default server.admin.max_request_body in
// bytes (8 MiB).
const DefaultAdminMaxRequestBody = 8 * 1024 * 1024

// AdminConfig holds configuration for the admin HTTP server.
type AdminConfig struct {
	Port int       `yaml:"port"`
	TLS  TLSConfig `yaml:"tls"`
	// MaxRequestBody is the largest request body, in bytes, the admin server
	// accepts in dual-port mode (0 = default of 8 MiB, capped at the proxy
	// limit). It also bounds Playground requests with attachments there. In
	// single-port mode the proxy limit applies instead.
	MaxRequestBody int `yaml:"max_request_body"`
}

// TLSConfig holds TLS certificate configuration for the admin server.
type TLSConfig struct {
	Enabled bool   `yaml:"enabled"`
	Cert    string `yaml:"cert"`
	Key     string `yaml:"key"`
}

// DatabaseConfig holds configuration for the primary data store.
type DatabaseConfig struct {
	Driver          string        `yaml:"driver"`
	DSN             string        `yaml:"dsn"`
	MaxOpenConns    int           `yaml:"max_open_conns"`
	MaxIdleConns    int           `yaml:"max_idle_conns"`
	ConnMaxLifetime time.Duration `yaml:"conn_max_lifetime"`
}

// LogValue implements slog.LogValuer to prevent the DSN (which may contain
// credentials) from appearing in logs.
func (d DatabaseConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("driver", d.Driver),
		slog.String("dsn", "[REDACTED]"),
		slog.Int("max_open_conns", d.MaxOpenConns),
		slog.Int("max_idle_conns", d.MaxIdleConns),
	)
}

// CacheConfig holds TTL settings for the in-memory cache.
type CacheConfig struct {
	KeyTTL   time.Duration `yaml:"key_ttl"`
	ModelTTL time.Duration `yaml:"model_ttl"`
	AliasTTL time.Duration `yaml:"alias_ttl"`
}

// RedisConfig holds configuration for the optional Redis integration.
type RedisConfig struct {
	Enabled   bool   `yaml:"enabled"`
	URL       string `yaml:"url"`
	KeyPrefix string `yaml:"key_prefix"`
}

// DeploymentConfig defines a single deployment endpoint within a multi-deployment model.
// When a ModelConfig has one or more deployments, the proxy selects among them using
// the strategy defined on the parent ModelConfig.
type DeploymentConfig struct {
	// Name is a unique identifier for this deployment within the model (required).
	Name string `yaml:"name"`
	// Provider is the upstream provider for this deployment (required).
	Provider string `yaml:"provider"`
	// BaseURL is the base URL for this deployment's API endpoint (required).
	BaseURL string `yaml:"base_url"`
	// APIKey is the API key for this deployment. Redacted in logs.
	APIKey string `yaml:"api_key" json:"-"`
	// AzureDeployment is the Azure deployment name. Required when provider is "azure".
	AzureDeployment string `yaml:"azure_deployment"`
	// AzureAPIVersion is the Azure API version string used in request URLs.
	AzureAPIVersion string `yaml:"azure_api_version"`
	// GCPProject is the Google Cloud project ID. Required when provider is "vertex".
	GCPProject string `yaml:"gcp_project" json:"gcp_project,omitempty"`
	// GCPLocation is the Google Cloud region (e.g. "us-central1"). Required when provider is "vertex".
	GCPLocation string `yaml:"gcp_location" json:"gcp_location,omitempty"`
	// Region is the AWS region (e.g. "eu-central-1"). Required when provider is "bedrock".
	Region string `yaml:"region" json:"region,omitempty"`
	// BedrockModelID is the Bedrock model ID, inference profile ID or ARN. Required when provider is "bedrock".
	BedrockModelID string `yaml:"bedrock_model_id" json:"bedrock_model_id,omitempty"`
	// BedrockAuth selects the Bedrock authentication mode: "api_key" (default) or "iam".
	BedrockAuth string `yaml:"bedrock_auth" json:"bedrock_auth,omitempty"`
	// BedrockRoleARN is an optional IAM role to assume. Only valid with bedrock_auth "iam".
	BedrockRoleARN string `yaml:"bedrock_role_arn" json:"bedrock_role_arn,omitempty"`
	// Weight is the relative routing weight for the "weighted" strategy.
	// A value of 0 means this deployment is only used as a fallback when all
	// weighted deployments are unavailable.
	Weight int `yaml:"weight"`
	// Priority is the preference rank for the "priority" strategy. Lower
	// values indicate higher priority.
	Priority int `yaml:"priority"`
	// PIIFilter explicitly enables or disables PII anonymization for requests
	// routed to this deployment. When set it overrides both the model-level
	// pii_filter and the network-based default (see ModelConfig.PIIFilter).
	// nil means "not set — defer to model-level flag or network default".
	PIIFilter *bool `yaml:"pii_filter"`
	// FunctionalProbe overrides the model-level functional_probe for this
	// deployment. true probes this deployment with a real (billable) request,
	// false never does. nil means "not set - inherit the model-level value".
	// The global settings.health_check.functional.enabled stays the master switch.
	FunctionalProbe *bool `yaml:"functional_probe"`
}

// LogValue implements slog.LogValuer to prevent API keys from appearing in logs.
func (d DeploymentConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("name", d.Name),
		slog.String("provider", d.Provider),
		slog.String("base_url", sanitize.URL(d.BaseURL)),
		slog.String("api_key", "[REDACTED]"),
	)
}

// ModelConfig defines a single model entry in the static model registry.
type ModelConfig struct {
	Name     string `yaml:"name"`
	Provider string `yaml:"provider"`
	// "completion", "image", "audio_transcription", or "tts". Defaults to "chat".
	Type             string        `yaml:"type"`
	BaseURL          string        `yaml:"base_url"`
	APIKey           string        `yaml:"api_key" json:"-"`
	Aliases          []string      `yaml:"aliases"`
	MaxContextTokens int           `yaml:"max_context_tokens"`
	Pricing          PricingConfig `yaml:"pricing"`
	AzureDeployment  string        `yaml:"azure_deployment"`
	AzureAPIVersion  string        `yaml:"azure_api_version"`
	// GCPProject is the Google Cloud project ID. Required when provider is "vertex".
	GCPProject string `yaml:"gcp_project" json:"gcp_project,omitempty"`
	// GCPLocation is the Google Cloud region (e.g. "us-central1"). Required when provider is "vertex".
	GCPLocation string `yaml:"gcp_location" json:"gcp_location,omitempty"`
	// Region is the AWS region (e.g. "eu-central-1"). Required when provider is "bedrock".
	Region string `yaml:"region" json:"region,omitempty"`
	// BedrockModelID is the Bedrock model ID, inference profile ID or ARN. Required when provider is "bedrock".
	BedrockModelID string `yaml:"bedrock_model_id" json:"bedrock_model_id,omitempty"`
	// BedrockAuth selects the Bedrock authentication mode: "api_key" (default) or "iam".
	BedrockAuth string `yaml:"bedrock_auth" json:"bedrock_auth,omitempty"`
	// BedrockRoleARN is an optional IAM role to assume. Only valid with bedrock_auth "iam".
	BedrockRoleARN string `yaml:"bedrock_role_arn" json:"bedrock_role_arn,omitempty"`
	// Timeout is the per-model upstream timeout as a duration string (e.g. "30s",
	// "2m"). When non-empty it overrides the global stream/response timeout for
	// this model. Zero or empty means use the global default.
	Timeout string `yaml:"timeout"`
	// DropParams lists top-level request parameters (e.g. temperature, top_p)
	// removed from the request body before it is forwarded upstream. Allowed
	// names are defined in the dropparams package.
	DropParams []string `yaml:"drop_params"`
	// Strategy is the deployment selection strategy used when Deployments is
	// non-empty. Valid values: round-robin, least-latency, weighted, priority.
	Strategy string `yaml:"strategy"`
	// MaxRetries is the number of times the proxy will retry a failed upstream
	// request across the available deployments. Must be >= 0.
	MaxRetries int `yaml:"max_retries"`
	// Fallback is the canonical name (or alias) of another model to retry
	// when all deployments of this model are unavailable. Resolved at
	// registry build time. Empty disables fallback for this model.
	Fallback string `yaml:"fallback" json:"fallback,omitempty"`
	// Deployments is the list of backend endpoints for this model. When set,
	// the model-level Provider and BaseURL fields are ignored in favour of the
	// per-deployment values, and Strategy must be set.
	Deployments []DeploymentConfig `yaml:"deployments"`
	// PIIFilter explicitly enables or disables PII anonymization for requests
	// routed to this model. When set it overrides the network-based default
	// (public destination = anonymize, private destination = pass through).
	// A per-deployment pii_filter takes precedence over this model-level flag.
	// nil means "not set — use the network-based default".
	PIIFilter *bool `yaml:"pii_filter"`
	// FunctionalProbe controls whether functional health probes (real,
	// billable requests) are sent for this model. true probes, false never
	// probes, nil follows the global settings.health_check.functional.enabled.
	// The global switch stays the master switch: when it is off no functional
	// probes run regardless of this flag. A per-deployment value overrides it.
	FunctionalProbe *bool `yaml:"functional_probe"`
	// Match selects how the name is matched against requested model ids:
	// empty for an exact name (the default), "prefix" for a pattern entry whose
	// name ends with a single "*" and serves every id with that prefix.
	Match string `yaml:"match" json:"match,omitempty"`
	// ProbeModel is the concrete model id used for functional health probes of
	// a pattern entry (match: prefix). Empty means a pattern entry
	// gets no functional probe. It must match the pattern.
	ProbeModel string `yaml:"probe_model" json:"probe_model,omitempty"`
}

// MatchPrefix is the value of ModelConfig.Match that makes a model a pattern entry.
const MatchPrefix = "prefix"

// IsPattern reports whether the model is a pattern entry: match is "prefix".
func (m ModelConfig) IsPattern() bool { return m.Match == MatchPrefix }

// LogValue implements slog.LogValuer to prevent API keys from appearing in logs.
func (m ModelConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("name", m.Name),
		slog.String("provider", m.Provider),
		slog.String("base_url", sanitize.URL(m.BaseURL)),
		slog.String("api_key", "[REDACTED]"),
	)
}

// PricingConfig holds per-million-token pricing for a model.
type PricingConfig struct {
	InputPer1M  float64 `yaml:"input_per_1m"`
	OutputPer1M float64 `yaml:"output_per_1m"`
	// CachedInputPer1M is the price per million cached-read prompt tokens
	// (tokens served from an upstream prompt cache). Zero means "not
	// configured"; the cost formula falls back to InputPer1M for that bucket
	// rather than pricing it at zero.
	CachedInputPer1M float64 `yaml:"cached_input_per_1m"`
	// CacheWritePer1M is the price per million cache-write prompt tokens
	// (Anthropic's cache_creation_input_tokens — tokens spent populating the
	// prompt cache, billed above the normal input rate). Zero means "not
	// configured"; the cost formula falls back to InputPer1M for that bucket.
	// Always zero-cost in practice for providers without a cache-write
	// concept (OpenAI, Gemini), since they never report cache-write tokens.
	CacheWritePer1M float64 `yaml:"cache_write_per_1m"`
}

// LoggingConfig controls log output level and format.
type LoggingConfig struct {
	// Level sets the minimum log level. Valid values: debug, info, warn, error.
	Level string `yaml:"level"`
	// Format sets the log output format. Valid values: json (default), text (local dev).
	Format string `yaml:"format"`
}

// BootstrapConfig controls the default org, user, and admin email created on
// first startup when settings.admin_key is set and the database is empty.
type BootstrapConfig struct {
	// OrgName is the display name of the default organization. Defaults to "Default".
	OrgName string `yaml:"org_name"`
	// OrgSlug is the URL-safe slug for the default organization. Defaults to a
	// slug derived from OrgName.
	OrgSlug string `yaml:"org_slug"`
	// AdminEmail is the email address of the initial system-admin user.
	// Defaults to "admin@voidllm.local".
	AdminEmail string `yaml:"admin_email"`
}

// AuditConfig controls the enterprise audit logging subsystem.
type AuditConfig struct {
	// Enabled controls whether audit events are recorded. Defaults to false.
	Enabled bool `yaml:"enabled"`
	// BufferSize sets the capacity of the async event channel. Defaults to 500.
	BufferSize int `yaml:"buffer_size"`
	// FlushInterval is how often buffered events are written to the database.
	// Defaults to 5 seconds.
	FlushInterval time.Duration `yaml:"flush_interval"`
}

// CircuitBreakerConfig holds per-model circuit breaker configuration.
type CircuitBreakerConfig struct {
	// Enabled activates circuit breaker functionality. Defaults to false.
	Enabled bool `yaml:"enabled"`
	// Threshold is the number of consecutive upstream failures required before
	// the circuit opens and starts rejecting requests. Defaults to 5.
	Threshold int `yaml:"threshold"`
	// Timeout is how long the circuit stays open before transitioning to
	// half-open to probe for recovery. Defaults to 30 seconds.
	Timeout time.Duration `yaml:"timeout"`
	// HalfOpenMax is the maximum number of concurrent probe requests allowed
	// while the circuit is in half-open state. Defaults to 1.
	HalfOpenMax int `yaml:"half_open_max"`
}

// OTelConfig holds OpenTelemetry tracing configuration. Tracing is an
// enterprise feature; the Enabled flag is ignored unless a valid enterprise
// license with the otel_tracing feature is present.
type OTelConfig struct {
	// Enabled activates OpenTelemetry trace export. Requires an enterprise
	// license with the otel_tracing feature.
	Enabled bool `yaml:"enabled"`
	// Endpoint is the OTLP/gRPC collector address (host:port). Defaults to
	// "localhost:4317".
	Endpoint string `yaml:"endpoint"`
	// Insecure disables TLS on the gRPC connection to the collector. Suitable
	// for local collectors running without TLS (e.g. Jaeger all-in-one).
	Insecure bool `yaml:"insecure"`
	// SampleRate is the fraction of traces to export, in the range [0.0, 1.0].
	// 1.0 exports all traces; 0.0 exports none. Defaults to 1.0.
	// A pointer is used so that an explicit 0.0 can be distinguished from
	// the zero value after unmarshalling.
	SampleRate *float64 `yaml:"sample_rate"`
}

// SSOConfig holds configuration for OIDC/OAuth2 single sign-on.
// SSO/OIDC is an enterprise feature gated by license.FeatureSSOOIDC.
type SSOConfig struct {
	// Enabled controls whether the OIDC login flow is active.
	Enabled bool `yaml:"enabled"`
	// Issuer is the OIDC provider's issuer URL used for Discovery (e.g. "https://accounts.google.com").
	Issuer string `yaml:"issuer"`
	// ClientID is the OAuth2 client identifier registered with the identity provider.
	ClientID string `yaml:"client_id"`
	// ClientSecret is the OAuth2 client secret. It is redacted in logs.
	ClientSecret string `yaml:"client_secret" json:"-"`
	// RedirectURL is the absolute callback URL registered with the identity provider
	// (e.g. "https://voidllm.example.com/api/v1/auth/oidc/callback").
	RedirectURL string `yaml:"redirect_url"`
	// Scopes is the list of OAuth2 scopes to request. Defaults to ["openid", "email", "profile"].
	Scopes []string `yaml:"scopes"`
	// AllowedDomains restricts login to email addresses belonging to these domains.
	// An empty slice allows any email domain.
	AllowedDomains []string `yaml:"allowed_domains"`
	// AllowMissingEmailVerified accepts ID tokens that carry an email address but
	// no email_verified claim. A claim that is present and not true is refused
	// regardless. The check applies to tokens with an email address only. Enable
	// it only for a provider trusted to report correct email addresses. Defaults
	// to false.
	AllowMissingEmailVerified bool `yaml:"allow_missing_email_verified"`
	// AutoProvision controls whether users without a matching DB record are created
	// automatically on first login. When false, unrecognized users are redirected to
	// /login?error=not_provisioned.
	AutoProvision bool `yaml:"auto_provision"`
	// DefaultRole is the RBAC role assigned to auto-provisioned users.
	// Defaults to "member".
	DefaultRole string `yaml:"default_role"`
	// DefaultOrgSlug is the slug of the organization that auto-provisioned users are
	// added to. When empty, the first active organization is used.
	DefaultOrgSlug string `yaml:"default_org_slug"`
	// GroupSync enables automatic team membership synchronization based on the
	// group claim in the ID token. When true, the user's team memberships are
	// updated to match the groups listed in the token on every login.
	GroupSync bool `yaml:"group_sync"`
	// GroupClaim is the ID token claim key that contains the user's group list.
	// Defaults to "groups".
	GroupClaim string `yaml:"group_claim"`
}

// LogValue implements slog.LogValuer to prevent the client secret from appearing in logs.
func (s SSOConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Bool("enabled", s.Enabled),
		slog.String("issuer", s.Issuer),
		slog.String("client_id", s.ClientID),
		slog.String("client_secret", "[REDACTED]"),
		slog.String("redirect_url", s.RedirectURL),
	)
}

// MCPServerConfig defines a single MCP server entry in the static registry.
// Servers declared here are upserted into the database at startup with
// source="yaml". API-created servers (source="api") are never overwritten by
// YAML entries.
type MCPServerConfig struct {
	// Name is the human-readable display name of the MCP server (required).
	Name string `yaml:"name"`
	// Alias is the stable short identifier used in URLs and tool call logs (required).
	// Must be lowercase alphanumeric and hyphens, e.g. "github".
	Alias string `yaml:"alias"`
	// URL is the base endpoint of the MCP server (required). Must start with
	// http:// or https://.
	URL string `yaml:"url"`
	// AuthType controls how VoidLLM authenticates to the upstream server.
	// Valid values: "none", "bearer", "header", "oauth". Defaults to "none" when empty.
	AuthType string `yaml:"auth_type"`
	// AuthHeader is the HTTP header name used when AuthType is "header".
	AuthHeader string `yaml:"auth_header"`
	// AuthToken is the plaintext credential. It is encrypted with AES-256-GCM
	// before being written to the database and is redacted from all logs.
	AuthToken string `yaml:"auth_token" json:"-"`

	// OAuth Client Credentials Flow fields. Required when AuthType is "oauth".
	// OAuthClientSecret is encrypted with AES-256-GCM before storage.
	OAuthTokenURL     string `yaml:"oauth_token_url"`
	OAuthClientID     string `yaml:"oauth_client_id"`
	OAuthClientSecret string `yaml:"oauth_client_secret" json:"-"`
	OAuthScopes       string `yaml:"oauth_scopes"`

	// ProtocolVersion pins the MCP protocol era for this server: "auto" (the
	// default, also what an empty value normalizes to) probes the upstream via
	// server/discover, falling back to a legacy initialize handshake when
	// needed. Any other value must be one of mcp.SupportedVersions() and skips
	// that probe entirely. Only needed when auto-detection guesses wrong for a
	// specific upstream — see docs/mcp/servers.md.
	ProtocolVersion string `yaml:"protocol_version"`
}

// LogValue implements slog.LogValuer to prevent the auth token and OAuth client
// secret from appearing in log output.
func (c MCPServerConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("name", c.Name),
		slog.String("alias", c.Alias),
		slog.String("url", sanitize.URL(c.URL)),
		slog.String("auth_token", "[REDACTED]"),
		slog.String("oauth_client_secret", "[REDACTED]"),
	)
}

// CodeModeConfig controls the sandboxed JavaScript execution runtime used
// by Code Mode to orchestrate multiple MCP tool calls in a single script.
type CodeModeConfig struct {
	// Enabled is the master switch for Code Mode. When false, the execute_code,
	// list_servers, and search_tools MCP tools are not registered.
	// A nil pointer means "not configured" and defaults to false at startup —
	// Code Mode must be explicitly opted in to.
	Enabled *bool `yaml:"enabled"`
	// MemoryLimitMB is the maximum memory (in megabytes) a single Code Mode
	// execution may consume inside the WASM sandbox. Default: 16.
	MemoryLimitMB int `yaml:"memory_limit_mb"`
	// Timeout is the maximum wall-clock duration for a single Code Mode
	// execution, including all tool calls. Default: 30s.
	Timeout time.Duration `yaml:"timeout"`
	// PoolSize is the number of pre-warmed QuickJS runtimes kept in the pool.
	// Each runtime handles one concurrent execution. Default: 8.
	PoolSize int `yaml:"pool_size"`
	// MaxToolCalls is the maximum number of MCP tool calls allowed within a
	// single Code Mode execution. Prevents runaway scripts from making
	// unbounded upstream calls. Default: 50. Valid range: [1, 1000].
	MaxToolCalls int `yaml:"max_tool_calls"`
	// SchemaTTL is the maximum age of an inferred output schema before it is
	// re-inferred on the next tool call. Defaults to 168h (7 days) when unset.
	// Set explicitly to 0 to disable re-inference after the first successful
	// inference. Pointer type lets the YAML parser distinguish "absent"
	// (apply default) from "explicitly zero" (never re-infer).
	SchemaTTL *time.Duration `yaml:"schema_ttl"`
}

// IsEnabled returns true only when Code Mode has been explicitly enabled via
// configuration. A nil pointer (field absent from YAML) returns false so that
// Code Mode is opt-in rather than on by default.
func (c CodeModeConfig) IsEnabled() bool {
	if c.Enabled == nil {
		return false
	}
	return *c.Enabled
}

// MCPHealthConfig holds configuration for the MCP server health monitoring subsystem.
type MCPHealthConfig struct {
	// Enabled controls whether periodic health probes are sent to registered
	// MCP servers. Defaults to true when not set. A pointer is used so that an
	// explicit "enabled: false" in YAML can be distinguished from the zero value
	// after unmarshalling.
	Enabled *bool `yaml:"enabled"`
	// Interval is how often each registered MCP server is probed via a
	// tools/list JSON-RPC request. Defaults to 60 seconds.
	Interval time.Duration `yaml:"interval"`
}

// MCPConfig holds configuration for the MCP Gateway subsystem.
type MCPConfig struct {
	// CallTimeout is the maximum duration for a single proxied MCP tool call.
	// Defaults to 30 seconds. This bounds internal/mcp.HTTPTransport.Call —
	// VoidLLM's own buffered round trips (ListTools, CallMCPTool, the
	// built-in tool fetcher) — never the transparent streaming proxy path
	// (HandleMCPProxy), which has no total-duration limit at all; see
	// StreamIdleTimeout.
	CallTimeout time.Duration `yaml:"call_timeout"`
	// StreamIdleTimeout bounds internal/mcp.HTTPTransport.Forward — the
	// transparent streaming proxy path (HandleMCPProxy) — but as an IDLE
	// timeout, not a total-duration one: the timer resets on every byte read
	// from the upstream, so a long-lived subscriptions/listen response
	// (docs/mcp-v2.md §3.4) that keeps producing notifications, or the
	// periodic SSE keep-alive comment lines the spec recommends servers send
	// on such a stream, never trips it. Only genuine silence for this long
	// does. Defaults to 120 seconds. A total-duration limit here would abort
	// every healthy, long-running subscription.
	StreamIdleTimeout time.Duration `yaml:"stream_idle_timeout"`
	// StreamMaxBytes bounds the aggregate number of bytes
	// internal/mcp.HTTPTransport.Forward (the transparent streaming proxy
	// path, HandleMCPProxy) will relay from a single upstream response before
	// ending the stream — the byte-size counterpart to StreamIdleTimeout's
	// idle-duration bound: an upstream that trickles data just under the idle
	// timeout, or that simply never stops, would otherwise hold the
	// connection open indefinitely regardless of StreamIdleTimeout. A pointer
	// distinguishes "not set in YAML" (defaults to 100 MiB, see
	// EffectiveStreamMaxBytes) from an explicit "0", which means unbounded —
	// no byte limit at all. Exceeding the limit ends the stream exactly like
	// any other transport-level break (docs/mcp-v2.md §3.9: the caller
	// retries as a new request) — no synthetic event is written, and only
	// the byte-count classification the zero-knowledge contract
	// (docs/mcp-v2.md §11.5) allows is logged, at Debug level. Operators
	// running very long-lived subscriptions/listen streams in production may
	// need to raise this, or set it to 0; see docs/configuration.md for the
	// attack-surface trade-off of doing so.
	StreamMaxBytes *int64 `yaml:"stream_max_bytes"`
	// ToolCacheTTL bounds how long mcp.ToolCache considers a server's cached
	// tools/list result fresh WHEN the upstream sent no CacheableResult ttlMs
	// hint at all (MCP 2026-07-28 §5) — which today is every MCP server that
	// has not adopted that revision yet, i.e. most of them. When an upstream
	// does send a ttlMs hint, ToolCache honors that instead (clamped to
	// mcp.minToolFetchInterval..mcp.maxUpstreamToolTTL) and this setting has
	// no effect for that server. Because it is the fallback for the majority
	// of upstreams, not a rarely-hit edge case, raising or lowering it changes
	// real staleness-vs-load-on-the-upstream behavior for most deployments.
	// Defaults to 1 hour when unset (see EffectiveToolCacheTTL); 0 means
	// entries never expire and are only refreshed by an explicit
	// invalidation (config reload, Admin API update, RefreshServer/RefreshAll).
	// A pointer distinguishes "not set in YAML" (apply the 1-hour default)
	// from an explicit "0" (never expire), the same tri-state pattern
	// StreamMaxBytes above and CodeModeConfig.SchemaTTL use.
	ToolCacheTTL *time.Duration `yaml:"tool_cache_ttl"`
	// AllowPrivateURLs disables SSRF protection for MCP server URLs, permitting
	// localhost, private IPs, and link-local addresses. Enable this for internal
	// deployments where MCP servers run on the same network. Default: false.
	// This setting is only configurable via YAML/ENV — not via Admin API/UI.
	AllowPrivateURLs bool `yaml:"allow_private_urls"`
	// Health configures periodic health probing for registered MCP servers.
	Health MCPHealthConfig `yaml:"health"`
	// CodeMode holds configuration for the sandboxed JavaScript execution runtime.
	CodeMode CodeModeConfig `yaml:"code_mode"`
	// AllowedOrigins is the explicit Origin allowlist for MCP endpoints
	// (MCP Streamable HTTP §4.1's mandatory Origin validation, against
	// DNS-rebinding attacks from browser-based clients). Each entry is
	// compared case-insensitively against an inbound Origin header, e.g.
	// "https://app.example.com". Supports ${ENV_VAR} interpolation like the
	// rest of the config.
	//
	// When set, it is the ONLY thing an inbound Origin is checked against —
	// explicit-allow, the same principle VoidLLM applies to model access
	// (an empty allowlist grants nothing). The request's own Host header is
	// never consulted, deliberately: comparing an Origin against the
	// request's Host cannot detect DNS rebinding, because in that attack the
	// attacker controls the DNS record and therefore both headers agree by
	// construction — see internal/api/admin's mcpOriginMiddleware for the
	// full attack walkthrough.
	//
	// When empty (the default), a built-in localhost-only allowlist applies
	// instead: http or https on localhost, 127.0.0.1, or [::1], each with or
	// without an explicit port — see internal/api/admin's
	// isDefaultAllowedOrigin. A deployment reachable from anywhere other than
	// localhost (which describes almost every real deployment: VoidLLM
	// always binds every interface, there is no host-restricted listen
	// option) must set this field to browser-reach the MCP endpoints at all;
	// VoidLLM logs one WARN at startup when the MCP gateway is active and
	// this is left empty, precisely because that is very likely not what an
	// operator serving a real domain wants.
	//
	// Only takes effect when an Origin header is present at all;
	// non-browser callers (CLIs, SDKs, service-to-service integrations)
	// never send one and are unaffected either way.
	AllowedOrigins []string `yaml:"allowed_origins"`
}

// defaultMCPStreamMaxBytes is the byte ceiling MCPConfig.EffectiveStreamMaxBytes
// applies when StreamMaxBytes was never set in YAML at all. See
// MCPConfig.StreamMaxBytes' doc for why an explicit "0" is distinct from
// this and means unbounded instead.
const defaultMCPStreamMaxBytes int64 = 100 << 20 // 100 MiB

// EffectiveStreamMaxBytes returns the resolved byte ceiling for
// HandleMCPProxy's streaming pass-through path: the configured value
// (including an explicit 0, meaning unbounded) when StreamMaxBytes was set,
// or defaultMCPStreamMaxBytes when it was never set at all. Safe to call on a
// zero-value MCPConfig — StreamMaxBytes being nil is exactly the "never set"
// case this method exists to resolve, whether or not setDefaults has run.
func (c MCPConfig) EffectiveStreamMaxBytes() int64 {
	if c.StreamMaxBytes == nil {
		return defaultMCPStreamMaxBytes
	}
	return *c.StreamMaxBytes
}

// defaultToolCacheTTL is the freshness window MCPConfig.EffectiveToolCacheTTL
// applies when ToolCacheTTL was never set in YAML at all. See
// MCPConfig.ToolCacheTTL's doc for why this is the fallback most upstreams
// hit, not an edge case.
const defaultToolCacheTTL = time.Hour

// EffectiveToolCacheTTL returns the resolved freshness window mcp.ToolCache
// falls back to for an upstream that sent no CacheableResult ttlMs hint: the
// configured value (including an explicit 0, meaning entries never expire)
// when ToolCacheTTL was set, or defaultToolCacheTTL when it was never set at
// all. Safe to call on a zero-value MCPConfig — ToolCacheTTL being nil is
// exactly the "never set" case this method exists to resolve, whether or not
// setDefaults has run.
func (c MCPConfig) EffectiveToolCacheTTL() time.Duration {
	if c.ToolCacheTTL == nil {
		return defaultToolCacheTTL
	}
	return *c.ToolCacheTTL
}

// HealthCheckConfig holds configuration for the upstream model health monitoring subsystem.
type HealthCheckConfig struct {
	// Health configures the lightweight GET / reachability probe.
	Health HealthProbeConfig `yaml:"health"`
	// Models configures the GET /models API availability probe.
	Models HealthProbeConfig `yaml:"models"`
	// Functional configures the POST /chat/completions end-to-end probe.
	Functional HealthProbeConfig `yaml:"functional"`
}

// HealthProbeConfig holds the enable flag and polling interval for a single
// health probe level.
type HealthProbeConfig struct {
	// Enabled controls whether this probe level is active.
	Enabled bool `yaml:"enabled"`
	// Interval is how often the probe is executed for each registered model.
	Interval time.Duration `yaml:"interval"`
}

// BudgetAlertsConfig controls budget alert delivery.
type BudgetAlertsConfig struct {
	// AllowPrivateDestinations permits alert destinations on loopback,
	// private and link-local addresses, and plain http. It applies to saving
	// a channel and to every delivery. Default false. It is independent of
	// settings.mcp.allow_private_urls.
	AllowPrivateDestinations bool `yaml:"allow_private_destinations" json:"allow_private_destinations"`
}

// PricingCatalogConfig controls the list price catalog that suggests model
// prices. Prices are only ever suggestions; nothing is applied automatically.
type PricingCatalogConfig struct {
	// CatalogRefresh enables the daily online refresh of the list price
	// catalog from models.dev. Default false: the catalog bundled with the
	// binary is used and no network request is made.
	CatalogRefresh bool `yaml:"catalog_refresh" json:"catalog_refresh"`
}

// MinBudgetAlertEventRetention is the shortest time budget alert events are
// kept after their budget window started. It exceeds the longest (monthly)
// window so an event is never purged while its window is still running, which
// would let the same alert fire again. Shorter configured values are raised.
const MinBudgetAlertEventRetention = 40 * 24 * time.Hour

// DefaultBudgetAlertEventRetention is how long budget alert history is kept
// when settings.retention.budget_alert_events is not set.
const DefaultBudgetAlertEventRetention = 90 * 24 * time.Hour

// RetentionConfig controls periodic deletion of old usage and audit records.
// Retention is opt-in: a zero duration means "keep forever".
type RetentionConfig struct {
	// UsageEvents is the maximum age of rows in the usage_events table.
	// A zero value means rows are kept forever.
	UsageEvents time.Duration `yaml:"usage_events" json:"usage_events"`
	// AuditLogs is the maximum age of rows in the audit_logs table.
	// A zero value means rows are kept forever.
	AuditLogs time.Duration `yaml:"audit_logs" json:"audit_logs"`
	// BudgetAlertEvents is the maximum age of rows in the budget_alert_events
	// table. Zero selects the default of 90 days; a negative value keeps rows
	// forever. Unlike the other tables this one is purged by default because
	// it only holds alert history. The age is measured from the start of the
	// budget window an alert belongs to and is never below
	// MinBudgetAlertEventRetention.
	BudgetAlertEvents time.Duration `yaml:"budget_alert_events" json:"budget_alert_events"`
	// Interval controls how often the cleanup job runs.
	// Defaults to 24h when retention is enabled.
	Interval time.Duration `yaml:"interval" json:"interval"`
}

// Enabled reports whether any retention job is active.
func (r RetentionConfig) Enabled() bool {
	return r.UsageEvents > 0 || r.AuditLogs > 0
}

// PurgesAny reports whether the cleanup job has any table to purge, including
// the budget alert history that is purged by default.
func (r RetentionConfig) PurgesAny() bool {
	return r.Enabled() || r.BudgetAlertEvents > 0
}

// PIIPatternConfig defines a single custom PII detection pattern to add on
// top of the built-in defaults. Both fields are required.
type PIIPatternConfig struct {
	// Type is the PII category label (e.g. "PASSPORT_NO"). It must be non-empty.
	Type string `yaml:"type"`
	// Regexp is a valid Go regular expression matching a single PII value.
	Regexp string `yaml:"regexp"`
}

// PIIGazetteerTermConfig defines a set of inline operator-supplied terms for a
// single PII type to detect via the gazetteer detector.
type PIIGazetteerTermConfig struct {
	// Type is the PII category label to assign to matched terms (e.g. "ORG").
	// Must not be empty.
	Type string `yaml:"type"`
	// Values is the list of exact terms to match.
	Values []string `yaml:"values"`
}

// PIIGazetteerOptionsConfig controls matching behaviour of the gazetteer detector.
type PIIGazetteerOptionsConfig struct {
	// CaseInsensitive folds case before matching. Defaults to true.
	// A pointer is used so that an explicit "false" in YAML can be
	// distinguished from the zero value (allowing the default of true to
	// be applied by setDefaults).
	CaseInsensitive *bool `yaml:"case_insensitive"`
}

// KnownGazetteerPacks lists the names of the embedded gazetteer packs that
// settings.pii.gazetteer.packs accepts. The pii package keeps its registry in
// sync with this list; a test enforces it.
var KnownGazetteerPacks = []string{
	"company-forms", "de-cities", "de-firstnames",
	"de-firstnames-large", "en-firstnames", "de-surnames", "en-surnames", "de-places", "en-places",
}

// PIIGazetteerConfig controls the gazetteer-based PII detector. It is an
// opt-in subsystem within pii: the outer pii.enabled flag must also be true
// for any detection to occur.
type PIIGazetteerConfig struct {
	// Enabled activates the gazetteer detector. Defaults to false (opt-in).
	// A pointer is used so that an explicit "enabled: false" can be
	// distinguished from the zero value after unmarshalling.
	Enabled *bool `yaml:"enabled"`
	// Packs is the list of embedded pack names to load (e.g. "company-forms",
	// "de-cities"). Unknown names cause a startup error.
	Packs []string `yaml:"packs"`
	// Dirs is a list of directory paths. Every *.txt file in each directory
	// is loaded as a gazetteer file (same format as embedded packs). A
	// nonexistent directory causes a startup error.
	Dirs []string `yaml:"dirs"`
	// Terms is a list of inline operator-supplied term sets. Empty type causes
	// a startup error.
	Terms []PIIGazetteerTermConfig `yaml:"terms"`
	// Options controls matching behaviour.
	Options PIIGazetteerOptionsConfig `yaml:"options"`
}

// IsEnabled returns true only when the gazetteer detector has been explicitly
// enabled. A nil pointer (field absent from YAML) returns false.
func (g PIIGazetteerConfig) IsEnabled() bool {
	if g.Enabled == nil {
		return false
	}
	return *g.Enabled
}

// IsCaseInsensitive returns whether case-insensitive matching is active.
// A nil pointer (field absent from YAML) returns true (the default).
func (o PIIGazetteerOptionsConfig) IsCaseInsensitive() bool {
	if o.CaseInsensitive == nil {
		return true
	}
	return *o.CaseInsensitive
}

// PIIRulesConfig switches the rule based detection families of the PII
// filter. Every key is optional; an absent key keeps its default. The rules
// only run when settings.pii.enabled is true.
type PIIRulesConfig struct {
	// Checksums enables IBAN detection for all countries with mod 97
	// validation, and Luhn validation for credit card numbers. Default true.
	Checksums *bool `yaml:"checksums"`
	// GermanIDs enables the German identifier recognizers (tax number, pension
	// insurance number, license plate, ID card, passport, postal code,
	// commercial register, VAT ID, doctor and practice numbers, health
	// insurance number, driving license) and the check digit for TAX_ID.
	// Default true.
	GermanIDs *bool `yaml:"german_ids"`
	// Names enables the name rules: salutation and title, known given name
	// followed by a capitalized word, cue phrases, and names in email local
	// parts. Default true.
	Names *bool `yaml:"names"`
	// IPAddresses enables IPv4 and IPv6 address detection. Default false,
	// because dotted numbers such as version strings are common in prompts.
	IPAddresses *bool `yaml:"ip_addresses"`
}

// ChecksumsEnabled reports whether IBAN and credit card validation is on.
func (r PIIRulesConfig) ChecksumsEnabled() bool { return boolOr(r.Checksums, true) }

// GermanIDsEnabled reports whether the German identifier recognizers are on.
func (r PIIRulesConfig) GermanIDsEnabled() bool { return boolOr(r.GermanIDs, true) }

// NamesEnabled reports whether the name rules are on.
func (r PIIRulesConfig) NamesEnabled() bool { return boolOr(r.Names, true) }

// IPAddressesEnabled reports whether IP address detection is on.
func (r PIIRulesConfig) IPAddressesEnabled() bool { return boolOr(r.IPAddresses, false) }

// boolOr returns *p, or def when p is nil.
func boolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

// PIIConfig controls in-memory PII anonymization of outbound LLM requests.
// When enabled, PII detected in message content is replaced with
// deterministic pseudonyms before the request leaves the proxy. The
// pseudonyms are restored in the response so the caller receives the
// original values. No PII is ever persisted or logged.
type PIIConfig struct {
	// Enabled activates PII anonymization. Defaults to false (opt-in).
	// A pointer is used so that an explicit "enabled: false" in YAML can
	// be distinguished from the zero value after unmarshalling.
	Enabled *bool `yaml:"enabled"`
	// Action is the anonymization strategy. Currently only "pseudonymize"
	// is supported. Defaults to "pseudonymize".
	Action string `yaml:"action"`
	// Patterns is a list of additional custom PII patterns that are
	// applied in addition to the built-in defaults. An empty list means
	// only the built-in patterns are used.
	Patterns []PIIPatternConfig `yaml:"patterns"`
	// Gazetteer controls the optional gazetteer-based PII detector. Disabled
	// by default; set gazetteer.enabled: true to activate.
	Gazetteer PIIGazetteerConfig `yaml:"gazetteer"`
	// Rules switches the rule based detection families (validated identifiers,
	// German identifiers, name rules, IP addresses).
	Rules PIIRulesConfig `yaml:"rules"`
	// SystemHint controls the fixed system prompt note that explains the
	// placeholders to the model. Default true. A pointer distinguishes an
	// explicit false from an absent key; use SystemHintEnabled to read it.
	SystemHint *bool `yaml:"system_hint"`
	// NER controls the model based detection of names, organizations and
	// places through the managed voidllm-ner helper. Disabled by default.
	NER PIINERConfig `yaml:"ner"`
}

// PIINERConfig controls the model based PII detector. It adds the spans of a
// model to the rule based detection. In managed mode VoidLLM starts the
// voidllm-ner helper itself and talks to it over a private Unix socket; in
// sidecar and remote mode the helper runs on its own, which needs an
// Enterprise license. The outer pii.enabled flag must also be true. Beta.
type PIINERConfig struct {
	// Enabled adds model detection. Default false.
	Enabled bool `yaml:"enabled"`
	// Mode is managed (default), sidecar or remote.
	Mode string `yaml:"mode"`
	// Socket is the absolute path of the Unix socket of a sidecar helper.
	Socket string `yaml:"socket"`
	// URL is the https URL of a remote helper.
	URL string `yaml:"url"`
	// Token is the bearer token of a sidecar or remote helper, at least 32
	// characters. It is redacted in logs.
	Token string `yaml:"token" json:"-"`
	// CAFile holds the PEM certificates that may sign the certificate of a
	// remote helper. Empty means the system certificates.
	CAFile string `yaml:"ca_file"`
	// ModelSHA256 is the model hash a sidecar or remote helper must report
	// when its model is not in the catalog. Exclusive with Model.
	ModelSHA256 string `yaml:"model_sha256"`
	// Binary is the helper executable. Default "voidllm-ner", looked up on PATH.
	Binary string `yaml:"binary"`
	// Model is the id of a vetted model from the built-in catalog. VoidLLM
	// downloads it once from a signed OCI artifact and verifies it against
	// digests built into the binary. Default distilbert-multilingual-ner-int8
	// when ModelDir is not set. Exclusive with ModelDir.
	Model string `yaml:"model"`
	// ModelCacheDir is the directory that holds downloaded models. Default: a
	// "ner-models" directory next to the SQLite database file, else below the
	// user cache directory. Created with mode 0700.
	ModelCacheDir string `yaml:"model_cache_dir"`
	// Registry replaces the host ghcr.io of the model download, for a mirror
	// that serves the same repository path and digests. Host with optional
	// port, no scheme.
	Registry string `yaml:"registry"`
	// ModelDir is a local model directory with config.json, tokenizer.json
	// and the ONNX file, used instead of a catalog model (custom model).
	// Exclusive with Model.
	ModelDir string `yaml:"model_dir"`
	// ModelFile is the ONNX file relative to ModelDir. Empty means the only
	// .onnx file of the directory. Only valid with ModelDir.
	ModelFile string `yaml:"model_file"`
	// ModelKind is "tokcls" (default) or "gliner". Only used with ModelDir; a
	// catalog model brings its own kind.
	ModelKind string `yaml:"model_kind"`
	// ORTDir is the directory with libonnxruntime.so. Empty keeps the helper
	// default (/usr/lib).
	ORTDir string `yaml:"ort_dir"`
	// Labels selects the entity labels to request. Default PERSON, ORG,
	// LOCATION, ADDRESS.
	Labels []string `yaml:"labels"`
	// MinScore is the minimum model score of a span. Default 0.5.
	MinScore float64 `yaml:"min_score"`
	// Workers is the number of parallel inference sessions. 0 keeps the
	// helper default.
	Workers int `yaml:"workers"`
	// Threads is the number of intra-op threads per session. 0 keeps the
	// helper default.
	Threads int `yaml:"threads"`
	// Device is where the managed helper runs the model: "cpu" (default) or
	// "cuda" (NVIDIA GPU). With cuda the helper refuses to start when the GPU
	// cannot be used; it never falls back to the CPU. It needs a model that is
	// not quantized.
	Device string `yaml:"device"`
	// GPUID is the number of the GPU with device cuda. Default 0.
	GPUID int `yaml:"gpu_id"`
	// Timeout bounds the whole detection call of one request. Default 2s.
	Timeout time.Duration `yaml:"timeout"`
	// SocketDir is the directory for the helper socket and token file. It is
	// created with mode 0700. Default: a "ner" directory next to the SQLite
	// database file, or below the system temp directory.
	SocketDir string `yaml:"socket_dir"`
	// Cache controls the cache of already checked texts.
	Cache PIINERCacheConfig `yaml:"cache"`
	// CommonWordMinScore is the score from which a model NAME on an everyday
	// word without further evidence is kept. Default 0.9.
	CommonWordMinScore float64 `yaml:"common_word_min_score"`
	// NeverMask lists words and phrases (case-insensitive, whole words) that
	// never count as model hits. It applies to model spans only, never to
	// rule or checksum spans.
	NeverMask []string `yaml:"never_mask"`
	// ContextRule switches the determiner context rule that drops an
	// occupational family name after an article. Default true.
	ContextRule *bool `yaml:"context_rule"`
}

// Values of settings.pii.ner.device.
const (
	// NERDeviceCPU runs the model on the CPU.
	NERDeviceCPU = "cpu"
	// NERDeviceCUDA runs the model on an NVIDIA GPU.
	NERDeviceCUDA = "cuda"
)

// Values of settings.pii.ner.mode.
const (
	// NERModeManaged is a helper that VoidLLM starts itself.
	NERModeManaged = "managed"
	// NERModeSidecar is a helper reached over a Unix socket.
	NERModeSidecar = "sidecar"
	// NERModeRemote is a helper reached over HTTPS.
	NERModeRemote = "remote"
)

// Managed reports whether VoidLLM starts the helper itself. An empty mode
// means managed.
func (n PIINERConfig) Managed() bool { return n.Mode == "" || n.Mode == NERModeManaged }

// LogValue implements slog.LogValuer to keep the token and everything of the
// URL but its scheme, host and port out of logs.
func (n PIINERConfig) LogValue() slog.Value {
	token := ""
	if n.Token != "" {
		token = "[REDACTED]"
	}
	return slog.GroupValue(
		slog.Bool("enabled", n.Enabled),
		slog.String("mode", n.Mode),
		slog.String("model", n.Model),
		slog.String("url", sanitize.URL(n.URL)),
		slog.String("token", token),
	)
}

// ContextRuleEnabled reports whether the determiner context rule is on. An
// absent key means on.
func (n PIINERConfig) ContextRuleEnabled() bool { return boolOr(n.ContextRule, true) }

// PIINERCacheConfig controls the in-memory cache of NER results.
type PIINERCacheConfig struct {
	// Enabled switches the cache on. Default true.
	Enabled *bool `yaml:"enabled"`
	// TTL is how long an entry is kept after its last use, at most six times
	// this counted from when it was stored. Default 10m.
	TTL time.Duration `yaml:"ttl"`
	// MaxEntries caps the number of entries. Default 100000.
	MaxEntries int `yaml:"max_entries"`
}

// IsEnabled reports whether the NER cache is on. An absent key means on.
func (c PIINERCacheConfig) IsEnabled() bool { return boolOr(c.Enabled, true) }

// SystemHintEnabled reports whether the placeholder explanation is inserted
// into the system prompt of anonymized requests.
func (p PIIConfig) SystemHintEnabled() bool { return boolOr(p.SystemHint, true) }

// IsEnabled returns true only when PII anonymization has been explicitly
// enabled. A nil pointer (field absent from YAML) returns false so that
// PII anonymization is opt-in rather than on by default.
func (p PIIConfig) IsEnabled() bool {
	if p.Enabled == nil {
		return false
	}
	return *p.Enabled
}

// SettingsConfig holds application-level settings.
type SettingsConfig struct {
	AdminKey      string `yaml:"admin_key" json:"-"`
	EncryptionKey string `yaml:"encryption_key" json:"-"`
	License       string `yaml:"license" json:"-"`
	// LicenseFile is the path to a file containing a VoidLLM enterprise
	// license JWT. When set and License is empty, the file contents are read
	// at startup and used as the license key. ${ENV_VAR} interpolation is
	// applied to this field before the file is read.
	LicenseFile    string               `yaml:"license_file" json:"-"`
	Bootstrap      BootstrapConfig      `yaml:"bootstrap"`
	Usage          UsageConfig          `yaml:"usage"`
	Audit          AuditConfig          `yaml:"audit"`
	OTel           OTelConfig           `yaml:"otel"`
	SSO            SSOConfig            `yaml:"sso"`
	TokenCounting  TokenCountingConfig  `yaml:"token_counting"`
	CircuitBreaker CircuitBreakerConfig `yaml:"circuit_breaker"`
	HealthCheck    HealthCheckConfig    `yaml:"health_check"`
	MCP            MCPConfig            `yaml:"mcp"`
	Retention      RetentionConfig      `yaml:"retention"`
	BudgetAlerts   BudgetAlertsConfig   `yaml:"budget_alerts"`
	// Pricing configures the suggested list price catalog.
	Pricing PricingCatalogConfig `yaml:"pricing"`
	// Currency is a retired setting: all amounts are US dollars. It is read
	// only so that an old config file which names another currency gets a
	// warning at start. It has no other effect. It is a yaml.Node so that no
	// value of it can stop the start.
	Currency yaml.Node `yaml:"currency" json:"-"`
	// FallbackMaxDepth limits how deep the model fallback chain can recurse
	// per request. Valid range 0 to 10; the default 0 disables fallback and a
	// negative value is read as 3. Ignored when no model has fallback
	// configured or when the license lacks FeatureFallbackChains.
	FallbackMaxDepth int `yaml:"fallback_max_depth" json:"fallback_max_depth"`
	// SoftLimitThreshold uses *float64 so that an explicit 0.0 can be
	// distinguished from the zero value after unmarshalling. Use
	// GetSoftLimitThreshold to read the value.
	SoftLimitThreshold *float64 `yaml:"soft_limit_threshold"`
	// PII holds settings for in-memory PII anonymization. Disabled by default.
	PII PIIConfig `yaml:"pii"`
	// UpdateCheck controls the background check for new VoidLLM releases,
	// which contacts api.github.com once every 24 hours. A *bool is used so
	// that an explicit false can be distinguished from the zero value. When
	// unset it falls back to VOIDLLM_SETTINGS_UPDATE_CHECK and then to true.
	// Use UpdateCheckEnabled to read the value.
	UpdateCheck *bool `yaml:"update_check"`
	// Network holds settings for outbound connections.
	Network NetworkConfig `yaml:"network"`
}

// NetworkConfig holds settings for outbound connections.
type NetworkConfig struct {
	// AllowedPrivateHosts lists internal destinations that MCP servers, OAuth
	// discovery, budget alert destinations and per-organization SSO may reach
	// although they are loopback, private or link-local. An entry is an IP
	// address, a CIDR range, a host name, or ".domain" for every subdomain of
	// domain. The cloud metadata address 169.254.169.254 can never be allowed.
	// Prefer this over settings.mcp.allow_private_urls, which disables the
	// protection entirely.
	AllowedPrivateHosts []string `yaml:"allowed_private_hosts"`
	// ProxyGuardedDestinations routes MCP servers (including OAuth discovery
	// and token requests), budget alert destinations and per-organization SSO
	// through the outbound proxy (HTTPS_PROXY, HTTP_PROXY, NO_PROXY) when one
	// is set. Default false: these destinations connect directly with the
	// dial-time SSRF guard, because a proxy resolves the target itself and the
	// address actually connected to cannot be verified. When unset it falls
	// back to VOIDLLM_SETTINGS_NETWORK_PROXY_GUARDED_DESTINATIONS. Use
	// ProxyGuardedDestinationsEnabled to read the value.
	ProxyGuardedDestinations *bool `yaml:"proxy_guarded_destinations"`
}

// ProxyGuardedDestinationsEnabled returns true only when
// proxy_guarded_destinations is explicitly true.
func (n NetworkConfig) ProxyGuardedDestinationsEnabled() bool {
	return n.ProxyGuardedDestinations != nil && *n.ProxyGuardedDestinations
}

// ParseAllowedPrivateHosts splits entries into address prefixes (IPs and
// CIDRs) and lower-case host names, rejecting malformed entries and any entry
// that would allow the cloud metadata address.
func ParseAllowedPrivateHosts(entries []string) ([]netip.Prefix, []string, error) {
	metadata := netip.MustParseAddr("169.254.169.254")
	var prefixes []netip.Prefix
	var hosts []string
	for _, raw := range entries {
		e := strings.TrimSpace(raw)
		if e == "" {
			return nil, nil, errors.New("settings.network.allowed_private_hosts: entries must not be empty")
		}
		if strings.Contains(e, "/") {
			p, err := netip.ParsePrefix(e)
			if err != nil {
				return nil, nil, fmt.Errorf("settings.network.allowed_private_hosts: %q is not a valid CIDR range", e)
			}
			if p.Addr().Is4In6() {
				if p.Bits() < 96 {
					return nil, nil, fmt.Errorf("settings.network.allowed_private_hosts: %q is an IPv4-mapped range wider than IPv4; write it as an IPv4 CIDR", e)
				}
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			p = p.Masked()
			if p.Contains(metadata) {
				return nil, nil, fmt.Errorf("settings.network.allowed_private_hosts: %q includes the cloud metadata address, which can never be allowed", e)
			}
			prefixes = append(prefixes, p)
			continue
		}
		if addr, err := netip.ParseAddr(e); err == nil {
			addr = addr.Unmap()
			if addr == metadata {
				return nil, nil, errors.New("settings.network.allowed_private_hosts: the cloud metadata address can never be allowed")
			}
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		name := strings.ToLower(strings.TrimSuffix(e, "."))
		if !validAllowedHostName(name) {
			return nil, nil, fmt.Errorf("settings.network.allowed_private_hosts: %q is not a valid IP, CIDR, host name or .domain", e)
		}
		hosts = append(hosts, name)
	}
	return prefixes, hosts, nil
}

// validAllowedHostName reports whether name is a plain host name, optionally
// with one leading dot, made of letters, digits, hyphens and dots.
func validAllowedHostName(name string) bool {
	body := strings.TrimPrefix(name, ".")
	if body == "" || strings.HasPrefix(body, ".") || strings.Contains(body, "..") {
		return false
	}
	for _, r := range body {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.', r > 127:
		default:
			return false
		}
	}
	return true
}

// UpdateCheckEnabled returns true when update_check is unset or explicitly true.
func (s SettingsConfig) UpdateCheckEnabled() bool {
	if s.UpdateCheck == nil {
		return true
	}
	return *s.UpdateCheck
}

// LogValue implements slog.LogValuer to prevent secrets from appearing in logs.
func (s SettingsConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("admin_key", "[REDACTED]"),
		slog.String("encryption_key", "[REDACTED]"),
		slog.String("license", "[REDACTED]"),
	)
}

// GetSoftLimitThreshold returns the configured threshold, defaulting to 0.9 if not set.
func (s SettingsConfig) GetSoftLimitThreshold() float64 {
	if s.SoftLimitThreshold == nil {
		return 0.9
	}
	return *s.SoftLimitThreshold
}

// UsageConfig holds settings for the async usage logging subsystem.
type UsageConfig struct {
	BufferSize    int           `yaml:"buffer_size"`
	FlushInterval time.Duration `yaml:"flush_interval"`
	// DropOnFull defaults to true. A *bool is used so that an explicit false
	// can be distinguished from the zero value after unmarshalling.
	DropOnFull *bool `yaml:"drop_on_full"`
}

// ShouldDropOnFull returns true when the field is nil (not set) or explicitly true.
func (u UsageConfig) ShouldDropOnFull() bool {
	if u.DropOnFull == nil {
		return true
	}
	return *u.DropOnFull
}

// TokenCountingConfig holds settings for the token counting pre-check subsystem.
type TokenCountingConfig struct {
	// Enabled defaults to true. A *bool is used so that an explicit false
	// can be distinguished from the zero value after unmarshalling.
	Enabled *bool `yaml:"enabled"`
}

// IsEnabled returns true when the field is nil (not set) or explicitly true.
func (t TokenCountingConfig) IsEnabled() bool {
	if t.Enabled == nil {
		return true
	}
	return *t.Enabled
}

// Load reads the configuration file at path, applies environment variable
// interpolation, unmarshals the YAML, applies defaults, and validates the result.
// If path is empty, Load calls findConfigFile to locate the file automatically.
// The second return value is true when no config file was found and defaults
// were used; callers should log this after their logger is initialised.
func Load(path string) (*Config, bool, error) {
	if path == "" {
		var err error
		path, err = findConfigFile()
		if err != nil {
			cfg, defErr := loadDefaults()
			if defErr != nil {
				return nil, false, defErr
			}
			return cfg, true, nil
		}
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("config: read file %q: %w", path, err)
	}

	raw = interpolateEnv(raw)

	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, false, fmt.Errorf("config: unmarshal yaml: %w", err)
	}

	applyEnvFallbacks(&cfg)
	if err := applyUpdateCheckEnv(&cfg); err != nil {
		return nil, false, fmt.Errorf("config: %w", err)
	}
	warnIgnoredDatabaseEnv(&cfg)
	warnRetiredCurrency(&cfg)
	cfg.setDefaults()

	// If license_file is set and the inline license key is empty, read the
	// JWT from the file. This allows secrets to be mounted as files (e.g.
	// Kubernetes secrets) without embedding sensitive values in the YAML.
	if cfg.Settings.LicenseFile != "" && cfg.Settings.License == "" {
		licenseBytes, readErr := os.ReadFile(cfg.Settings.LicenseFile)
		if readErr != nil {
			return nil, false, fmt.Errorf("config: read license_file %q: %w", cfg.Settings.LicenseFile, readErr)
		}
		cfg.Settings.License = strings.TrimSpace(string(licenseBytes))
	}

	if err := cfg.validate(); err != nil {
		return nil, false, fmt.Errorf("config: %w", err)
	}

	return &cfg, false, nil
}

// findConfigFile returns the path to the configuration file by checking, in order:
//  1. The VOIDLLM_CONFIG environment variable
//  2. ./voidllm.yaml in the current working directory
//  3. /etc/voidllm/voidllm.yaml
func findConfigFile() (string, error) {
	if v := os.Getenv("VOIDLLM_CONFIG"); v != "" {
		return v, nil
	}

	candidates := []string{
		"./voidllm.yaml",
		"/etc/voidllm/voidllm.yaml",
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}

	return "", fmt.Errorf("no config file found; set VOIDLLM_CONFIG or place voidllm.yaml in the current directory")
}

// applyEnvFallbacks fills the public URL, the client metadata URL, the admin
// key, encryption key and license from VOIDLLM_SERVER_PUBLIC_URL,
// VOIDLLM_SERVER_OAUTH_CLIENT_METADATA_URL, VOIDLLM_ADMIN_KEY,
// VOIDLLM_ENCRYPTION_KEY and VOIDLLM_LICENSE, but only for
// fields that are still empty, so values set in the YAML file always win. The
// license variable is ignored when settings.license_file is set. Every field
// that is filled from the environment is logged by setting name (never by
// value). Database DSN and driver are deliberately not covered: an ambient
// variable must not silently switch a YAML deployment to another database.
func applyEnvFallbacks(cfg *Config) {
	fill := func(dst *string, env, setting string) {
		if *dst != "" {
			return
		}
		if v := os.Getenv(env); v != "" {
			*dst = v
			slog.Info("config: setting filled from environment",
				slog.String("setting", setting),
				slog.String("env", env),
			)
		}
	}
	fill(&cfg.Server.PublicURL, "VOIDLLM_SERVER_PUBLIC_URL", "server.public_url")
	fill(&cfg.Server.OAuthClientMetadataURL, "VOIDLLM_SERVER_OAUTH_CLIENT_METADATA_URL", "server.oauth_client_metadata_url")
	fill(&cfg.Settings.AdminKey, "VOIDLLM_ADMIN_KEY", "settings.admin_key")
	fill(&cfg.Settings.EncryptionKey, "VOIDLLM_ENCRYPTION_KEY", "settings.encryption_key")
	if cfg.Settings.LicenseFile == "" {
		fill(&cfg.Settings.License, "VOIDLLM_LICENSE", "settings.license")
	}
}

// Environment variables that set boolean settings the YAML leaves unset.
const (
	updateCheckEnv             = "VOIDLLM_SETTINGS_UPDATE_CHECK"
	proxyGuardedDestinationEnv = "VOIDLLM_SETTINGS_NETWORK_PROXY_GUARDED_DESTINATIONS"
)

// applyBoolEnv sets *dst from the environment variable env when the YAML left
// it unset, so values set in the YAML file always win. The value is parsed with
// strconv.ParseBool; anything else is a config error.
func applyBoolEnv(dst **bool, env, setting string) error {
	if *dst != nil {
		return nil
	}
	v := os.Getenv(env)
	if v == "" {
		return nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fmt.Errorf("%s: invalid boolean value", env)
	}
	*dst = &b
	slog.Info("config: setting filled from environment",
		slog.String("setting", setting),
		slog.String("env", env),
	)
	return nil
}

// applyUpdateCheckEnv applies the boolean environment fallbacks.
func applyUpdateCheckEnv(cfg *Config) error {
	if err := applyBoolEnv(&cfg.Settings.UpdateCheck, updateCheckEnv, "settings.update_check"); err != nil {
		return err
	}
	return applyBoolEnv(&cfg.Settings.Network.ProxyGuardedDestinations, proxyGuardedDestinationEnv, "settings.network.proxy_guarded_destinations")
}

// warnRetiredCurrency logs a warning when the YAML still names a currency
// other than US dollars in settings.currency. An empty value or USD in any
// case stays silent.
func warnRetiredCurrency(cfg *Config) {
	node := &cfg.Settings.Currency
	for node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	switch {
	case node.Kind == 0, node.ShortTag() == "!!null":
		return
	case node.Kind == yaml.ScalarNode:
		if v := strings.TrimSpace(node.Value); v == "" || strings.EqualFold(v, money.Currency) {
			return
		}
	}
	slog.Warn("config: settings.currency no longer exists, all amounts are US dollars; " +
		"check prices and cost limits that were entered in another currency")
}

// warnIgnoredDatabaseEnv logs a warning when the YAML leaves the database DSN
// or driver empty while the matching VOIDLLM_DATABASE_* variable is set. The
// variables are deliberately not applied with a config file; the warning tells
// the operator how to opt in. Values are never logged.
func warnIgnoredDatabaseEnv(cfg *Config) {
	ignored := func(configured, env, setting string) {
		if configured == "" && os.Getenv(env) != "" {
			slog.Warn("config: environment variable ignored when a config file is used; reference it in the YAML instead",
				slog.String("env", env),
				slog.String("hint", setting+": ${"+env+"}"),
			)
		}
	}
	ignored(cfg.Database.DSN, "VOIDLLM_DATABASE_DSN", "database.dsn")
	ignored(cfg.Database.Driver, "VOIDLLM_DATABASE_DRIVER", "database.driver")
}

// loadDefaults returns a Config populated entirely from environment
// variables and built-in defaults. It is used when no configuration
// file is found.
func loadDefaults() (*Config, error) {
	var cfg Config
	applyEnvFallbacks(&cfg)
	if err := applyUpdateCheckEnv(&cfg); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	cfg.Database.DSN = os.Getenv("VOIDLLM_DATABASE_DSN")
	cfg.Database.Driver = os.Getenv("VOIDLLM_DATABASE_DRIVER")
	cfg.setDefaults()
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return &cfg, nil
}

// setDefaults populates zero-value fields with their documented defaults.
func (c *Config) setDefaults() {
	if len(c.Server.TrustedProxies) > 0 && c.Server.ProxyHeader == "" {
		c.Server.ProxyHeader = DefaultProxyHeader
	}
	// Bedrock auth mode
	for i := range c.Models {
		m := &c.Models[i]
		if m.Provider == provider.Bedrock && m.BedrockAuth == "" {
			m.BedrockAuth = provider.BedrockAuthAPIKey
		}
		for j := range m.Deployments {
			d := &m.Deployments[j]
			if d.Provider == provider.Bedrock && d.BedrockAuth == "" {
				d.BedrockAuth = provider.BedrockAuthAPIKey
			}
		}
	}

	// Server proxy
	if c.Server.Proxy.Port == 0 {
		c.Server.Proxy.Port = 8080
	}
	if c.Server.Proxy.ReadTimeout == 0 {
		c.Server.Proxy.ReadTimeout = 30 * time.Second
	}
	if c.Server.Proxy.WriteTimeout == 0 {
		c.Server.Proxy.WriteTimeout = 120 * time.Second
	}
	if c.Server.Proxy.IdleTimeout == 0 {
		c.Server.Proxy.IdleTimeout = 60 * time.Second
	}
	if c.Server.Proxy.MaxRequestBody <= 0 {
		c.Server.Proxy.MaxRequestBody = 20 * 1024 * 1024 // 20 MB
	}
	if c.Server.Admin.MaxRequestBody == 0 {
		c.Server.Admin.MaxRequestBody = min(DefaultAdminMaxRequestBody, c.Server.Proxy.MaxRequestBody)
	}
	if c.Server.Proxy.MaxResponseBody <= 0 {
		c.Server.Proxy.MaxResponseBody = 50 * 1024 * 1024 // 50 MB
	}
	if c.Server.Proxy.MaxStreamDuration <= 0 {
		c.Server.Proxy.MaxStreamDuration = 5 * time.Minute
	}
	if c.Server.Proxy.DrainTimeout <= 0 {
		c.Server.Proxy.DrainTimeout = 25 * time.Second
	}

	// Database
	if c.Database.Driver == "" {
		c.Database.Driver = "sqlite"
	}
	if c.Database.DSN == "" && c.Database.Driver == "sqlite" {
		c.Database.DSN = "voidllm.db"
	}
	if c.Database.Driver == "postgres" {
		if c.Database.MaxOpenConns == 0 {
			c.Database.MaxOpenConns = 25
		}
		if c.Database.MaxIdleConns == 0 {
			c.Database.MaxIdleConns = 5
		}
		if c.Database.ConnMaxLifetime == 0 {
			c.Database.ConnMaxLifetime = 5 * time.Minute
		}
	}

	// Cache
	if c.Cache.KeyTTL == 0 {
		c.Cache.KeyTTL = 30 * time.Second
	}
	if c.Cache.ModelTTL == 0 {
		c.Cache.ModelTTL = 60 * time.Second
	}
	if c.Cache.AliasTTL == 0 {
		c.Cache.AliasTTL = 60 * time.Second
	}

	// Redis
	if c.Redis.KeyPrefix == "" {
		c.Redis.KeyPrefix = "voidllm:"
	}

	// Settings usage
	if c.Settings.Usage.BufferSize == 0 {
		c.Settings.Usage.BufferSize = 1000
	}
	if c.Settings.Usage.FlushInterval == 0 {
		c.Settings.Usage.FlushInterval = 5 * time.Second
	}

	// Settings audit
	if c.Settings.Audit.BufferSize == 0 {
		c.Settings.Audit.BufferSize = 500
	}
	if c.Settings.Audit.FlushInterval == 0 {
		c.Settings.Audit.FlushInterval = 5 * time.Second
	}

	// Settings retention
	if c.Settings.Retention.BudgetAlertEvents == 0 {
		c.Settings.Retention.BudgetAlertEvents = DefaultBudgetAlertEventRetention
	}
	if c.Settings.Retention.Interval <= 0 {
		c.Settings.Retention.Interval = 24 * time.Hour
	}

	// Settings fallback: promote strictly negative to 3; 0 is a valid explicit
	// "disabled" value and must not be overwritten to the default.
	if c.Settings.FallbackMaxDepth < 0 {
		c.Settings.FallbackMaxDepth = 3
	}

	// Bootstrap
	if c.Settings.Bootstrap.OrgName == "" {
		c.Settings.Bootstrap.OrgName = "Default"
	}
	if c.Settings.Bootstrap.OrgSlug == "" {
		c.Settings.Bootstrap.OrgSlug = deriveSlug(c.Settings.Bootstrap.OrgName)
	}
	if c.Settings.Bootstrap.AdminEmail == "" {
		c.Settings.Bootstrap.AdminEmail = "admin@voidllm.local"
	}

	// OTel
	if c.Settings.OTel.Endpoint == "" {
		c.Settings.OTel.Endpoint = "localhost:4317"
	}
	if c.Settings.OTel.SampleRate == nil {
		v := 1.0
		c.Settings.OTel.SampleRate = &v
	}

	// Circuit breaker
	if c.Settings.CircuitBreaker.Threshold == 0 {
		c.Settings.CircuitBreaker.Threshold = 5
	}
	if c.Settings.CircuitBreaker.Timeout == 0 {
		c.Settings.CircuitBreaker.Timeout = 30 * time.Second
	}
	if c.Settings.CircuitBreaker.HalfOpenMax == 0 {
		c.Settings.CircuitBreaker.HalfOpenMax = 1
	}

	// SSO defaults
	if len(c.Settings.SSO.Scopes) == 0 {
		c.Settings.SSO.Scopes = []string{"openid", "email", "profile"}
	}
	if c.Settings.SSO.DefaultRole == "" {
		c.Settings.SSO.DefaultRole = "member"
	}
	if c.Settings.SSO.GroupClaim == "" {
		c.Settings.SSO.GroupClaim = "groups"
	}

	// Health check — only set interval defaults when the probe is explicitly
	// enabled; never auto-enable a probe that the user has not opted into.
	if c.Settings.HealthCheck.Health.Enabled && c.Settings.HealthCheck.Health.Interval == 0 {
		c.Settings.HealthCheck.Health.Interval = 30 * time.Second
	}
	if c.Settings.HealthCheck.Models.Enabled && c.Settings.HealthCheck.Models.Interval == 0 {
		c.Settings.HealthCheck.Models.Interval = 60 * time.Second
	}
	if c.Settings.HealthCheck.Functional.Enabled && c.Settings.HealthCheck.Functional.Interval == 0 {
		c.Settings.HealthCheck.Functional.Interval = 5 * time.Minute
	}

	// Enforce minimum polling intervals to prevent accidental DoS of upstreams.
	if c.Settings.HealthCheck.Health.Enabled && c.Settings.HealthCheck.Health.Interval < 10*time.Second {
		c.Settings.HealthCheck.Health.Interval = 10 * time.Second
	}
	if c.Settings.HealthCheck.Models.Enabled && c.Settings.HealthCheck.Models.Interval < 10*time.Second {
		c.Settings.HealthCheck.Models.Interval = 10 * time.Second
	}
	if c.Settings.HealthCheck.Functional.Enabled && c.Settings.HealthCheck.Functional.Interval < 60*time.Second {
		c.Settings.HealthCheck.Functional.Interval = 60 * time.Second
	}

	// MCP Gateway
	if c.Settings.MCP.CallTimeout == 0 {
		c.Settings.MCP.CallTimeout = 30 * time.Second
	}
	if c.Settings.MCP.StreamIdleTimeout == 0 {
		c.Settings.MCP.StreamIdleTimeout = 120 * time.Second
	}
	// StreamMaxBytes is a pointer specifically so an explicit "0" (unbounded)
	// survives this default — see MCPConfig.StreamMaxBytes' doc. Only a nil
	// pointer (never set in YAML at all) is promoted to the default here.
	if c.Settings.MCP.StreamMaxBytes == nil {
		v := defaultMCPStreamMaxBytes
		c.Settings.MCP.StreamMaxBytes = &v
	}
	// ToolCacheTTL is a pointer for the same reason StreamMaxBytes is — an
	// explicit "0" (never expire) must survive this default. Only a nil
	// pointer (never set in YAML at all) is promoted to defaultToolCacheTTL
	// here. Set unconditionally, not gated on Code Mode being enabled: this
	// is the fallback ToolCache uses for the majority of upstreams (every one
	// that sends no ttlMs hint), so it governs behavior regardless of whether
	// Code Mode itself is on.
	if c.Settings.MCP.ToolCacheTTL == nil {
		v := defaultToolCacheTTL
		c.Settings.MCP.ToolCacheTTL = &v
	}

	// MCP Health — default on with a 60-second probe interval. The pointer
	// allows "enabled: false" in YAML to be respected; a nil pointer means the
	// field was not set, which defaults to enabled.
	if c.Settings.MCP.Health.Enabled == nil {
		v := true
		c.Settings.MCP.Health.Enabled = &v
	}
	if c.Settings.MCP.Health.Interval == 0 {
		c.Settings.MCP.Health.Interval = 60 * time.Second
	}

	// MCP Code Mode — only apply sub-field defaults when Code Mode is explicitly
	// enabled. IsEnabled returns false for a nil pointer so Code Mode is opt-in.
	if c.Settings.MCP.CodeMode.IsEnabled() {
		if c.Settings.MCP.CodeMode.MemoryLimitMB == 0 {
			c.Settings.MCP.CodeMode.MemoryLimitMB = 16
		}
		if c.Settings.MCP.CodeMode.Timeout == 0 {
			c.Settings.MCP.CodeMode.Timeout = 30 * time.Second
		}
		if c.Settings.MCP.CodeMode.PoolSize == 0 {
			c.Settings.MCP.CodeMode.PoolSize = 8
		}
		if c.Settings.MCP.CodeMode.MaxToolCalls == 0 {
			c.Settings.MCP.CodeMode.MaxToolCalls = 50
		}
		if c.Settings.MCP.CodeMode.SchemaTTL == nil {
			d := 168 * time.Hour
			c.Settings.MCP.CodeMode.SchemaTTL = &d
		}
	}

	// PII anonymization — disabled by default (opt-in).
	if c.Settings.PII.Enabled == nil {
		disabled := false
		c.Settings.PII.Enabled = &disabled
	}
	if c.Settings.PII.Action == "" {
		c.Settings.PII.Action = "pseudonymize"
	}

	applyNERDefaults(&c.Settings.PII.NER)

	// PII gazetteer — disabled by default (opt-in).
	if c.Settings.PII.Gazetteer.Enabled == nil {
		disabled := false
		c.Settings.PII.Gazetteer.Enabled = &disabled
	}
	// options.case_insensitive defaults to true (opt-out).
	if c.Settings.PII.Gazetteer.Options.CaseInsensitive == nil {
		v := true
		c.Settings.PII.Gazetteer.Options.CaseInsensitive = &v
	}

	// Logging
	if c.Logging.Level == "" {
		c.Logging.Level = "info"
	}
	if c.Logging.Format == "" {
		c.Logging.Format = "json"
	}
}

// deriveSlug converts a display name to a URL-safe slug. It lowercases the
// input, replaces spaces with hyphens, strips any character that is not
// a-z, 0-9, or a hyphen, and trims leading and trailing hyphens. If the
// result is empty, "default" is returned.
func deriveSlug(name string) string {
	s := strings.ToLower(name)
	s = strings.ReplaceAll(s, " ", "-")
	var buf strings.Builder
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			buf.WriteRune(c)
		}
	}
	slug := strings.Trim(buf.String(), "-")
	if slug == "" {
		return "default"
	}
	return slug
}

// Defaults of settings.pii.ner.
const (
	defaultNERBinary             = "voidllm-ner"
	defaultNERKind               = "tokcls"
	defaultNERMinScore           = 0.5
	defaultNERTimeout            = 2 * time.Second
	defaultNERCacheTTL           = 10 * time.Minute
	defaultNERCacheMaxEntries    = 100_000
	defaultNERCommonWordMinScore = 0.9
)

// applyNERDefaults fills the unset keys of settings.pii.ner.
func applyNERDefaults(n *PIINERConfig) {
	if n.Mode == "" {
		n.Mode = NERModeManaged
	}
	// The keys of the managed helper stay empty in the other modes, so that
	// validation sees only what the operator set.
	if n.Model == "" && n.ModelDir == "" && (n.Managed() || n.ModelSHA256 == "") {
		n.Model = modelstore.DefaultModelID
	}
	if n.Managed() {
		if n.Binary == "" {
			n.Binary = defaultNERBinary
		}
		if n.ModelKind == "" {
			n.ModelKind = defaultNERKind
		}
		if n.Device == "" {
			n.Device = NERDeviceCPU
		}
	} else {
		// A token mounted or exported with a trailing newline is the same
		// token; the helper trims it too.
		n.Token = strings.TrimSpace(n.Token)
	}
	if len(n.Labels) == 0 {
		n.Labels = []string{"PERSON", "ORG", "LOCATION", "ADDRESS"}
	}
	if n.MinScore == 0 {
		n.MinScore = defaultNERMinScore
	}
	if n.Timeout == 0 {
		n.Timeout = defaultNERTimeout
	}
	if n.Cache.TTL == 0 {
		n.Cache.TTL = defaultNERCacheTTL
	}
	if n.Cache.MaxEntries == 0 {
		n.Cache.MaxEntries = defaultNERCacheMaxEntries
	}
	if n.CommonWordMinScore == 0 {
		n.CommonWordMinScore = defaultNERCommonWordMinScore
	}
}
