package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/voidmind-io/voidllm/internal/dropparams"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/modelpattern"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/internal/provider"
)

// mcpAliasRe matches a valid MCP server alias: lowercase alphanumeric
// characters and hyphens, starting with an alphanumeric character.
var mcpAliasRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// currencyRe matches an ISO 4217 style currency code: three uppercase letters.
var currencyRe = regexp.MustCompile(`^[A-Z]{3}$`)

// reservedTombstoneMarker mirrors db.tombstoneMarker (internal/db/tombstone.go).
// It cannot be imported directly — internal/db imports internal/config, so the
// reverse import would create a cycle. Model and deployment names configured
// in voidllm.yaml are rejected here if they contain this marker so an
// operator typo fails fast at startup instead of failing later inside
// SyncYAMLModels, which enforces the same rule at the DB layer. See #172.
const reservedTombstoneMarker = ":deleted:"

// validMCPAuthTypes is the set of accepted MCP server auth type values.
var validMCPAuthTypes = map[string]bool{
	"none":   true,
	"bearer": true,
	"header": true,
	"oauth":  true,
}

// validModelTypes is the set of accepted model type values in the YAML config.
// An empty string is also valid and resolves to "chat" at sync time.
var validModelTypes = map[string]bool{
	"":                    true,
	"chat":                true,
	"embedding":           true,
	"reranking":           true,
	"completion":          true,
	"image":               true,
	"audio_transcription": true,
	"tts":                 true,
}

// validStrategies is the set of accepted multi-deployment routing strategies.
var validStrategies = map[string]bool{
	"round-robin":   true,
	"least-latency": true,
	"weighted":      true,
	"priority":      true,
}

// validate checks all fields in the configuration for correctness. All
// validation errors are collected and returned as a single joined error so
// the caller can see every problem at once.
func (c *Config) validate() error {
	var errs []error

	// --- settings.network.allowed_private_hosts ---
	if _, _, err := ParseAllowedPrivateHosts(c.Settings.Network.AllowedPrivateHosts); err != nil {
		errs = append(errs, err)
	}

	// --- server.proxy.port ---
	if c.Server.Proxy.Port < 1 || c.Server.Proxy.Port > 65535 {
		errs = append(errs, fmt.Errorf("server.proxy.port: must be between 1 and 65535, got %d", c.Server.Proxy.Port))
	}

	// --- server.proxy.write_timeout ---
	// A configured (non-zero) write timeout below this floor is rejected
	// rather than silently accepted: tunnelStreamBudget (internal/app/routes.go)
	// derives the playground tunnel's stream-duration budget from this value
	// via "writeTimeout - headroom", falling back to "writeTimeout / 2" when
	// that difference is not positive. For an absurdly small but still
	// positive write_timeout (e.g. 1ns) that fallback truncates to zero,
	// which tunnelStreamBudget's caller treats as "no deadline configured" —
	// silently discarding a real, operator-configured deadline instead of
	// enforcing it. Rejecting values below one second keeps the derived
	// budget always meaningfully positive.
	if c.Server.Proxy.WriteTimeout > 0 && c.Server.Proxy.WriteTimeout < time.Second {
		errs = append(errs, fmt.Errorf("server.proxy.write_timeout: must be at least 1s, got %s", c.Server.Proxy.WriteTimeout))
	}

	// --- server.proxy.max_request_body ---
	if c.Server.Proxy.MaxRequestBody > 100*1024*1024 {
		errs = append(errs, fmt.Errorf("server.proxy.max_request_body: must not exceed 100 MB"))
	}

	// --- server.admin.max_request_body ---
	if c.Server.Admin.MaxRequestBody < 0 {
		errs = append(errs, fmt.Errorf("server.admin.max_request_body: must not be negative"))
	}
	if c.Server.Admin.MaxRequestBody > c.Server.Proxy.MaxRequestBody && c.Server.Proxy.MaxRequestBody > 0 {
		errs = append(errs, fmt.Errorf("server.admin.max_request_body: must not exceed server.proxy.max_request_body"))
	}

	// --- server.proxy.max_response_body ---
	if c.Server.Proxy.MaxResponseBody > 500*1024*1024 {
		errs = append(errs, fmt.Errorf("server.proxy.max_response_body: must not exceed 500 MB"))
	}

	// --- server.proxy.max_stream_duration ---
	if c.Server.Proxy.MaxStreamDuration > time.Hour {
		errs = append(errs, fmt.Errorf("server.proxy.max_stream_duration: must not exceed 1 hour"))
	}
	if c.Server.Proxy.MaxStreamDuration > 0 && c.Server.Proxy.MaxStreamDuration < 10*time.Second {
		errs = append(errs, fmt.Errorf("server.proxy.max_stream_duration: must be at least 10 seconds"))
	}

	// --- server.proxy.drain_timeout ---
	if c.Server.Proxy.DrainTimeout > 120*time.Second {
		errs = append(errs, fmt.Errorf("server.proxy.drain_timeout: must not exceed 120s"))
	}
	if c.Server.Proxy.DrainTimeout > 0 && c.Server.Proxy.DrainTimeout < 5*time.Second {
		errs = append(errs, fmt.Errorf("server.proxy.drain_timeout: must be at least 5s"))
	}

	// --- server.trusted_proxies / server.proxy_header ---
	if len(c.Server.TrustedProxies) > 0 {
		if _, err := ParseTrustedProxies(c.Server.TrustedProxies); err != nil {
			errs = append(errs, err)
		}
		if h := c.Server.ProxyHeader; !IsHeaderToken(h) {
			errs = append(errs, fmt.Errorf("server.proxy_header: must be a valid HTTP header name (RFC 9110 token) when server.trusted_proxies is set, got %q", h))
		}
	}

	// --- server.public_url ---
	if c.Server.PublicURL != "" {
		if err := validatePublicURL(c.Server.PublicURL); err != nil {
			errs = append(errs, err)
		}
	}

	// --- server.oauth_client_metadata_url ---
	if c.Server.OAuthClientMetadataURL != "" {
		if c.Server.PublicURL == "" {
			errs = append(errs, fmt.Errorf("server.oauth_client_metadata_url: requires server.public_url"))
		}
		if err := validateClientMetadataURL(c.Server.OAuthClientMetadataURL); err != nil {
			errs = append(errs, err)
		}
	}

	// --- server.admin.port ---
	if c.Server.Admin.Port != 0 && (c.Server.Admin.Port < 1 || c.Server.Admin.Port > 65535) {
		errs = append(errs, fmt.Errorf("server.admin.port: must be 0 or between 1 and 65535, got %d", c.Server.Admin.Port))
	}

	// --- server.admin.tls ---
	if c.Server.Admin.TLS.Enabled {
		if c.Server.Admin.TLS.Cert == "" {
			errs = append(errs, fmt.Errorf("server.admin.tls.cert: must not be empty when tls is enabled"))
		}
		if c.Server.Admin.TLS.Key == "" {
			errs = append(errs, fmt.Errorf("server.admin.tls.key: must not be empty when tls is enabled"))
		}
	}

	// --- database.driver ---
	if c.Database.Driver != "sqlite" && c.Database.Driver != "postgres" {
		errs = append(errs, fmt.Errorf("database.driver: must be \"sqlite\" or \"postgres\", got %q", c.Database.Driver))
	}

	// --- database.dsn ---
	// SQLite gets a default DSN ("voidllm.db") in setDefaults, so an empty DSN
	// here only happens for postgres where the caller must supply a value.
	if c.Database.Driver == "postgres" && c.Database.DSN == "" {
		errs = append(errs, fmt.Errorf("database.dsn: required for postgres driver"))
	}

	// --- models ---
	seenNames := make(map[string]bool)
	seenAliases := make(map[string]string) // alias → model name

	for i, m := range c.Models {
		prefix := fmt.Sprintf("models[%d]", i)

		if m.Name == "" {
			errs = append(errs, fmt.Errorf("%s.name: must not be empty", prefix))
		} else {
			if seenNames[m.Name] {
				errs = append(errs, fmt.Errorf("%s.name: duplicate model name %q", prefix, m.Name))
			}
			if strings.Contains(m.Name, reservedTombstoneMarker) {
				errs = append(errs, fmt.Errorf("%s.name: must not contain %q", prefix, reservedTombstoneMarker))
			}
			seenNames[m.Name] = true
		}

		errs = append(errs, validateModelPattern(prefix, m)...)

		if !validModelTypes[m.Type] {
			errs = append(errs, fmt.Errorf("%s.type: must be one of chat, embedding, reranking, completion, image, audio_transcription, tts; got %q", prefix, m.Type))
		}

		if m.MaxRetries < 0 {
			errs = append(errs, fmt.Errorf("%s.max_retries: must be >= 0, got %d", prefix, m.MaxRetries))
		}

		if normalized, err := dropparams.Normalize(m.DropParams); err != nil {
			errs = append(errs, fmt.Errorf("%s.drop_params: %w", prefix, err))
		} else if len(normalized) > 0 {
			c.Models[i].DropParams = normalized
		}

		if len(m.Deployments) == 0 {
			// Single-deployment model: provider, base_url, and azure checks apply directly.
			if !provider.ValidProviders[m.Provider] {
				errs = append(errs, fmt.Errorf("%s.provider: must be one of %v, got %q", prefix, provider.Names(), m.Provider))
			}

			if m.Provider == provider.Bedrock {
				errs = append(errs, validateBedrock(prefix, prefix, m.BaseURL, m.Region, m.BedrockModelID, m.BedrockAuth, m.BedrockRoleARN, m.APIKey != "", m.Type)...)
			} else if m.BedrockAuth != "" || m.BedrockRoleARN != "" {
				errs = append(errs, fmt.Errorf("%s.bedrock_auth/bedrock_role_arn: only valid for bedrock provider", prefix))
			} else if m.BaseURL == "" {
				errs = append(errs, fmt.Errorf("%s.base_url: must not be empty", prefix))
			} else if !strings.HasPrefix(m.BaseURL, "http://") && !strings.HasPrefix(m.BaseURL, "https://") {
				errs = append(errs, fmt.Errorf("%s.base_url: must start with http:// or https://", prefix))
			}

			if m.Provider == "azure" && m.AzureDeployment == "" {
				errs = append(errs, fmt.Errorf("%s.azure_deployment: must not be empty for azure provider", prefix))
			}

			if m.Provider == "vertex" {
				if m.GCPProject == "" {
					errs = append(errs, fmt.Errorf("%s.gcp_project: must not be empty for vertex provider", prefix))
				}
				if m.GCPLocation == "" {
					errs = append(errs, fmt.Errorf("%s.gcp_location: must not be empty for vertex provider", prefix))
				}
			}

			if m.Strategy != "" {
				errs = append(errs, fmt.Errorf("%s.strategy: must be empty when deployments is not set", prefix))
			}
		} else {
			// Multi-deployment model: strategy is required; per-deployment fields are validated below.
			if !validStrategies[m.Strategy] {
				errs = append(errs, fmt.Errorf("%s.strategy: must be one of round-robin, least-latency, weighted, priority; got %q", prefix, m.Strategy))
			}

			seenDeploymentNames := make(map[string]bool)
			for j, d := range m.Deployments {
				dprefix := fmt.Sprintf("%s.deployments[%d]", prefix, j)

				if d.Name == "" {
					errs = append(errs, fmt.Errorf("%s.name: must not be empty", dprefix))
				} else {
					if seenDeploymentNames[d.Name] {
						errs = append(errs, fmt.Errorf("%s.name: duplicate deployment name %q within model %q", dprefix, d.Name, m.Name))
					}
					if strings.Contains(d.Name, reservedTombstoneMarker) {
						errs = append(errs, fmt.Errorf("%s.name: must not contain %q", dprefix, reservedTombstoneMarker))
					}
					seenDeploymentNames[d.Name] = true
				}

				if !provider.ValidProviders[d.Provider] {
					errs = append(errs, fmt.Errorf("%s.provider: must be one of %v, got %q", dprefix, provider.Names(), d.Provider))
				}

				if d.Provider == provider.Bedrock {
					errs = append(errs, validateBedrock(dprefix, prefix, d.BaseURL, d.Region, d.BedrockModelID, d.BedrockAuth, d.BedrockRoleARN, d.APIKey != "", m.Type)...)
				} else if d.BedrockAuth != "" || d.BedrockRoleARN != "" {
					errs = append(errs, fmt.Errorf("%s.bedrock_auth/bedrock_role_arn: only valid for bedrock provider", dprefix))
				} else if d.BaseURL == "" {
					errs = append(errs, fmt.Errorf("%s.base_url: must not be empty", dprefix))
				} else if !strings.HasPrefix(d.BaseURL, "http://") && !strings.HasPrefix(d.BaseURL, "https://") {
					errs = append(errs, fmt.Errorf("%s.base_url: must start with http:// or https://", dprefix))
				}

				if d.Provider == "azure" && d.AzureDeployment == "" {
					errs = append(errs, fmt.Errorf("%s.azure_deployment: must not be empty for azure provider", dprefix))
				}

				if d.Provider == "vertex" {
					if d.GCPProject == "" {
						errs = append(errs, fmt.Errorf("%s.gcp_project: must not be empty for vertex provider", dprefix))
					}
					if d.GCPLocation == "" {
						errs = append(errs, fmt.Errorf("%s.gcp_location: must not be empty for vertex provider", dprefix))
					}
				}

				if d.Weight < 0 {
					errs = append(errs, fmt.Errorf("%s.weight: must be >= 0, got %d", dprefix, d.Weight))
				}

				if d.Priority < 0 {
					errs = append(errs, fmt.Errorf("%s.priority: must be >= 0, got %d", dprefix, d.Priority))
				}
			}
		}

		for _, alias := range m.Aliases {
			if _, nameExists := seenNames[alias]; nameExists {
				errs = append(errs, fmt.Errorf("%s.aliases: alias %q collides with model name", prefix, alias))
			} else if owner, exists := seenAliases[alias]; exists {
				errs = append(errs, fmt.Errorf("%s.aliases: duplicate alias %q already used by model %q", prefix, alias, owner))
			} else {
				seenAliases[alias] = m.Name
			}
		}
	}

	// --- mcp_servers ---
	seenMCPAliases := make(map[string]bool)
	for i, s := range c.MCPServers {
		prefix := fmt.Sprintf("mcp_servers[%d]", i)

		if s.Name == "" {
			errs = append(errs, fmt.Errorf("%s.name: must not be empty", prefix))
		}

		if s.Alias == "" {
			errs = append(errs, fmt.Errorf("%s.alias: must not be empty", prefix))
		} else if s.Alias == "voidllm" {
			errs = append(errs, fmt.Errorf(`%s.alias: "voidllm" is reserved`, prefix))
		} else if !mcpAliasRe.MatchString(s.Alias) {
			errs = append(errs, fmt.Errorf("%s.alias: must contain only lowercase alphanumeric characters and hyphens, and must start with an alphanumeric character", prefix))
		} else if seenMCPAliases[s.Alias] {
			errs = append(errs, fmt.Errorf("%s.alias: duplicate alias %q", prefix, s.Alias))
		} else {
			seenMCPAliases[s.Alias] = true
		}

		if s.URL == "" {
			errs = append(errs, fmt.Errorf("%s.url: must not be empty", prefix))
		} else if !strings.HasPrefix(s.URL, "http://") && !strings.HasPrefix(s.URL, "https://") {
			errs = append(errs, fmt.Errorf("%s.url: must start with http:// or https://", prefix))
		}

		authType := s.AuthType
		if authType == "" {
			authType = "none"
		}
		if !validMCPAuthTypes[authType] {
			errs = append(errs, fmt.Errorf(`%s.auth_type: must be one of "none", "bearer", "header", "oauth"; got %q`, prefix, s.AuthType))
		}
		if authType == "header" && s.AuthHeader == "" {
			errs = append(errs, fmt.Errorf(`%s.auth_header: must not be empty when auth_type is "header"`, prefix))
		}
		if authType == "oauth" {
			if s.OAuthTokenURL != "" && !strings.HasPrefix(s.OAuthTokenURL, "https://") {
				errs = append(errs, fmt.Errorf(`%s.oauth_token_url: must use HTTPS`, prefix))
			}
			if s.OAuthClientID == "" {
				errs = append(errs, fmt.Errorf(`%s.oauth_client_id: must not be empty when auth_type is "oauth"`, prefix))
			}
			if s.OAuthClientSecret == "" {
				errs = append(errs, fmt.Errorf(`%s.oauth_client_secret: must not be empty when auth_type is "oauth"`, prefix))
			}
		}

		if !mcp.ValidOrAuto(s.ProtocolVersion) {
			errs = append(errs, fmt.Errorf(`%s.protocol_version: must be one of %v, got %q`, prefix, mcp.VersionChoices(), s.ProtocolVersion))
		}
	}

	// --- settings.mcp.stream_idle_timeout ---
	// Bounds are deliberately loose compared to call_timeout: this is an IDLE
	// timeout for the transparent streaming proxy path (Forward), not a
	// total-duration one — a long-lived subscriptions/listen response is
	// meant to stay open for as long as the client wants it (docs/mcp-v2.md
	// §3.4). The lower bound only guards against a misconfiguration (e.g. a
	// value entered in the wrong unit) that would make every stream time out
	// almost immediately; the upper bound guards against a value so large it
	// is effectively "never", silently defeating the point of having an idle
	// timeout at all.
	if c.Settings.MCP.StreamIdleTimeout < time.Second || c.Settings.MCP.StreamIdleTimeout > 24*time.Hour {
		errs = append(errs, fmt.Errorf("settings.mcp.stream_idle_timeout: must be between 1s and 24h, got %s", c.Settings.MCP.StreamIdleTimeout))
	}

	// --- settings.mcp.stream_max_bytes ---
	// setDefaults has already run by the time validate is called (see Load),
	// so StreamMaxBytes is never nil here — only an explicit negative value,
	// which cannot be expressed as "unbounded" (that is 0, see
	// MCPConfig.StreamMaxBytes' doc) and is therefore always a
	// misconfiguration, is rejected.
	if c.Settings.MCP.StreamMaxBytes != nil && *c.Settings.MCP.StreamMaxBytes < 0 {
		errs = append(errs, fmt.Errorf("settings.mcp.stream_max_bytes: must not be negative, got %d", *c.Settings.MCP.StreamMaxBytes))
	}

	// --- settings.mcp.tool_cache_ttl ---
	// setDefaults has already run by the time validate is called (see Load),
	// so ToolCacheTTL is never nil here — only an explicit negative value,
	// which cannot be expressed as "never expires" (that is 0, see
	// MCPConfig.ToolCacheTTL's doc) and is therefore always a
	// misconfiguration, is rejected.
	if c.Settings.MCP.ToolCacheTTL != nil && *c.Settings.MCP.ToolCacheTTL < 0 {
		errs = append(errs, fmt.Errorf("settings.mcp.tool_cache_ttl: must not be negative, got %s", *c.Settings.MCP.ToolCacheTTL))
	}

	// --- settings.mcp.allowed_origins ---
	for i, origin := range c.Settings.MCP.AllowedOrigins {
		if origin == "" {
			errs = append(errs, fmt.Errorf("settings.mcp.allowed_origins[%d]: must not be empty", i))
			continue
		}
		// An Origin, per RFC 6454, is exactly scheme://host[:port] — no path,
		// not even a bare trailing slash. Browsers never send a trailing
		// slash on the Origin header they generate, so a config entry that
		// has one (e.g. "https://app.example.com/") can never match any real
		// request: every browser request from that origin would be silently
		// rejected with a 403 and no diagnosis beyond this validation error
		// at startup. The origin value is config, not caller-supplied
		// content, so it is safe to include verbatim in the error message.
		u, parseErr := url.Parse(origin)
		if parseErr != nil || u.Scheme == "" || u.Host == "" || u.Path != "" {
			errs = append(errs, fmt.Errorf("settings.mcp.allowed_origins[%d]: must be exactly scheme://host[:port] with no path (not even a trailing \"/\"), got %q", i, origin))
			continue
		}
		// Normalize scheme and host to lowercase in place: RFC 6454 defines
		// both as case-insensitive, and mcpOriginMiddleware's own comparison
		// (originEqualFold, internal/api/admin/mcp_origin.go) is
		// case-insensitive too — but normalizing here as well means the
		// in-memory allowlist is uniform from the moment it is loaded,
		// independent of that comparison ever being called correctly. An
		// operator who enters "HTTPS://App.Example.com" gets a config that
		// already reads "https://app.example.com" rather than depending
		// entirely on request-time comparison logic to paper over the
		// casing — a silent 403 from a mismatch here would otherwise be
		// close to undiagnosable (docs/mcp-v2.md, FIX 4).
		c.Settings.MCP.AllowedOrigins[i] = strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
	}

	// --- settings.mcp.code_mode ---
	if c.Settings.MCP.CodeMode.IsEnabled() {
		if c.Settings.MCP.CodeMode.MemoryLimitMB < 1 || c.Settings.MCP.CodeMode.MemoryLimitMB > 128 {
			errs = append(errs, fmt.Errorf("settings.mcp.code_mode.memory_limit_mb: must be between 1 and 128, got %d", c.Settings.MCP.CodeMode.MemoryLimitMB))
		}
		if c.Settings.MCP.CodeMode.Timeout < time.Second || c.Settings.MCP.CodeMode.Timeout > 120*time.Second {
			errs = append(errs, fmt.Errorf("settings.mcp.code_mode.timeout: must be between 1s and 120s, got %s", c.Settings.MCP.CodeMode.Timeout))
		}
		if c.Settings.MCP.CodeMode.PoolSize < 1 || c.Settings.MCP.CodeMode.PoolSize > 32 {
			errs = append(errs, fmt.Errorf("settings.mcp.code_mode.pool_size: must be between 1 and 32, got %d", c.Settings.MCP.CodeMode.PoolSize))
		}
		if c.Settings.MCP.CodeMode.MaxToolCalls < 1 || c.Settings.MCP.CodeMode.MaxToolCalls > 1000 {
			errs = append(errs, fmt.Errorf("settings.mcp.code_mode.max_tool_calls: must be between 1 and 1000, got %d", c.Settings.MCP.CodeMode.MaxToolCalls))
		}
	}

	// --- settings.bootstrap.admin_email ---
	if c.Settings.Bootstrap.AdminEmail != "" && !strings.Contains(c.Settings.Bootstrap.AdminEmail, "@") {
		errs = append(errs, fmt.Errorf("settings.bootstrap.admin_email: invalid email format"))
	}

	// --- settings.encryption_key ---
	if c.Settings.EncryptionKey == "" {
		errs = append(errs, fmt.Errorf("settings.encryption_key: must not be empty"))
	}

	// --- settings.usage.buffer_size ---
	if c.Settings.Usage.BufferSize <= 0 {
		errs = append(errs, fmt.Errorf("settings.usage.buffer_size: must be greater than 0, got %d", c.Settings.Usage.BufferSize))
	}

	// --- settings.soft_limit_threshold ---
	if t := c.Settings.GetSoftLimitThreshold(); t < 0.0 || t > 1.0 {
		errs = append(errs, fmt.Errorf("settings.soft_limit_threshold: must be between 0.0 and 1.0, got %g", t))
	}

	// --- settings.currency ---
	if !currencyRe.MatchString(c.Settings.Currency) {
		errs = append(errs, fmt.Errorf("settings.currency: must be a three-letter uppercase ISO 4217 code such as USD or EUR, got %q", c.Settings.Currency))
	}

	// --- settings.fallback_max_depth ---
	// 0 means "disabled" (no fallback hops); positive values in [1, 10] set the
	// maximum chain depth. Negative values are promoted to 3 in setDefaults, so
	// validation only needs to reject values that slipped through unchanged.
	if c.Settings.FallbackMaxDepth < 0 || c.Settings.FallbackMaxDepth > 10 {
		errs = append(errs, errors.New("settings.fallback_max_depth must be in [0, 10] (0 = disabled)"))
	}

	// Per-model fallback validation: target exists, no self-loop, no cycles
	modelByName := make(map[string]*ModelConfig, len(c.Models))
	for i := range c.Models {
		modelByName[c.Models[i].Name] = &c.Models[i]
		for _, alias := range c.Models[i].Aliases {
			modelByName[alias] = &c.Models[i]
		}
	}
	for i := range c.Models {
		m := &c.Models[i]
		if m.Fallback == "" {
			continue
		}
		if m.Fallback == m.Name {
			errs = append(errs, fmt.Errorf("model %q: fallback cannot reference itself", m.Name))
			continue
		}
		target, ok := modelByName[m.Fallback]
		if !ok {
			errs = append(errs, fmt.Errorf("model %q: fallback target %q not found", m.Name, m.Fallback))
			continue
		}
		if target.IsPattern() {
			errs = append(errs, fmt.Errorf("model %q: fallback target %q is a pattern entry and cannot be a fallback target", m.Name, m.Fallback))
			continue
		}
		// Walk the chain looking for a cycle back to m
		visited := map[string]bool{m.Name: true}
		curr := target
		for curr != nil {
			if visited[curr.Name] {
				errs = append(errs, fmt.Errorf("model %q: fallback chain forms a cycle through %q", m.Name, curr.Name))
				break
			}
			visited[curr.Name] = true
			if curr.Fallback == "" {
				break
			}
			next, ok := modelByName[curr.Fallback]
			if !ok {
				break // unreachable target gets caught on its own iteration
			}
			curr = next
		}
	}

	// --- settings.pii ---
	if c.Settings.PII.IsEnabled() {
		if c.Settings.PII.Action != "pseudonymize" {
			errs = append(errs, fmt.Errorf("settings.pii.action: only \"pseudonymize\" is supported, got %q", c.Settings.PII.Action))
		}
		for i, p := range c.Settings.PII.Patterns {
			if p.Type == "" {
				errs = append(errs, fmt.Errorf("settings.pii.patterns[%d].type: must not be empty", i))
			}
			if p.Regexp == "" {
				errs = append(errs, fmt.Errorf("settings.pii.patterns[%d].regexp: must not be empty", i))
			} else if _, reErr := regexp.Compile(p.Regexp); reErr != nil {
				errs = append(errs, fmt.Errorf("settings.pii.patterns[%d].regexp: invalid regexp: %w", i, reErr))
			}
		}
	}

	// --- settings.pii.gazetteer ---
	// Validate gazetteer config when it is enabled, regardless of whether the
	// outer pii.enabled is set — this catches configuration mistakes early and
	// lets operators verify pack names without enabling PII globally.
	if c.Settings.PII.Gazetteer.IsEnabled() {
		gaz := c.Settings.PII.Gazetteer

		// Validate pack names against the known embedded registry.
		knownPacks := make(map[string]bool, len(KnownGazetteerPacks))
		for _, name := range KnownGazetteerPacks {
			knownPacks[name] = true
		}
		for _, packName := range gaz.Packs {
			if !knownPacks[packName] {
				errs = append(errs, fmt.Errorf("settings.pii.gazetteer.packs: unknown embedded pack %q", packName))
			}
		}

		// Validate operator directories: must exist.
		for _, dir := range gaz.Dirs {
			if info, statErr := os.Stat(dir); statErr != nil {
				errs = append(errs, fmt.Errorf("settings.pii.gazetteer.dirs: %q: %w", dir, statErr))
			} else if !info.IsDir() {
				errs = append(errs, fmt.Errorf("settings.pii.gazetteer.dirs: %q is not a directory", dir))
			}
		}

		// Validate inline terms.
		for i, entry := range gaz.Terms {
			if entry.Type == "" {
				errs = append(errs, fmt.Errorf("settings.pii.gazetteer.terms[%d].type: must not be empty", i))
			}
		}
	}

	errs = append(errs, validatePIINER(c.Settings.PII)...)

	// --- settings.retention ---
	const maxRetention = 10 * 365 * 24 * time.Hour // 10 years
	if c.Settings.Retention.UsageEvents < 0 {
		errs = append(errs, errors.New("settings.retention.usage_events must be >= 0"))
	}
	if c.Settings.Retention.AuditLogs < 0 {
		errs = append(errs, errors.New("settings.retention.audit_logs must be >= 0"))
	}
	if c.Settings.Retention.UsageEvents > maxRetention {
		errs = append(errs, errors.New("settings.retention.usage_events exceeds maximum (10 years)"))
	}
	if c.Settings.Retention.AuditLogs > maxRetention {
		errs = append(errs, errors.New("settings.retention.audit_logs exceeds maximum (10 years)"))
	}
	const minRetentionInterval = 1 * time.Minute
	if c.Settings.Retention.Enabled() && c.Settings.Retention.Interval < minRetentionInterval {
		errs = append(errs, fmt.Errorf("settings.retention.interval must be >= %s when retention is enabled", minRetentionInterval))
	}

	// --- settings.sso.default_role ---
	// team_admin is no longer an org-level role: team admin rights come from the
	// team membership. Older configs that still name it keep working and
	// provision members.
	if c.Settings.SSO.DefaultRole == "team_admin" {
		slog.Warn("config: settings.sso.default_role team_admin is no longer an organization role; provisioning members instead",
			slog.String("setting", "settings.sso.default_role"),
		)
		c.Settings.SSO.DefaultRole = "member"
	}
	if !c.Settings.SSO.Enabled && c.Settings.SSO.DefaultRole != "member" {
		slog.Warn("config: settings.sso.default_role must be 'member'; it will be rejected once SSO is enabled",
			slog.String("setting", "settings.sso.default_role"),
		)
	}
	if c.Settings.SSO.Enabled && c.Settings.SSO.DefaultRole != "member" {
		errs = append(errs, fmt.Errorf("settings.sso.default_role must be 'member'; legacy 'team_admin' is mapped to member; set org_admin per org via the SSO API (got %q)", c.Settings.SSO.DefaultRole))
	}

	// --- logging.level ---
	validLevels := map[string]bool{"debug": true, "info": true, "warn": true, "error": true}
	if !validLevels[c.Logging.Level] {
		errs = append(errs, fmt.Errorf("logging.level: must be one of debug|info|warn|error, got %q", c.Logging.Level))
	}

	// --- logging.format ---
	validFormats := map[string]bool{"json": true, "text": true}
	if !validFormats[c.Logging.Format] {
		errs = append(errs, fmt.Errorf("logging.format: must be json or text, got %q", c.Logging.Format))
	}

	return errors.Join(errs...)
}

// validateBedrock validates the fields of a bedrock model or deployment.
// prefix addresses the entry itself, modelPrefix addresses the owning model
// (the type field lives on the model).
func validateBedrock(prefix, modelPrefix, baseURL, region, modelID, auth, roleARN string, hasAPIKey bool, modelType string) []error {
	var errs []error
	if region == "" {
		errs = append(errs, fmt.Errorf("%s.region: must not be empty for bedrock provider", prefix))
	} else if !provider.ValidBedrockRegion(region) {
		errs = append(errs, fmt.Errorf("%s.region: invalid AWS region %q", prefix, region))
	}
	if modelID == "" {
		errs = append(errs, fmt.Errorf("%s.bedrock_model_id: must not be empty for bedrock provider", prefix))
	} else if !provider.ValidBedrockModelID(modelID) {
		errs = append(errs, fmt.Errorf("%s.bedrock_model_id: invalid Bedrock model ID", prefix))
	}
	// In api_key mode the key may legitimately be stored only in the database
	// (Admin API), so YAML does not require it; treat it as present.
	if provider.NormalizeBedrockAuth(auth) == provider.BedrockAuthAPIKey {
		hasAPIKey = true
	}
	if msg := provider.ValidateBedrockAuth(auth, roleARN, hasAPIKey); msg != "" {
		errs = append(errs, fmt.Errorf("%s: %s", prefix, msg))
	}
	if auth == provider.BedrockAuthIAM && provider.ValidBedrockRegion(region) {
		if endpointErr := provider.ValidBedrockIAMEndpoint(provider.EffectiveBaseURL(provider.Bedrock, baseURL, region), region); endpointErr != nil {
			errs = append(errs, fmt.Errorf("%s.base_url: %w", prefix, endpointErr))
		}
	}
	if baseURL != "" && !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		errs = append(errs, fmt.Errorf("%s.base_url: must start with http:// or https://", prefix))
	}
	if !provider.ValidBedrockBaseURLShape(baseURL) {
		errs = append(errs, fmt.Errorf("%s.base_url: must not contain a query string or fragment", prefix))
	}
	if modelType != "" && modelType != "chat" {
		errs = append(errs, fmt.Errorf("%s.type: bedrock supports only chat models", modelPrefix))
	}
	return errs
}

// validateModelPattern checks the pattern rules of one model entry. A model is
// a pattern entry only with match: prefix; then its name must end with a single
// "*", it runs on providers that take the requested model id as the upstream id
// (all deployments on one provider), carries no aliases, and probe_model
// matches the pattern. Names of exact models are not restricted, so names that
// contain "*" from before pattern entries existed keep loading.
func validateModelPattern(prefix string, m ModelConfig) []error {
	var errs []error
	for _, alias := range m.Aliases {
		if modelpattern.ContainsWildcard(alias) {
			errs = append(errs, fmt.Errorf("%s.aliases: alias %q must not contain %q", prefix, alias, modelpattern.Wildcard))
		}
	}
	if m.Match != "" && m.Match != MatchPrefix {
		errs = append(errs, fmt.Errorf("%s.match: must be empty or %q, got %q", prefix, MatchPrefix, m.Match))
		return errs
	}
	if !m.IsPattern() {
		if m.ProbeModel != "" {
			errs = append(errs, fmt.Errorf("%s.probe_model: only valid for a pattern entry (match: %s)", prefix, MatchPrefix))
		}
		return errs
	}
	if err := modelpattern.Validate(m.Name); err != nil || !modelpattern.IsPattern(m.Name) {
		errs = append(errs, fmt.Errorf("%s.name: match: %s needs a name ending with a single %q such as \"claude-*\"", prefix, MatchPrefix, modelpattern.Wildcard))
		return errs
	}
	if len(m.Aliases) > 0 {
		errs = append(errs, fmt.Errorf("%s.aliases: not allowed on a pattern entry", prefix))
	}
	if len(m.Deployments) == 0 {
		if !modelpattern.AllowedProvider(m.Provider) {
			errs = append(errs, fmt.Errorf("%s.provider: %q cannot back a pattern entry", prefix, m.Provider))
		}
	}
	for j, d := range m.Deployments {
		if !modelpattern.AllowedProvider(d.Provider) {
			errs = append(errs, fmt.Errorf("%s.deployments[%d].provider: %q cannot back a pattern entry", prefix, j, d.Provider))
		} else if d.Provider != m.Deployments[0].Provider {
			errs = append(errs, fmt.Errorf("%s.deployments[%d].provider: all deployments of a pattern entry must use the same provider", prefix, j))
		}
	}
	if m.ProbeModel != "" && !modelpattern.Match(m.Name, m.ProbeModel) {
		errs = append(errs, fmt.Errorf("%s.probe_model: must be a model id matching %q", prefix, m.Name))
	}
	return errs
}

// validatePublicURL checks server.public_url: an absolute https URL with a
// host, no userinfo, no path, no query, no fragment and no trailing slash.
func validatePublicURL(raw string) error {
	if strings.HasSuffix(raw, "/") {
		return fmt.Errorf("server.public_url: must not end with a slash")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("server.public_url: invalid URL")
	}
	switch {
	case u.Scheme != "https":
		return fmt.Errorf("server.public_url: must use https")
	case u.Hostname() == "":
		return fmt.Errorf("server.public_url: must include a host")
	case u.User != nil:
		return fmt.Errorf("server.public_url: must not contain credentials")
	case u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.Contains(raw, "?") || strings.Contains(raw, "#"):
		return fmt.Errorf("server.public_url: must be a bare origin without path, query or fragment")
	}
	return nil
}

// validateClientMetadataURL checks server.oauth_client_metadata_url: an
// absolute https URL with a host and a path, no userinfo, no query and no
// fragment. It is used verbatim as the OAuth client id.
func validateClientMetadataURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("server.oauth_client_metadata_url: invalid URL")
	}
	switch {
	case u.Scheme != "https":
		return fmt.Errorf("server.oauth_client_metadata_url: must use https")
	case u.Hostname() == "":
		return fmt.Errorf("server.oauth_client_metadata_url: must include a host")
	case u.User != nil:
		return fmt.Errorf("server.oauth_client_metadata_url: must not contain credentials")
	case u.Path == "" || u.Path == "/":
		return fmt.Errorf("server.oauth_client_metadata_url: must include a path")
	case u.RawQuery != "" || u.Fragment != "" || strings.Contains(raw, "?") || strings.Contains(raw, "#"):
		return fmt.Errorf("server.oauth_client_metadata_url: must not contain a query or fragment")
	}
	return nil
}

// Bounds of settings.pii.ner.never_mask; internal/pii enforces the same.
const (
	maxNeverMaskTerms = 1000
	maxNeverMaskRunes = 100
)

// nerLabels are the entity labels the NER helper contract accepts for the
// model detector.
var nerLabels = map[string]bool{"PERSON": true, "ORG": true, "LOCATION": true, "ADDRESS": true}

// validateNERModelSource checks that exactly one model source is effective:
// a catalog model (settings.pii.ner.model) or a local directory
// (settings.pii.ner.model_dir), and that the keys of the other source are
// unset.
func validateNERModelSource(n PIINERConfig) []error {
	var errs []error
	if n.Model != "" && n.ModelDir != "" {
		return []error{errors.New("settings.pii.ner.model and settings.pii.ner.model_dir are exclusive: set one model source")}
	}
	if n.ModelDir != "" {
		if info, err := os.Stat(n.ModelDir); err != nil {
			errs = append(errs, fmt.Errorf("settings.pii.ner.model_dir: %q: %w", n.ModelDir, err))
		} else if !info.IsDir() {
			errs = append(errs, fmt.Errorf("settings.pii.ner.model_dir: %q is not a directory", n.ModelDir))
		}
		if n.ModelKind != "tokcls" && n.ModelKind != "gliner" {
			errs = append(errs, fmt.Errorf("settings.pii.ner.model_kind: must be tokcls or gliner, got %q", n.ModelKind))
		}
		if n.ModelCacheDir != "" || n.Registry != "" {
			errs = append(errs, errors.New("settings.pii.ner.model_cache_dir and settings.pii.ner.registry only apply to a catalog model, not to model_dir"))
		}
		return errs
	}
	if n.ModelFile != "" {
		errs = append(errs, errors.New("settings.pii.ner.model_file requires settings.pii.ner.model_dir"))
	}
	m, err := modelstore.LookupModel(n.Model)
	if err != nil {
		return append(errs, fmt.Errorf("settings.pii.ner.model: %w", err))
	}
	if n.Registry != "" && !modelstore.ValidRegistry(n.Registry) {
		errs = append(errs, errors.New("settings.pii.ner.registry must be a lowercase host with an optional port, without scheme or path"))
	}
	if n.ModelCacheDir != "" && !filepath.IsAbs(n.ModelCacheDir) {
		errs = append(errs, errors.New("settings.pii.ner.model_cache_dir must be an absolute path"))
	}
	if !supportsAnyLabel(m, n.Labels) {
		errs = append(errs, fmt.Errorf("settings.pii.ner.labels: model %q supports none of the configured labels", m.ID))
	}
	return errs
}

// Bounds of the keys of a sidecar or remote helper.
const (
	minNERTokenLen = 32
	// maxSocketPathLen is the largest path of a Unix socket address.
	maxSocketPathLen = 104
)

var nerModelSHARe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// validateNERDevice checks settings.pii.ner.device and gpu_id of the managed
// helper. A catalog model that is quantized is refused with cuda: parts of it
// would run on the CPU. That includes the default model, so cuda needs an
// explicit model. A model_dir is checked by the helper.
func validateNERDevice(n PIINERConfig) []error {
	var errs []error
	switch n.Device {
	case "", NERDeviceCPU:
		if n.GPUID != 0 {
			errs = append(errs, errors.New("settings.pii.ner.gpu_id needs settings.pii.ner.device: cuda"))
		}
		return errs
	case NERDeviceCUDA:
	default:
		return []error{fmt.Errorf("settings.pii.ner.device must be cpu or cuda, got %q", n.Device)}
	}
	if n.GPUID < 0 {
		errs = append(errs, errors.New("settings.pii.ner.gpu_id must be >= 0"))
	}
	if n.ModelDir != "" {
		return errs
	}
	// An unknown model is reported by validateNERModelSource.
	if m, err := modelstore.LookupModel(n.Model); err == nil && m.Quantized {
		errs = append(errs, fmt.Errorf("settings.pii.ner.device: cuda cannot be used with model %q, which is quantized (INT8, also the default model) and would run partly on the CPU; set settings.pii.ner.model: %s",
			m.ID, modelstore.GPUModelID))
	}
	return errs
}

// validateNERManaged checks that the managed mode has none of the keys of a
// sidecar or remote helper: they would be ignored without a word.
func validateNERManaged(n PIINERConfig) []error {
	var errs []error
	for _, k := range []struct{ name, value string }{
		{"socket", n.Socket},
		{"url", n.URL},
		{"token", n.Token},
		{"ca_file", n.CAFile},
		{"model_sha256", n.ModelSHA256},
	} {
		if k.value != "" {
			errs = append(errs, fmt.Errorf("settings.pii.ner.%s only applies to mode sidecar or remote", k.name))
		}
	}
	return errs
}

// validateNERService checks the keys of a sidecar or remote helper. No error
// repeats the token or the URL.
func validateNERService(n PIINERConfig) []error {
	var errs []error
	for _, k := range []struct {
		name string
		set  bool
	}{
		{"binary", n.Binary != ""},
		{"model_dir", n.ModelDir != ""},
		{"model_file", n.ModelFile != ""},
		{"model_kind", n.ModelKind != ""},
		{"model_cache_dir", n.ModelCacheDir != ""},
		{"registry", n.Registry != ""},
		{"ort_dir", n.ORTDir != ""},
		{"workers", n.Workers != 0},
		{"threads", n.Threads != 0},
		{"device", n.Device != ""},
		{"gpu_id", n.GPUID != 0},
		{"socket_dir", n.SocketDir != ""},
	} {
		if k.set {
			errs = append(errs, fmt.Errorf("settings.pii.ner.%s only applies to mode managed", k.name))
		}
	}
	if n.Mode == NERModeSidecar {
		switch {
		case !filepath.IsAbs(n.Socket):
			errs = append(errs, errors.New("settings.pii.ner.socket must be an absolute path in mode sidecar"))
		case len(n.Socket) > maxSocketPathLen:
			errs = append(errs, fmt.Errorf("settings.pii.ner.socket must be at most %d bytes long", maxSocketPathLen))
		}
		if n.URL != "" {
			errs = append(errs, errors.New("settings.pii.ner.url only applies to mode remote"))
		}
		if n.CAFile != "" {
			errs = append(errs, errors.New("settings.pii.ner.ca_file only applies to mode remote"))
		}
	} else {
		if n.Socket != "" {
			errs = append(errs, errors.New("settings.pii.ner.socket only applies to mode sidecar"))
		}
		if !validNERURL(n.URL) {
			errs = append(errs, errors.New("settings.pii.ner.url must be an https URL without user info, query or fragment in mode remote"))
		}
		// Only the syntax: the server reads the file when it starts. Commands
		// that load the config without serving, such as migrate-schema, run
		// where the file may be absent.
		if n.CAFile != "" && !filepath.IsAbs(n.CAFile) {
			errs = append(errs, errors.New("settings.pii.ner.ca_file must be an absolute path"))
		}
	}
	switch {
	case len(n.Token) < minNERTokenLen:
		errs = append(errs, fmt.Errorf("settings.pii.ner.token must be at least %d characters in mode %s", minNERTokenLen, n.Mode))
	case strings.IndexFunc(n.Token, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0:
		errs = append(errs, errors.New("settings.pii.ner.token must consist of printable ASCII characters without spaces"))
	}
	return append(errs, validateNERServiceModel(n)...)
}

// validateNERServiceModel checks which model a sidecar or remote helper must
// serve: a catalog model, or the hash of another one.
func validateNERServiceModel(n PIINERConfig) []error {
	if n.ModelSHA256 != "" {
		if n.Model != "" {
			return []error{errors.New("settings.pii.ner.model and settings.pii.ner.model_sha256 are exclusive")}
		}
		if !nerModelSHARe.MatchString(n.ModelSHA256) {
			return []error{errors.New("settings.pii.ner.model_sha256 must be 64 lowercase hex characters")}
		}
		models, err := modelstore.Catalog()
		if err != nil {
			return []error{fmt.Errorf("settings.pii.ner.model_sha256: %w", err)}
		}
		for _, m := range models {
			if m.ModelSHA256 == n.ModelSHA256 {
				return []error{fmt.Errorf("settings.pii.ner.model_sha256 is the catalog model %q: set settings.pii.ner.model instead", m.ID)}
			}
		}
		return nil
	}
	m, err := modelstore.LookupModel(n.Model)
	if err != nil {
		return []error{fmt.Errorf("settings.pii.ner.model: %w", err)}
	}
	if !supportsAnyLabel(m, n.Labels) {
		return []error{fmt.Errorf("settings.pii.ner.labels: model %q supports none of the configured labels", m.ID)}
	}
	return nil
}

// validNERURL reports whether raw is an https URL with a host, without user
// info, query or fragment, and with a port from 1 to 65535 when it names one.
func validNERURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.HasPrefix(raw, "https://") || u.Hostname() == "" ||
		u.User != nil || u.Opaque != "" || strings.ContainsAny(raw, "?#") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		return err == nil && n >= 1 && n <= 65535
	}
	return !strings.HasSuffix(u.Host, ":")
}

// supportsAnyLabel reports whether at least one of labels is a label of m.
func supportsAnyLabel(m modelstore.Model, labels []string) bool {
	for _, l := range labels {
		if slices.Contains(m.Labels, l) {
			return true
		}
	}
	return false
}

// validatePIINER checks settings.pii.ner. It only reports problems when the
// NER detector is enabled.
func validatePIINER(p PIIConfig) []error {
	n := p.NER
	if !n.Enabled {
		return nil
	}
	var errs []error
	if !p.IsEnabled() {
		errs = append(errs, errors.New("settings.pii.ner.enabled requires settings.pii.enabled"))
	}
	switch n.Mode {
	case "", NERModeManaged:
		errs = append(errs, validateNERManaged(n)...)
		errs = append(errs, validateNERModelSource(n)...)
		errs = append(errs, validateNERDevice(n)...)
	case NERModeSidecar, NERModeRemote:
		errs = append(errs, validateNERService(n)...)
	default:
		errs = append(errs, errors.New("settings.pii.ner.mode must be managed, sidecar or remote"))
	}
	if n.MinScore <= 0 || n.MinScore > 1 {
		errs = append(errs, errors.New("settings.pii.ner.min_score must be in (0, 1]"))
	}
	if n.CommonWordMinScore < n.MinScore || n.CommonWordMinScore > 1 {
		errs = append(errs, errors.New("settings.pii.ner.common_word_min_score must be between min_score and 1"))
	}
	for i, l := range n.Labels {
		if !nerLabels[l] {
			errs = append(errs, fmt.Errorf("settings.pii.ner.labels[%d]: %q is not one of PERSON, ORG, LOCATION, ADDRESS", i, l))
		}
	}
	if n.Workers < 0 {
		errs = append(errs, errors.New("settings.pii.ner.workers must be >= 0"))
	}
	if n.Threads < 0 {
		errs = append(errs, errors.New("settings.pii.ner.threads must be >= 0"))
	}
	if n.Timeout <= 0 || n.Timeout > time.Minute {
		errs = append(errs, errors.New("settings.pii.ner.timeout must be between 0 and 1m"))
	}
	if len(n.NeverMask) > maxNeverMaskTerms {
		errs = append(errs, fmt.Errorf("settings.pii.ner.never_mask: at most %d entries", maxNeverMaskTerms))
	}
	for i, w := range n.NeverMask {
		switch {
		case strings.TrimSpace(w) == "":
			errs = append(errs, fmt.Errorf("settings.pii.ner.never_mask[%d]: must not be empty", i))
		case utf8.RuneCountInString(w) > maxNeverMaskRunes:
			errs = append(errs, fmt.Errorf("settings.pii.ner.never_mask[%d]: at most %d characters", i, maxNeverMaskRunes))
		}
	}
	if n.Cache.IsEnabled() {
		if n.Cache.TTL <= 0 {
			errs = append(errs, errors.New("settings.pii.ner.cache.ttl must be > 0"))
		}
		if n.Cache.MaxEntries <= 0 {
			errs = append(errs, errors.New("settings.pii.ner.cache.max_entries must be > 0"))
		}
	}
	return errs
}
