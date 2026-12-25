package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
	"github.com/voidmind-io/voidllm/pkg/crypto"
	"github.com/voidmind-io/voidllm/pkg/sanitize"
)

// createMCPServerRequest is the JSON body accepted by CreateMCPServer.
type createMCPServerRequest struct {
	Name       string `json:"name"`
	Alias      string `json:"alias"`
	URL        string `json:"url"`
	AuthType   string `json:"auth_type"`   // "none", "bearer", "header", "oauth", or "oauth_user"
	AuthHeader string `json:"auth_header"` // header name for "header" auth type
	AuthToken  string `json:"auth_token"`  // plaintext; encrypted before storage, never returned

	// OAuth fields. oauth_token_url, oauth_client_id and oauth_client_secret
	// are required when auth_type is "oauth" (client credentials flow). For
	// "oauth_user" (each user signs in) the endpoints are discovered; an
	// administrator may supply oauth_client_id (and oauth_client_secret) to use
	// a pre-registered client, and oauth_scopes to override the scopes.
	OAuthTokenURL     string `json:"oauth_token_url"`
	OAuthClientID     string `json:"oauth_client_id"`
	OAuthClientSecret string `json:"oauth_client_secret"` // plaintext; encrypted before storage, never returned
	OAuthScopes       string `json:"oauth_scopes"`        // optional space-separated scopes
	// OAuthClientRegistration is how VoidLLM identifies itself for
	// "oauth_user": "auto" (default), "cimd" (client metadata document) or
	// "dcr" (dynamic registration). Ignored when oauth_client_id is set.
	OAuthClientRegistration string `json:"oauth_client_registration"`

	// ProtocolVersion pins the MCP protocol era for this server: "auto" (the
	// default, also what an empty value normalizes to) probes the upstream via
	// server/discover, falling back to a legacy initialize handshake when
	// needed (mcp.HTTPTransport.probeEra). Any other value must be one of
	// mcp.SupportedVersions() and skips that probe entirely. Only needed when
	// auto-detection guesses wrong for a specific upstream — see
	// docs/mcp/servers.md.
	ProtocolVersion string `json:"protocol_version"`
}

// updateMCPServerRequest is the JSON body accepted by UpdateMCPServer.
// All fields are optional; a nil pointer means the field is left unchanged.
type updateMCPServerRequest struct {
	Name            *string `json:"name"`
	Alias           *string `json:"alias"`
	URL             *string `json:"url"`
	AuthType        *string `json:"auth_type"`
	AuthHeader      *string `json:"auth_header"`
	AuthToken       *string `json:"auth_token"` // plaintext; encrypted before storage, never returned
	CodeModeEnabled *bool   `json:"code_mode_enabled"`

	// OAuth Client Credentials Flow fields. Non-nil to update the field.
	OAuthTokenURL     *string `json:"oauth_token_url"`
	OAuthClientID     *string `json:"oauth_client_id"`
	OAuthClientSecret *string `json:"oauth_client_secret"` // plaintext; encrypted before storage, never returned
	OAuthScopes       *string `json:"oauth_scopes"`
	// OAuthClientRegistration, when non-nil, changes the client registration
	// preference of an "oauth_user" server and runs discovery again.
	OAuthClientRegistration *string `json:"oauth_client_registration"`

	// ProtocolVersion, when non-nil, updates the protocol era pin. See
	// createMCPServerRequest.ProtocolVersion.
	ProtocolVersion *string `json:"protocol_version"`
}

// connectionField returns the JSON name of the first address or sign-in field
// that r carries, or "" when it carries none. A field counts as carried as soon
// as it is present, also with its current value.
func (r *updateMCPServerRequest) connectionField() string {
	switch {
	case r.URL != nil:
		return "url"
	case r.OAuthTokenURL != nil:
		return "oauth_token_url"
	case r.AuthType != nil:
		return "auth_type"
	case r.AuthHeader != nil:
		return "auth_header"
	case r.AuthToken != nil:
		return "auth_token"
	case r.OAuthClientID != nil:
		return "oauth_client_id"
	case r.OAuthClientSecret != nil:
		return "oauth_client_secret"
	case r.OAuthScopes != nil:
		return "oauth_scopes"
	case r.OAuthClientRegistration != nil:
		return "oauth_client_registration"
	}
	return ""
}

// Refusals of actions that a team key or a service account of a team may not
// perform on the MCP servers of its team.
const (
	teamMachineKeyLifecycleDenial = "team keys and team service accounts cannot delete, activate or deactivate MCP servers"
	teamMachineKeyUnblockDenial   = "team keys and team service accounts cannot unblock tools"
	teamMachineKeyFieldDenial     = "team keys and team service accounts cannot change the address or sign-in of an MCP server: "
	teamMachineKeyAliasDenial     = "team keys and team service accounts cannot change the alias of an MCP server"
	teamMachineKeyDiscoveryDenial = "team keys and team service accounts cannot change the address or sign-in of an MCP server"
)

// mcpServerResponse is the JSON representation of an MCP server returned by the API.
// Auth tokens and OAuth client secrets are never included in the response — they are write-only.
type mcpServerResponse struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Alias string `json:"alias"`
	// URL is returned in full only to callers who may modify the address of
	// the server; others, team keys and team service accounts included,
	// receive scheme, host and port.
	URL        string `json:"url"`
	AuthType   string `json:"auth_type"`
	AuthHeader string `json:"auth_header,omitempty"`
	IsActive   bool   `json:"is_active"`
	// Source indicates how this server was registered: "api" for Admin
	// API-created servers, "yaml" for config-file-sourced servers.
	Source string  `json:"source"`
	Scope  string  `json:"scope"` // "global", "org", "team", or "user"
	OrgID  *string `json:"org_id,omitempty"`
	TeamID *string `json:"team_id,omitempty"`
	// OwnerUserID is the owning user of a personal ("user" scope) server.
	OwnerUserID     *string `json:"owner_user_id,omitempty"`
	CodeModeEnabled bool    `json:"code_mode_enabled"`
	CreatedAt       string  `json:"created_at"`
	UpdatedAt       string  `json:"updated_at"`

	// HasAuthToken and HasOAuthClientSecret report whether a credential is
	// stored. The values themselves are never returned.
	HasAuthToken         bool `json:"has_auth_token"`
	HasOAuthClientSecret bool `json:"has_oauth_client_secret"`

	// OAuth fields. Only present when auth_type is "oauth" or "oauth_user".
	// The client secret is never returned.
	// url, oauth_token_url, oauth_issuer and oauth_resource are returned in
	// full only to callers who may modify the address of the server; others
	// receive scheme, host and port.
	OAuthTokenURL string `json:"oauth_token_url,omitempty"`
	OAuthClientID string `json:"oauth_client_id,omitempty"`
	OAuthScopes   string `json:"oauth_scopes,omitempty"`
	// OAuthClientMode, OAuthIssuer and OAuthResource are the discovered
	// configuration of an "oauth_user" server: how VoidLLM identifies itself
	// (manual, cimd or dcr), the authorization server and the RFC 8707
	// resource.
	OAuthClientMode string `json:"oauth_client_mode,omitempty"`
	OAuthIssuer     string `json:"oauth_issuer,omitempty"`
	OAuthResource   string `json:"oauth_resource,omitempty"`
	// OAuthRedirectURI is the redirect URI sign-ins send as of the last
	// discovery: the one to register upstream for a client entered by hand.
	OAuthRedirectURI string `json:"oauth_redirect_uri,omitempty"`
	// OAuthScopesFromDiscovery is true when oauth_scopes came from the
	// provider's metadata and not from an administrator.
	OAuthScopesFromDiscovery bool `json:"oauth_scopes_from_discovery,omitempty"`
	// OAuthClientRegistration is the client registration preference of an
	// "oauth_user" server: auto, cimd or dcr.
	OAuthClientRegistration string `json:"oauth_client_registration,omitempty"`

	// ProtocolVersion is the effective protocol era pin: "auto" or one of
	// mcp.SupportedVersions(). See createMCPServerRequest.ProtocolVersion.
	ProtocolVersion string `json:"protocol_version"`
}

// testMCPServerResponse is the JSON response from TestMCPServerConnection.
type testMCPServerResponse struct {
	Success bool   `json:"success"`
	Tools   int    `json:"tools,omitempty"`
	Error   string `json:"error,omitempty"`
}

// validMCPAuthTypes is the set of supported MCP server auth type values.
var validMCPAuthTypes = map[string]bool{
	"none":                true,
	"bearer":              true,
	"header":              true,
	"oauth":               true,
	mcp.AuthTypeOAuthUser: true,
}

// mcpAliasRe matches a valid MCP server alias: lowercase alphanumeric characters
// and hyphens, starting with an alphanumeric character.
var mcpAliasRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// blockedHeaders is the set of structural HTTP header names that must not be
// overridden by the auth_header field. Comparison is done on the lowercased value.
var blockedHeaders = map[string]bool{
	"host":              true,
	"content-type":      true,
	"content-length":    true,
	"transfer-encoding": true,
	"connection":        true,
	"upgrade":           true,
	"te":                true,
	"trailer":           true,
}

// reservedMCPProtocolHeaders is the set of MCP standard request header names
// (docs/mcp-v2.md §4.2, plus the legacy Mcp-Session-Id) that auth_header must
// never be configured as. Comparison is done on the lowercased value,
// mirroring blockedHeaders above.
//
// mcp.HTTPTransport.Forward (the transparent streaming proxy path,
// HandleMCPProxy) sets these headers from the caller's own request, which
// mcp_proxy.go's validateMCPHeaders has already cross-checked against the
// request body. auth_header is applied by the same transport, to the same
// outbound request — see http_transport.go's rawPost/Forward, which now set
// authentication before these MCP headers specifically so that even an
// already-registered server with a legacy misconfiguration cannot have its
// auth credential silently win a name collision. Rejecting the
// misconfiguration here, at registration time, is the primary defense: only
// an admin can configure auth_header, so this is not a privilege escalation,
// but it does defeat the header/body validation HandleMCPProxy performs on
// every request if left unrejected (docs/mcp-v2.md, review finding C4).
var reservedMCPProtocolHeaders = map[string]bool{
	strings.ToLower(mcp.HeaderProtocolVersion): true,
	strings.ToLower(mcp.HeaderMethod):          true,
	strings.ToLower(mcp.HeaderName):            true,
	strings.ToLower(mcp.HeaderSessionID):       true,
}

// reservedMCPParamHeaderPrefix is the lowercased prefix of the documented
// Mcp-Param-{Name} header family (MCP Streamable HTTP §4.3, tool-input-
// schema parameters mirrored onto headers) that auth_header must also never
// be configured as — see reservedMCPProtocolHeaders' doc.
const reservedMCPParamHeaderPrefix = "mcp-param-"

// isReservedMCPHeader reports whether name (in any case) names an MCP
// standard request header — or falls under the Mcp-Param-* family — that
// auth_header must not be configured as. See reservedMCPProtocolHeaders' doc.
func isReservedMCPHeader(name string) bool {
	lower := strings.ToLower(name)
	return reservedMCPProtocolHeaders[lower] || strings.HasPrefix(lower, reservedMCPParamHeaderPrefix)
}

// invalidMCPProtocolVersionMsg builds the validation error message for an
// unrecognized protocol_version value, naming every accepted choice.
func invalidMCPProtocolVersionMsg() string {
	return "protocol_version must be one of: " + strings.Join(mcp.VersionChoices(), ", ")
}

// hostLookupTimeout bounds the DNS lookup done while validating a URL.
const hostLookupTimeout = 3 * time.Second

// HostResolver resolves a host name to its addresses. *net.Resolver satisfies
// it; tests substitute a fake so they never reach real DNS.
type HostResolver interface {
	// LookupHost returns the addresses host resolves to.
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// hostResolver returns the resolver used to validate URLs: Handler.Resolver,
// or net.DefaultResolver when it is unset.
func (h *Handler) hostResolver() HostResolver {
	if h.Resolver != nil {
		return h.Resolver
	}
	return net.DefaultResolver
}

// validateMCPServerURL checks that rawURL is an http/https URL that does not
// point to or resolve to an address rejected by mcp.IsBlockedIP (loopback,
// private, link-local, unspecified, shared address space, cloud metadata). It is called
// on both creation and update to prevent SSRF attacks via registered MCP servers.
// Hosts and addresses the policy allows (settings.network.allowed_private_hosts)
// pass, and a policy with AllowAll disables the check.
// DNS resolution failures are tolerated at registration time — they are checked
// again at call time by the transport layer.
func validateMCPServerURL(ctx context.Context, resolver HostResolver, rawURL string, policy mcp.SSRFPolicy) error {
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return fmt.Errorf("URL must start with http:// or https://")
	}
	if policy.AllowAll {
		return nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		// The parse error quotes the URL, which may carry a credential.
		return errors.New("invalid URL")
	}
	host := u.Hostname()
	if policy.AllowsHost(host) {
		return nil
	}

	if strings.EqualFold(host, "localhost") {
		return fmt.Errorf("URL must not point to localhost")
	}

	if isLiteral, blocked := blockedHostLiteral(host); isLiteral {
		if blocked {
			return fmt.Errorf("URL must not point to a private or internal network address")
		}
		return nil
	}

	lookupCtx, cancel := context.WithTimeout(ctx, hostLookupTimeout)
	defer cancel()
	ips, err := resolver.LookupHost(lookupCtx, host)
	if err != nil {
		// DNS resolution failure is acceptable at registration time.
		return nil
	}
	for _, ipStr := range ips {
		if _, blocked := blockedHostLiteral(ipStr); blocked && !policy.AllowsHost(ipStr) {
			return fmt.Errorf("URL must not point to a private or internal network address")
		}
	}
	return nil
}

// blockedHostLiteral classifies host, as returned by url.URL.Hostname, as an
// IP literal. isLiteral is true when host is an IP literal, optionally carrying
// an IPv6 zone ("%eth0" or "%25eth0"); the zone is ignored and the address part
// is checked with mcp.IsBlockedAddr. A host containing a zone separator whose
// address part does not parse is reported as a blocked literal. For any other
// host both results are false.
func blockedHostLiteral(host string) (isLiteral, blocked bool) {
	addrPart, _, zoned := strings.Cut(host, "%")
	addr, err := netip.ParseAddr(addrPart)
	if err != nil {
		return zoned, zoned
	}
	return true, mcp.IsBlockedAddr(addr)
}

// mcpTestTimeout is the per-request deadline used by TestMCPServerConnection.
const mcpTestTimeout = 30 * time.Second

// mcpServerToResponse converts a db.MCPServer to its API wire representation.
// The scope field is derived from the OrgID and TeamID fields: a server with
// a non-nil OwnerUserID has scope "user", a non-nil TeamID has scope "team",
// non-nil OrgID has scope "org", and all nil yields scope "global".
func mcpServerToResponse(s *db.MCPServer) mcpServerResponse {
	scope := "global"
	if s.OwnerUserID != nil {
		scope = "user"
	} else if s.TeamID != nil {
		scope = "team"
	} else if s.OrgID != nil {
		scope = "org"
	}
	return mcpServerResponse{
		ID:              s.ID,
		Name:            s.Name,
		Alias:           s.Alias,
		URL:             s.URL,
		AuthType:        s.AuthType,
		AuthHeader:      s.AuthHeader,
		IsActive:        s.IsActive,
		Source:          s.Source,
		Scope:           scope,
		OrgID:           s.OrgID,
		TeamID:          s.TeamID,
		OwnerUserID:     s.OwnerUserID,
		CodeModeEnabled: s.CodeModeEnabled,
		CreatedAt:       db.CanonicalTimestamp(s.CreatedAt),
		UpdatedAt:       db.CanonicalTimestamp(s.UpdatedAt),
		OAuthTokenURL:   s.OAuthTokenURL,
		OAuthClientID:   s.OAuthClientID,
		OAuthScopes:     s.OAuthScopes,
		ProtocolVersion: s.ProtocolVersion,

		OAuthClientMode:          s.OAuthClientMode,
		OAuthIssuer:              s.OAuthIssuer,
		OAuthResource:            s.OAuthResource,
		OAuthRedirectURI:         s.OAuthRedirectURI,
		OAuthScopesFromDiscovery: s.OAuthScopesFromDiscovery,
		OAuthClientRegistration:  oauthClientRegistrationOf(s),

		HasAuthToken:         s.AuthTokenEnc != nil && *s.AuthTokenEnc != "",
		HasOAuthClientSecret: s.OAuthClientSecretEnc != nil && *s.OAuthClientSecretEnc != "",
	}
}

// validateMCPAlias checks that the alias is URL-safe and not the reserved
// value "voidllm". It returns a non-empty error message when the alias is invalid.
func validateMCPAlias(alias string) string {
	if alias == "voidllm" {
		return `alias "voidllm" is reserved`
	}
	if !mcpAliasRe.MatchString(alias) {
		return "alias must contain only lowercase alphanumeric characters and hyphens, and must start with an alphanumeric character"
	}
	return ""
}

// validateAndNormalizeMCPServerRequest validates the common fields of a create
// request and returns the normalized auth type plus whether validation passed.
// When ok is false the HTTP 400 response has already been written; the caller
// must return nil to Fiber without further processing.
func validateAndNormalizeMCPServerRequest(c fiber.Ctx, req *createMCPServerRequest, h *Handler) (authType string, ok bool) {
	policy := h.mcpSSRFPolicy()
	ctx := c.Context()
	resolver := h.hostResolver()
	fail := func(msg string) (string, bool) {
		_ = apierror.BadRequest(c, msg)
		return "", false
	}

	if req.Name == "" {
		return fail("name is required")
	}
	if req.Alias == "" {
		return fail("alias is required")
	}
	if req.URL == "" {
		return fail("url is required")
	}
	if err := validateMCPServerURL(ctx, resolver, req.URL, policy); err != nil {
		return fail(err.Error())
	}
	if msg := validateMCPAlias(req.Alias); msg != "" {
		return fail(msg)
	}
	if !mcp.ValidOrAuto(req.ProtocolVersion) {
		return fail(invalidMCPProtocolVersionMsg())
	}
	if req.ProtocolVersion == "" {
		req.ProtocolVersion = mcp.VersionAuto
	}

	at := req.AuthType
	if at == "" {
		at = "none"
	}
	if !validMCPAuthTypes[at] {
		return fail("auth_type must be one of: none, bearer, header, oauth, oauth_user")
	}
	if req.AuthToken != "" && at != "bearer" && at != "header" {
		return fail("auth_token is only accepted for auth_type bearer or header")
	}
	if req.OAuthClientSecret != "" && at != "oauth" && at != mcp.AuthTypeOAuthUser {
		return fail("oauth_client_secret is only accepted for auth_type oauth or oauth_user")
	}
	if at == "header" && req.AuthHeader == "" {
		return fail(`auth_header is required when auth_type is "header"`)
	}
	if at == "header" && blockedHeaders[strings.ToLower(req.AuthHeader)] {
		_ = apierror.Send(c, fiber.StatusBadRequest, "invalid_auth_header",
			"auth_header cannot override structural HTTP headers")
		return "", false
	}
	if at == "header" && isReservedMCPHeader(req.AuthHeader) {
		_ = apierror.Send(c, fiber.StatusBadRequest, "invalid_auth_header",
			"auth_header cannot override MCP protocol headers")
		return "", false
	}
	if at == "oauth" {
		if req.OAuthClientID == "" {
			return fail(`oauth_client_id is required when auth_type is "oauth"`)
		}
		if req.OAuthClientSecret == "" {
			return fail(`oauth_client_secret is required when auth_type is "oauth"`)
		}
		if req.OAuthTokenURL != "" {
			if !strings.HasPrefix(req.OAuthTokenURL, "https://") {
				return fail("oauth_token_url must use HTTPS")
			}
			if err := validateMCPServerURL(ctx, resolver, req.OAuthTokenURL, policy); err != nil {
				return fail("oauth_token_url: " + err.Error())
			}
		}
	}
	if req.OAuthClientRegistration != "" {
		if !validClientRegistration(req.OAuthClientRegistration) {
			return fail(clientRegistrationError)
		}
		if at != mcp.AuthTypeOAuthUser {
			return fail("oauth_client_registration is only accepted for auth_type oauth_user")
		}
	}
	if at == mcp.AuthTypeOAuthUser {
		if req.OAuthTokenURL != "" {
			return fail("oauth_token_url is discovered for auth_type oauth_user and not accepted")
		}
		if req.OAuthClientSecret != "" && req.OAuthClientID == "" {
			return fail("oauth_client_secret requires oauth_client_id")
		}
	}
	return at, true
}

// createMCPServerWithTokenAndOAuth generates the server ID, encrypts the
// plaintext auth token and OAuth client secret (when provided) using that ID as
// AAD, and inserts the row together with its credentials in a single INSERT, so
// no active row without its credentials is ever visible. Returns the persisted
// server. On conflict it returns a wrapped db.ErrConflict; on other errors it
// logs and returns the error unwrapped. Callers are responsible for translating
// errors to HTTP responses.
func (h *Handler) createMCPServerWithTokenAndOAuth(c fiber.Ctx, params db.CreateMCPServerParams, authToken, oauthClientSecret string) (*db.MCPServer, error) {
	ctx := c.Context()

	// A server with per-user OAuth discovers its authorization server before
	// the row is written; a failure has already been answered.
	var prepared *oauthPrepared
	if params.AuthType == mcp.AuthTypeOAuthUser {
		var prepErr error
		prepared, prepErr = h.prepareOAuthUser(c, params.URL, params.OAuthClientID, params.OAuthClientRegistration, params.OwnerUserID != nil)
		if prepErr != nil {
			return nil, prepErr
		}
		prepared.applyCreate(&params, h.OAuthUser)
	}

	id, idErr := uuid.NewV7()
	if idErr != nil {
		h.Log.ErrorContext(ctx, "create mcp server: generate id", slog.String("error", idErr.Error()))
		return nil, idErr
	}
	params.ID = id.String()

	if authToken != "" {
		enc, encErr := crypto.EncryptString(authToken, h.EncryptionKey, mcpServerAAD(params.ID))
		if encErr != nil {
			h.Log.ErrorContext(ctx, "create mcp server: encrypt auth token", slog.String("error", encErr.Error()))
			return nil, encErr
		}
		params.AuthTokenEnc = &enc
	}
	if oauthClientSecret != "" {
		enc, encErr := crypto.EncryptString(oauthClientSecret, h.EncryptionKey, mcpServerAAD(params.ID))
		if encErr != nil {
			h.Log.ErrorContext(ctx, "create mcp server: encrypt oauth client secret", slog.String("error", encErr.Error()))
			return nil, encErr
		}
		params.OAuthClientSecretEnc = &enc
	}

	s, err := h.DB.CreateMCPServer(ctx, params)
	if err != nil {
		if !errors.Is(err, db.ErrConflict) && !errors.Is(err, db.ErrNotFound) {
			h.Log.ErrorContext(ctx, "create mcp server: db insert", slog.String("error", err.Error()))
		}
		return nil, err
	}
	if prepared != nil {
		completed, finishErr := h.finishOAuthUser(ctx, s, prepared)
		if finishErr != nil {
			h.Log.ErrorContext(ctx, "create mcp server: register oauth client", slog.String("error", finishErr.Error()))
			if delErr := h.DB.DeleteMCPServer(ctx, s.ID); delErr != nil {
				h.Log.ErrorContext(ctx, "create mcp server: remove unregistered server", slog.String("error", delErr.Error()))
			}
			return nil, responseWritten(apierror.Send(c, fiber.StatusBadGateway, "oauth_registration_failed",
				"client registration with the authorization server failed"))
		}
		s = completed
	}
	return s, nil
}

// checkMCPServerReadPermission verifies that the caller may read a server.
// The rules are intentionally less restrictive than the write permission check:
//   - system_admin: always allowed.
//   - org_admin / team_admin / member: allowed for org- or team-scoped servers
//     where the caller's org matches the server's org.
//   - Global servers (org_id IS NULL) are restricted to system_admin here. The
//     metadata and tool list of a server are opened further by
//     checkMCPServerDetailPermission.
//   - Personal servers (owner_user_id set) are readable by their owner only;
//     everyone else, system_admin included, receives 404. Org admins use
//     checkMCPServerMetadataPermission for the metadata-only read.
//
// It writes the appropriate 401/403 response and returns an error when access
// is denied.
func (h *Handler) checkMCPServerReadPermission(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo) error {
	if ki == nil {
		return responseWritten(apierror.Unauthorized(c, "authentication required"))
	}
	if server.OwnerUserID != nil {
		return checkPersonalMCPServerAccess(c, server, ki, false)
	}
	if ki.Role == auth.RoleSystemAdmin {
		return nil
	}
	// Global servers are readable by system_admin only.
	if server.OrgID == nil {
		return responseWritten(apierror.Forbidden(c, "system_admin role required to access global servers"))
	}
	// Org- or team-scoped: caller must belong to the same org.
	if *server.OrgID != ki.OrgID {
		return responseWritten(apierror.Forbidden(c, "access denied"))
	}
	if server.TeamID != nil {
		// Team-scoped: readable by org_admin (or higher) of the server's org,
		// by a caller whose key is scoped to the same team, or by a person who
		// is team admin of that team. This mirrors the team check in
		// checkMCPServerScopePermission. A team-bound service-account key
		// carries its service account's team in KeyInfo.TeamID (see
		// auth.KeyInfoFromRecord).
		if ki.Role != auth.RoleOrgAdmin && ki.TeamID != *server.TeamID {
			admin, err := h.administersTeam(c.Context(), ki, *server.TeamID)
			if err != nil {
				h.Log.ErrorContext(c.Context(), "mcp server read permission: check team admin", slog.String("error", err.Error()))
				return responseWritten(apierror.InternalError(c, "failed to verify team membership"))
			}
			if !admin {
				return responseWritten(apierror.Forbidden(c, "access denied: server belongs to a different team"))
			}
		}
	}
	return nil
}

// checkMCPServerDetailPermission authorizes the two reads of a single server
// that match what the management list shows: its metadata and its tool list.
// In addition to checkMCPServerReadPermission, every authenticated caller may
// read an active global server, and a member of a team may read the team's
// active servers. A person's key that is bound to a team reads the servers of
// that team only, unless the person is org admin or higher. A person reads an
// inactive team server only as team admin of that team (see keyBoundTo) or as
// org admin or higher. The blocklist, tool
// refresh, connection test and every write keep their own checks. It writes the
// response and returns an error when access is denied.
func (h *Handler) checkMCPServerDetailPermission(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo) error {
	if ki == nil || server.OwnerUserID != nil {
		return h.checkMCPServerReadPermission(c, server, ki)
	}
	if server.OrgID == nil && server.TeamID == nil && server.IsActive {
		return nil
	}
	// Team servers read by a person of the server's org. Keys without a user
	// and system admins follow the general read rule.
	if server.TeamID == nil || server.OrgID == nil || *server.OrgID != ki.OrgID ||
		ki.UserID == "" || auth.HasRole(ki.Role, auth.RoleSystemAdmin) {
		return h.checkMCPServerReadPermission(c, server, ki)
	}
	if auth.HasRole(ki.Role, auth.RoleOrgAdmin) {
		return nil
	}
	if server.IsActive {
		member, err := h.reachesTeam(c.Context(), ki, *server.TeamID)
		if err != nil {
			h.Log.ErrorContext(c.Context(), "mcp server detail permission: check team membership", slog.String("error", err.Error()))
			return responseWritten(apierror.InternalError(c, "failed to verify team membership"))
		}
		if member {
			return nil
		}
	}
	admin, err := h.administersTeam(c.Context(), ki, *server.TeamID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "mcp server detail permission: check team admin", slog.String("error", err.Error()))
		return responseWritten(apierror.InternalError(c, "failed to verify team membership"))
	}
	if admin {
		return nil
	}
	return responseWritten(apierror.Forbidden(c, "access denied"))
}

// mcpGrantAllows reports whether the org, team and key access grants allow ki
// to use the global MCP server serverID. It is the grant check of the MCP proxy
// and of OAuth sign-in: the in-memory access cache when configured, otherwise
// the database.
func (h *Handler) mcpGrantAllows(ctx context.Context, ki *auth.KeyInfo, serverID string) (bool, error) {
	if h.MCPAccessCache != nil {
		return h.MCPAccessCache.Check(ki.OrgID, ki.TeamID, ki.ID, serverID), nil
	}
	return h.DB.CheckMCPAccess(ctx, ki.OrgID, ki.TeamID, ki.ID, serverID)
}

// checkMCPServerToolsGrant refuses the tool list of a global server to a caller
// who may not use the server. As in the MCP proxy and Code Mode, the built-in
// server and system admins need no grant, and org and team servers are not
// subject to grants. It writes the response and returns an error when access is
// denied.
func (h *Handler) checkMCPServerToolsGrant(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo) error {
	if server.OrgID != nil || server.TeamID != nil || server.Source == "builtin" {
		return nil
	}
	if ki == nil {
		return responseWritten(apierror.Unauthorized(c, "authentication required"))
	}
	if auth.HasRole(ki.Role, auth.RoleSystemAdmin) {
		return nil
	}
	allowed, err := h.mcpGrantAllows(c.Context(), ki, server.ID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "mcp server tools: check access", slog.String("error", err.Error()))
		return responseWritten(apierror.InternalError(c, "failed to check access"))
	}
	if !allowed {
		return responseWritten(apierror.Forbidden(c, "this MCP server is not enabled for your organization, team or key"))
	}
	return nil
}

// checkMCPServerScopePermission verifies that the caller has sufficient RBAC
// privilege to mutate a server based on its scope. It writes the appropriate
// 403 response and returns an error when access is denied.
func (h *Handler) checkMCPServerScopePermission(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo) error {
	if ki == nil {
		return responseWritten(apierror.Forbidden(c, "authentication required"))
	}

	// Personal: the owner only (org admins may delete, see
	// checkMCPServerDeletePermission), everyone else gets 404.
	if server.OwnerUserID != nil {
		return checkPersonalMCPServerAccess(c, server, ki, false)
	}

	denial, err := mcpSharedServerEditDenial(server, ki, func(teamID string) (bool, error) {
		return h.administersTeam(c.Context(), ki, teamID)
	})
	if err != nil {
		h.Log.ErrorContext(c.Context(), "mcp server scope permission: check team admin", slog.String("error", err.Error()))
		return responseWritten(apierror.InternalError(c, "failed to verify team membership"))
	}
	if denial != "" {
		return responseWritten(apierror.Forbidden(c, denial))
	}
	return nil
}

// mcpSharedServerEditDenial is the rule of who may modify a global, org or
// team server. A team key or a service account of a team passes it for the
// servers of its team, but the handlers limit what it may change there. It
// returns the reason ki may not, or an empty string when ki may. administers
// reports whether the caller's user is team admin of a team and is only asked
// for team servers.
func mcpSharedServerEditDenial(server *db.MCPServer, ki *auth.KeyInfo, administers func(teamID string) (bool, error)) (string, error) {
	if server.TeamID != nil {
		// Team-scoped: a person needs the team_admin role in that team (by
		// team membership), a machine key the team_admin level (a team key or
		// a team-bound service account), and org_admin or higher always
		// qualifies. The caller must belong to the same org.
		orgLevel := ki.Role == auth.RoleOrgAdmin || ki.Role == auth.RoleSystemAdmin
		machineTeamAdmin := teamMachineKey(ki)
		if !orgLevel && !machineTeamAdmin {
			admin, err := administers(*server.TeamID)
			if err != nil {
				return "", err
			}
			if !admin {
				return "team_admin role required to modify this server", nil
			}
		}
		if ki.Role != auth.RoleSystemAdmin && *server.OrgID != ki.OrgID {
			return "access denied: server belongs to a different organization", nil
		}
		// Team-scoped machine keys are bound to their own team: they must not
		// mutate servers belonging to sibling teams within the same org.
		if machineTeamAdmin && ki.TeamID != *server.TeamID {
			return "access denied: server belongs to a different team", nil
		}
		return "", nil
	}

	if server.OrgID != nil {
		// Org-scoped: org_admin or higher, and the caller must belong to the same org.
		if ki.Role != auth.RoleOrgAdmin && ki.Role != auth.RoleSystemAdmin {
			return "org_admin role required to modify this server", nil
		}
		if ki.Role != auth.RoleSystemAdmin && *server.OrgID != ki.OrgID {
			return "access denied: server belongs to a different organization", nil
		}
		return "", nil
	}

	// Global: system_admin only.
	if ki.Role != auth.RoleSystemAdmin {
		return "system_admin role required to modify global servers", nil
	}
	return "", nil
}

// mcpServerResponses converts servers to their wire representation for the
// caller of c. A caller who may not modify a server receives its configured
// URLs reduced to scheme, host and port, and so does a team key or a service
// account of a team for every server. The team roles of the caller are
// loaded at most once, however many servers there are. When that lookup fails
// it is logged and the caller counts as no team admin: the request still
// succeeds, which matters after a change that is already committed, and the
// URLs of the affected servers stay reduced.
func (h *Handler) mcpServerResponses(c fiber.Ctx, servers []db.MCPServer) []mcpServerResponse {
	ki := auth.KeyInfoFromCtx(c)
	var adminTeams []string
	loaded := false
	administers := func(teamID string) (bool, error) {
		if !loaded {
			loaded = true
			ids, err := h.adminTeamIDs(c.Context(), ki, ki.OrgID)
			if err != nil {
				h.Log.ErrorContext(c.Context(), "mcp server response: list admin teams", slog.String("error", err.Error()))
			}
			adminTeams = ids
		}
		return slices.Contains(adminTeams, teamID), nil
	}

	resp := make([]mcpServerResponse, len(servers))
	for i := range servers {
		s := &servers[i]
		resp[i] = mcpServerToResponse(s)
		canEdit := false
		switch {
		case ki == nil, teamMachineKey(ki):
		case s.OwnerUserID != nil:
			canEdit = isMCPServerOwner(s, ki)
		default:
			denial, err := mcpSharedServerEditDenial(s, ki, administers)
			canEdit = err == nil && denial == ""
		}
		if !canEdit {
			// The resource identifier of a server is its URL.
			resp[i].URL = sanitize.URL(resp[i].URL)
			resp[i].OAuthTokenURL = sanitize.URL(resp[i].OAuthTokenURL)
			resp[i].OAuthIssuer = sanitize.URL(resp[i].OAuthIssuer)
			resp[i].OAuthResource = sanitize.URL(resp[i].OAuthResource)
		}
	}
	return resp
}

// sendMCPServer writes server with status, as mcpServerResponses shows it to
// the caller.
func (h *Handler) sendMCPServer(c fiber.Ctx, status int, server *db.MCPServer) error {
	return c.Status(status).JSON(h.mcpServerResponses(c, []db.MCPServer{*server})[0])
}

// sendMCPServers writes servers as mcpServerResponses shows them to the caller.
func (h *Handler) sendMCPServers(c fiber.Ctx, servers []db.MCPServer) error {
	return c.JSON(h.mcpServerResponses(c, servers))
}

// CreateMCPServer handles POST /api/v1/mcp-servers.
// It persists a new global MCP server (org_id = NULL, team_id = NULL).
//
// @Summary      Create a global MCP server
// @Description  Persists a new global MCP server. The auth token is encrypted at rest and never returned. Requires system admin.
// @Tags         mcp-servers
// @Accept       json
// @Produce      json
// @Param        body  body      createMCPServerRequest  true  "MCP server parameters"
// @Success      201   {object}  mcpServerResponse
// @Failure      400   {object}  swaggerErrorResponse
// @Failure      401   {object}  swaggerErrorResponse
// @Failure      403   {object}  swaggerErrorResponse
// @Failure      409   {object}  swaggerErrorResponse
// @Failure      500   {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers [post]
//
// When an auth token is provided the handler inserts the server without the
// token first to obtain the stable server ID, then encrypts the token using
// that ID as AES-GCM additional authenticated data (AAD), and finally writes
// the encrypted value via UpdateMCPServer. This two-step approach ensures the
// AAD is bound to the immutable ID rather than any mutable field.
func (h *Handler) CreateMCPServer(c fiber.Ctx) error {
	var req createMCPServerRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	authType, ok := validateAndNormalizeMCPServerRequest(c, &req, h)
	if !ok {
		return nil
	}

	keyInfo := auth.KeyInfoFromCtx(c)
	createdBy := ""
	if keyInfo != nil {
		createdBy = keyInfo.UserID
	}

	s, err := h.createMCPServerWithTokenAndOAuth(c, db.CreateMCPServerParams{
		Name:                    req.Name,
		Alias:                   req.Alias,
		URL:                     req.URL,
		AuthType:                authType,
		AuthHeader:              req.AuthHeader,
		AuthTokenEnc:            nil,
		OrgID:                   nil,
		TeamID:                  nil,
		CreatedBy:               createdBy,
		Source:                  "api",
		OAuthTokenURL:           req.OAuthTokenURL,
		OAuthClientID:           req.OAuthClientID,
		OAuthScopes:             req.OAuthScopes,
		OAuthClientRegistration: req.OAuthClientRegistration,
		ProtocolVersion:         req.ProtocolVersion,
	}, req.AuthToken, req.OAuthClientSecret)
	if err != nil {
		if errors.Is(err, errResponseWritten) {
			return nil
		}
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "an MCP server with this alias already exists")
		}
		return apierror.InternalError(c, "failed to create MCP server")
	}

	h.refreshMCPCaches(c.Context())

	if h.ToolCache != nil {
		serverID := s.ID
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			h.ToolCache.RefreshServer(ctx, serverID) //nolint:errcheck
		}()
	}

	// There is no "before" (the server did not exist) — only the live
	// serverID half applies, resolved against the just-refreshed cache
	// above, so a subscriber already able to see a server with this scope
	// (e.g. a system_admin's own global-server view) learns about the new
	// entry immediately (item 1).
	if h.NotifyMCPServerScopeChange != nil {
		h.NotifyMCPServerScopeChange(nil, s.ID)
	}

	return h.sendMCPServer(c, fiber.StatusCreated, s)
}

// CreateOrgMCPServer handles POST /api/v1/orgs/:org_id/mcp-servers.
// It persists a new org-scoped MCP server (org_id = URL param, team_id = NULL).
//
// @Summary      Create an org-scoped MCP server
// @Description  Persists a new MCP server scoped to the given organization. Requires org admin.
// @Tags         mcp-servers
// @Accept       json
// @Produce      json
// @Param        org_id  path      string                  true  "Organization ID"
// @Param        body    body      createMCPServerRequest  true  "MCP server parameters"
// @Success      201     {object}  mcpServerResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      409     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/mcp-servers [post]
func (h *Handler) CreateOrgMCPServer(c fiber.Ctx) error {
	orgID := c.Params("org_id")

	keyInfo, ok := requireOrgAdmin(c, orgID)
	if !ok {
		return nil
	}

	var req createMCPServerRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	authType, authOK := validateAndNormalizeMCPServerRequest(c, &req, h)
	if !authOK {
		return nil
	}

	createdBy := keyInfo.UserID

	s, err := h.createMCPServerWithTokenAndOAuth(c, db.CreateMCPServerParams{
		Name:                    req.Name,
		Alias:                   req.Alias,
		URL:                     req.URL,
		AuthType:                authType,
		AuthHeader:              req.AuthHeader,
		AuthTokenEnc:            nil,
		OrgID:                   &orgID,
		TeamID:                  nil,
		CreatedBy:               createdBy,
		Source:                  "api",
		OAuthTokenURL:           req.OAuthTokenURL,
		OAuthClientID:           req.OAuthClientID,
		OAuthScopes:             req.OAuthScopes,
		OAuthClientRegistration: req.OAuthClientRegistration,
		ProtocolVersion:         req.ProtocolVersion,
	}, req.AuthToken, req.OAuthClientSecret)
	if err != nil {
		if errors.Is(err, errResponseWritten) {
			return nil
		}
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "an MCP server with this alias already exists")
		}
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "organization not found")
		}
		return apierror.InternalError(c, "failed to create MCP server")
	}

	h.refreshMCPCaches(c.Context())

	if h.ToolCache != nil {
		serverID := s.ID
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			h.ToolCache.RefreshServer(ctx, serverID) //nolint:errcheck
		}()
	}

	// See CreateMCPServer's identical comment: no "before", only the live
	// serverID half applies.
	if h.NotifyMCPServerScopeChange != nil {
		h.NotifyMCPServerScopeChange(nil, s.ID)
	}

	return h.sendMCPServer(c, fiber.StatusCreated, s)
}

// CreateTeamMCPServer handles POST /api/v1/orgs/:org_id/teams/:team_id/mcp-servers.
// It persists a new team-scoped MCP server (org_id and team_id from URL params).
// The team is validated to belong to the given organization.
//
// @Summary      Create a team-scoped MCP server
// @Description  Persists a new MCP server scoped to the given team within an organization. Requires team admin.
// @Tags         mcp-servers
// @Accept       json
// @Produce      json
// @Param        org_id   path      string                  true  "Organization ID"
// @Param        team_id  path      string                  true  "Team ID"
// @Param        body     body      createMCPServerRequest  true  "MCP server parameters"
// @Success      201      {object}  mcpServerResponse
// @Failure      400      {object}  swaggerErrorResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      409      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/teams/{team_id}/mcp-servers [post]
func (h *Handler) CreateTeamMCPServer(c fiber.Ctx) error {
	// requireTeamAdmin validates org membership, fetches and verifies the team
	// belongs to the org, and requires an administrator of the team.
	keyInfo, team, ok := h.requireTeamAdmin(c, c.Params("team_id"))
	if !ok {
		return nil
	}
	orgID := team.OrgID
	teamID := team.ID

	var req createMCPServerRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	authType, authOK := validateAndNormalizeMCPServerRequest(c, &req, h)
	if !authOK {
		return nil
	}

	s, createErr := h.createMCPServerWithTokenAndOAuth(c, db.CreateMCPServerParams{
		Name:                    req.Name,
		Alias:                   req.Alias,
		URL:                     req.URL,
		AuthType:                authType,
		AuthHeader:              req.AuthHeader,
		AuthTokenEnc:            nil,
		OrgID:                   &orgID,
		TeamID:                  &teamID,
		CreatedBy:               keyInfo.UserID,
		Source:                  "api",
		OAuthTokenURL:           req.OAuthTokenURL,
		OAuthClientID:           req.OAuthClientID,
		OAuthScopes:             req.OAuthScopes,
		OAuthClientRegistration: req.OAuthClientRegistration,
		ProtocolVersion:         req.ProtocolVersion,
	}, req.AuthToken, req.OAuthClientSecret)
	if createErr != nil {
		if errors.Is(createErr, errResponseWritten) {
			return nil
		}
		if errors.Is(createErr, db.ErrConflict) {
			return apierror.Conflict(c, "an MCP server with this alias already exists")
		}
		// The team or its org was deleted after the permission check above.
		if errors.Is(createErr, db.ErrNotFound) {
			return apierror.NotFound(c, "team not found")
		}
		return apierror.InternalError(c, "failed to create MCP server")
	}

	h.refreshMCPCaches(c.Context())

	if h.ToolCache != nil {
		serverID := s.ID
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			h.ToolCache.RefreshServer(ctx, serverID) //nolint:errcheck
		}()
	}

	// See CreateMCPServer's identical comment: no "before", only the live
	// serverID half applies.
	if h.NotifyMCPServerScopeChange != nil {
		h.NotifyMCPServerScopeChange(nil, s.ID)
	}

	return h.sendMCPServer(c, fiber.StatusCreated, s)
}

// mcpViewManage is the value of the view query parameter that selects the
// management view of an MCP server list.
const mcpViewManage = "manage"

// mcpManageView reports whether the request asks for the management view. A
// view parameter with any other value is answered with 400 and ok is false.
func mcpManageView(c fiber.Ctx) (manage, ok bool) {
	view, present := c.Queries()["view"]
	if !present {
		return false, true
	}
	if view != mcpViewManage {
		_ = apierror.BadRequest(c, `view must be "manage" or omitted`)
		return false, false
	}
	return true, true
}

// manageableOrgMCPServers returns the management view of the MCP servers of
// orgID for ki, which must already have passed requireOrgAccess. It decides
// what is listed, not what may be changed or used. A key without a user (team
// and service account keys) gets the default list.
func (h *Handler) manageableOrgMCPServers(ctx context.Context, ki *auth.KeyInfo, orgID string) ([]db.MCPServer, error) {
	if ki.UserID == "" {
		return h.DB.ListMCPServersByOrg(ctx, orgID, "")
	}
	filter := db.MCPServerManageFilter{
		OrgID:          orgID,
		OrgManager:     auth.HasRole(ki.Role, auth.RoleOrgAdmin),
		InactiveGlobal: auth.HasRole(ki.Role, auth.RoleSystemAdmin),
	}
	// Personal servers and team memberships count only in the key's own org.
	if ki.OrgID == orgID {
		filter.UserID = ki.UserID
	}
	if !filter.OrgManager {
		// A key bound to a team reads the servers of that team only.
		filter.BoundTeamID = ki.TeamID
		ids, err := h.adminTeamIDs(ctx, ki, orgID)
		if err != nil {
			return nil, fmt.Errorf("list admin teams: %w", err)
		}
		filter.AdminTeamIDs = ids
	}
	return h.DB.ListMCPServersForManagement(ctx, filter)
}

// ListMCPServers handles GET /api/v1/mcp-servers.
// It returns the active, non-deleted global MCP servers ordered by alias
// ascending; with view=manage the inactive ones are included. Intended for
// system_admin use only.
//
// @Summary      List global MCP servers
// @Description  Returns all active global MCP servers ordered by alias. With view=manage inactive global servers are included. Requires system admin.
// @Tags         mcp-servers
// @Produce      json
// @Param        view  query     string  false  "Set to manage to include inactive servers"  Enums(manage)
// @Success      200  {array}   mcpServerResponse
// @Failure      400  {object}  swaggerErrorResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      403  {object}  swaggerErrorResponse
// @Failure      500  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers [get]
func (h *Handler) ListMCPServers(c fiber.Ctx) error {
	ctx := c.Context()

	manage, ok := mcpManageView(c)
	if !ok {
		return nil
	}

	var servers []db.MCPServer
	var err error
	if manage {
		servers, err = h.DB.ListMCPServersForManagement(ctx, db.MCPServerManageFilter{InactiveGlobal: true})
	} else {
		servers, err = h.DB.ListMCPServers(ctx)
	}
	if err != nil {
		h.Log.ErrorContext(ctx, "list mcp servers", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list MCP servers")
	}

	return h.sendMCPServers(c, servers)
}

// ListOrgMCPServers handles GET /api/v1/orgs/:org_id/mcp-servers.
// Without a view parameter it returns the active global and org servers and the
// caller's own active personal servers. With view=manage it returns what the
// caller may see for management, see the Description annotation; that view
// does not change which servers can be used.
//
// @Summary      List org-scoped MCP servers
// @Description  Without view: active global and org MCP servers plus the caller's own active personal servers, ordered by alias. With view=manage: additionally team servers (org admins see all of the organization, other users those of their teams, and with a key bound to a team only that team's) and inactive servers for those who manage them (org: org admin; team: org admin or team admin of the team; global: system admin; personal: the owner). Keys without a user get the same list as without view.
// @Tags         mcp-servers
// @Produce      json
// @Param        org_id  path      string  true   "Organization ID"
// @Param        view    query     string  false  "Set to manage for the management view"  Enums(manage)
// @Success      200     {array}   mcpServerResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/mcp-servers [get]
func (h *Handler) ListOrgMCPServers(c fiber.Ctx) error {
	ctx := c.Context()
	orgID := c.Params("org_id")

	ki, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}
	manage, ok := mcpManageView(c)
	if !ok {
		return nil
	}

	var servers []db.MCPServer
	var err error
	if manage {
		servers, err = h.manageableOrgMCPServers(ctx, ki, orgID)
	} else {
		servers, err = h.DB.ListMCPServersByOrg(ctx, orgID, ki.UserID)
	}
	if err != nil {
		h.Log.ErrorContext(ctx, "list org mcp servers", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list MCP servers")
	}

	return h.sendMCPServers(c, servers)
}

// ListTeamMCPServers handles GET /api/v1/orgs/:org_id/teams/:team_id/mcp-servers.
// It returns team-scoped, org-scoped, and global MCP servers visible to the given team.
//
// @Summary      List team-scoped MCP servers
// @Description  Returns team-scoped, org-scoped, and global MCP servers visible to the given team, ordered by alias.
// @Tags         mcp-servers
// @Produce      json
// @Param        org_id   path      string  true  "Organization ID"
// @Param        team_id  path      string  true  "Team ID"
// @Success      200      {array}   mcpServerResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/teams/{team_id}/mcp-servers [get]
func (h *Handler) ListTeamMCPServers(c fiber.Ctx) error {
	// requireTeamMember validates org membership, fetches and verifies the team
	// belongs to the org, and enforces team membership for non-org-admins.
	_, team, _, ok := h.requireTeamMember(c, c.Params("team_id"))
	if !ok {
		return nil
	}
	orgID := team.OrgID
	teamID := team.ID

	ctx := c.Context()
	servers, err := h.DB.ListMCPServersByTeam(ctx, teamID, orgID, callerUserID(c))
	if err != nil {
		h.Log.ErrorContext(ctx, "list team mcp servers",
			slog.String("org_id", orgID),
			slog.String("team_id", teamID),
			slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list MCP servers")
	}

	return h.sendMCPServers(c, servers)
}

// GetMCPServer handles GET /api/v1/mcp-servers/:server_id.
// Every authenticated member may read an active global server and the active
// servers of their teams (a key bound to a team: of that team); otherwise
// access is granted if the caller has sufficient role for the server's scope.
//
// @Summary      Get an MCP server
// @Description  Returns a single MCP server by ID. Active global servers are readable by every member and active team servers by the members of the team (a user key bound to a team reads only that team's servers, unless the caller is org admin or higher); inactive team servers need the team admin of the team or an org admin. Callers who may not modify the address of the server, team keys and team service accounts included, receive URLs reduced to scheme, host and port. Otherwise access is scope-checked against the caller's role.
// @Tags         mcp-servers
// @Produce      json
// @Param        server_id  path      string  true  "MCP server ID"
// @Success      200        {object}  mcpServerResponse
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      500        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id} [get]
func (h *Handler) GetMCPServer(c fiber.Ctx) error {
	ctx := c.Context()
	id := c.Params("server_id")

	s, err := h.DB.GetMCPServer(ctx, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "get mcp server", slog.String("id", id), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get MCP server")
	}

	ki := auth.KeyInfoFromCtx(c)
	check := h.checkMCPServerDetailPermission
	if s.IsPersonal() {
		check = h.checkMCPServerMetadataPermission
	}
	if permErr := check(c, s, ki); permErr != nil {
		return handled(permErr)
	}

	// An org or system admin reading someone else's personal server gets the
	// same reduced view as the offboarding list: no URL, auth type, header
	// name or credential flags.
	if s.IsPersonal() && !isMCPServerOwner(s, ki) {
		return c.JSON(personalSummaryOf(s))
	}

	return h.sendMCPServer(c, fiber.StatusOK, s)
}

// UpdateMCPServer handles PATCH /api/v1/mcp-servers/:server_id.
// Only non-nil fields in the request body are applied; omitted fields are unchanged.
// The scope permission is checked after fetching the server.
//
// @Summary      Update an MCP server
// @Description  Partially updates an MCP server. Access is scope-checked against the caller's role. Team keys and team service accounts may change only name, code_mode_enabled and protocol_version of their team's servers: a request that sets alias, url, auth_type, auth_header, auth_token, oauth_token_url, oauth_client_id, oauth_client_secret, oauth_scopes or oauth_client_registration is refused with 403. A field sent as null counts as not sent, and unknown fields are ignored.
// @Tags         mcp-servers
// @Accept       json
// @Produce      json
// @Param        server_id  path      string                  true  "MCP server ID"
// @Param        body       body      updateMCPServerRequest  true  "Fields to update"
// @Success      200        {object}  mcpServerResponse
// @Failure      400        {object}  swaggerErrorResponse
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      409        {object}  swaggerErrorResponse
// @Failure      500        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id} [patch]
func (h *Handler) UpdateMCPServer(c fiber.Ctx) error {
	ctx := c.Context()
	id := c.Params("server_id")

	existing, err := h.DB.GetMCPServer(ctx, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "update mcp server: get server", slog.String("id", id), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get MCP server")
	}

	ki := auth.KeyInfoFromCtx(c)
	if permErr := h.checkMCPServerScopePermission(c, existing, ki); permErr != nil {
		return handled(permErr)
	}
	audit.SetOrg(c, strPtrValue(existing.OrgID))

	if existing.IsPersonal() {
		// Keep the URL and other personal configuration out of the audit log.
		audit.MarkPersonal(c, existing.ID)
	}

	var req updateMCPServerRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	// Before any validation, so that a refused request resolves no host name.
	if teamMachineKey(ki) {
		if field := req.connectionField(); field != "" {
			return apierror.Forbidden(c, teamMachineKeyFieldDenial+field)
		}
		if req.Alias != nil {
			return apierror.Forbidden(c, teamMachineKeyAliasDenial)
		}
	}

	if req.URL != nil {
		if err := validateMCPServerURL(c.Context(), h.hostResolver(), *req.URL, h.mcpSSRFPolicy()); err != nil {
			return apierror.BadRequest(c, err.Error())
		}
	}
	if req.Alias != nil {
		if msg := validateMCPAlias(*req.Alias); msg != "" {
			return apierror.BadRequest(c, msg)
		}
	}
	if req.AuthType != nil && !validMCPAuthTypes[*req.AuthType] {
		return apierror.BadRequest(c, "auth_type must be one of: none, bearer, header, oauth, oauth_user")
	}
	if existing.OwnerUserID != nil {
		if req.AuthType != nil && !personalMCPAuthTypes[*req.AuthType] {
			return apierror.BadRequest(c, "auth_type must be one of: none, bearer, header, oauth_user")
		}
		if req.OAuthTokenURL != nil {
			return apierror.BadRequest(c, "oauth_token_url is not accepted for personal MCP servers")
		}
		personalEffective := existing.AuthType
		if req.AuthType != nil {
			personalEffective = *req.AuthType
		}
		if personalEffective != mcp.AuthTypeOAuthUser && (req.OAuthClientID != nil || req.OAuthClientSecret != nil || req.OAuthScopes != nil) {
			return apierror.BadRequest(c, "oauth fields are only accepted for auth_type oauth_user on personal MCP servers")
		}
	}
	if req.AuthHeader != nil && blockedHeaders[strings.ToLower(*req.AuthHeader)] {
		return apierror.Send(c, fiber.StatusBadRequest, "invalid_auth_header",
			"auth_header cannot override structural HTTP headers")
	}
	if req.AuthHeader != nil && isReservedMCPHeader(*req.AuthHeader) {
		return apierror.Send(c, fiber.StatusBadRequest, "invalid_auth_header",
			"auth_header cannot override MCP protocol headers")
	}
	if req.ProtocolVersion != nil {
		if !mcp.ValidOrAuto(*req.ProtocolVersion) {
			return apierror.BadRequest(c, invalidMCPProtocolVersionMsg())
		}
		if *req.ProtocolVersion == "" {
			normalized := "auto"
			req.ProtocolVersion = &normalized
		}
	}
	// Validate OAuth fields using the effective auth type — which may come from
	// the request or the existing server record when auth_type is not being changed.
	effectiveAuthType := existing.AuthType
	if req.AuthType != nil {
		effectiveAuthType = *req.AuthType
	}
	// Credentials are written bound to exactly the destination submitted with
	// them, so a credential update must carry that destination, and it must fit
	// the effective auth type.
	if req.AuthToken != nil {
		if effectiveAuthType != "bearer" && effectiveAuthType != "header" {
			return apierror.BadRequest(c, "auth_token is only accepted for auth_type bearer or header")
		}
		if req.URL == nil {
			return apierror.BadRequest(c, "include url (and oauth_token_url) with new credentials")
		}
	}
	if req.OAuthClientSecret != nil {
		switch effectiveAuthType {
		case "oauth":
			if req.URL == nil || req.OAuthTokenURL == nil {
				return apierror.BadRequest(c, "include url (and oauth_token_url) with new credentials")
			}
		case mcp.AuthTypeOAuthUser:
			if req.URL == nil {
				return apierror.BadRequest(c, "include url with new credentials")
			}
		default:
			return apierror.BadRequest(c, "oauth_client_secret is only accepted for auth_type oauth or oauth_user")
		}
	}
	if effectiveAuthType == mcp.AuthTypeOAuthUser && req.OAuthClientID != nil && *req.OAuthClientID == "" {
		return apierror.BadRequest(c, "oauth_client_id must not be empty; to go back to automatic client identification run discovery with reset_client")
	}
	if req.OAuthClientRegistration != nil {
		if !validClientRegistration(*req.OAuthClientRegistration) {
			return apierror.BadRequest(c, clientRegistrationError)
		}
		if effectiveAuthType != mcp.AuthTypeOAuthUser {
			return apierror.BadRequest(c, "oauth_client_registration is only accepted for auth_type oauth_user")
		}
	}
	if effectiveAuthType == mcp.AuthTypeOAuthUser && req.OAuthTokenURL != nil {
		return apierror.BadRequest(c, "oauth_token_url is discovered for auth_type oauth_user and not accepted")
	}
	if effectiveAuthType == "oauth" {
		// Require fields when switching TO oauth from a non-oauth auth type.
		if req.AuthType != nil && existing.AuthType != "oauth" {
			if req.OAuthClientID == nil || *req.OAuthClientID == "" {
				return apierror.BadRequest(c, "oauth_client_id is required when switching to oauth")
			}
			if req.OAuthClientSecret == nil || *req.OAuthClientSecret == "" {
				return apierror.BadRequest(c, "oauth_client_secret is required when switching to oauth")
			}
		}
		// Validate the effective token_url (submitted or stored) whenever the
		// auth type or the token_url is being changed.
		if req.AuthType != nil || req.OAuthTokenURL != nil {
			tokenURL := existing.OAuthTokenURL
			if req.OAuthTokenURL != nil {
				tokenURL = *req.OAuthTokenURL
			}
			if tokenURL != "" {
				if !strings.HasPrefix(tokenURL, "https://") {
					return apierror.BadRequest(c, "oauth_token_url must use HTTPS")
				}
				if err := validateMCPServerURL(c.Context(), h.hostResolver(), tokenURL, h.mcpSSRFPolicy()); err != nil {
					return apierror.BadRequest(c, "oauth_token_url: "+err.Error())
				}
			}
		}
	}

	params := db.UpdateMCPServerParams{
		Name:            req.Name,
		Alias:           req.Alias,
		URL:             req.URL,
		AuthType:        req.AuthType,
		AuthHeader:      req.AuthHeader,
		CodeModeEnabled: req.CodeModeEnabled,
		OAuthTokenURL:   req.OAuthTokenURL,
		OAuthClientID:   req.OAuthClientID,
		ProtocolVersion: req.ProtocolVersion,
		OAuthScopes:     req.OAuthScopes,
		// Credentials written without moving the destination apply only while
		// the row still has the destination validated above.
		ExpectedURL:           &existing.URL,
		ExpectedOAuthTokenURL: &existing.OAuthTokenURL,
		ExpectedAuthType:      &existing.AuthType,
	}

	if req.OAuthScopes != nil {
		// Scopes the request sets are configured, not discovered.
		configured := false
		params.OAuthScopesFromDiscovery = &configured
	}

	// Per-user OAuth: switching a server to it, or moving it to another URL,
	// discovers the authorization server again; an administrator supplied
	// client id makes the client mode manual. Switching away clears the
	// discovered configuration; the update removes the users' tokens.
	var prepared *oauthPrepared
	undoDCR := func() {}
	switch {
	case effectiveAuthType == mcp.AuthTypeOAuthUser && (req.AuthType != nil && existing.AuthType != mcp.AuthTypeOAuthUser || req.URL != nil && *req.URL != existing.URL ||
		req.OAuthClientID != nil && *req.OAuthClientID != "" ||
		req.OAuthClientRegistration != nil && effectiveRegistration(*req.OAuthClientRegistration) != effectiveRegistration(existing.OAuthClientRegistration)):
		serverURL := existing.URL
		if req.URL != nil {
			serverURL = *req.URL
		}
		manualID := ""
		switch {
		case req.OAuthClientID != nil:
			manualID = *req.OAuthClientID
		case existing.OAuthClientMode == userauth.ClientModeManual:
			manualID = existing.OAuthClientID
		}
		var prepErr error
		registration := existing.OAuthClientRegistration
		if req.OAuthClientRegistration != nil {
			registration = *req.OAuthClientRegistration
		}
		prepared, prepErr = h.prepareOAuthUser(c, serverURL, manualID, registration, existing.IsPersonal())
		if prepErr != nil {
			return handled(prepErr)
		}
		// Scopes the administrator configured are never replaced by the
		// metadata's; those apply only when none are configured.
		// Scopes an administrator configured are never replaced by the
		// metadata's. Scopes that came from the metadata of the old provider are
		// replaced by the new provider's, and apply when none are configured.
		prepared.applyUpdate(&params, h.OAuthUser, req.OAuthScopes != nil || existing.OAuthScopes != "" && !existing.OAuthScopesFromDiscovery)
		if prepared.mode == userauth.ClientModeManual && req.OAuthClientID == nil {
			params.OAuthClientID = &manualID
		}
		// Register before the update: a failed registration must not commit a
		// half-configured server.
		var regErr error
		undoDCR, regErr = h.installDCR(ctx, existing, prepared, &params)
		if regErr != nil {
			h.Log.ErrorContext(ctx, "update mcp server: register oauth client", slog.String("id", id), slog.String("error", regErr.Error()))
			return apierror.Send(c, fiber.StatusBadGateway, "oauth_registration_failed",
				"client registration with the authorization server failed")
		}
		prepared.dropStaleSecret(&params, existing)
		// The rediscovery applies only to the server it started from: one that
		// a concurrent discovery or update reconfigured meanwhile is left as it
		// is and the caller retries.
		params.Require = &db.UpdateRequirement{OAuthGeneration: existing.OAuthGeneration, AuthType: existing.AuthType, URL: existing.URL}
	case existing.AuthType == mcp.AuthTypeOAuthUser && effectiveAuthType != mcp.AuthTypeOAuthUser:
		empty := ""
		params.OAuthClientMode = &empty
		params.OAuthIssuer = &empty
		params.OAuthAuthorizationEndpoint = &empty
		params.OAuthResource = &empty
		params.OAuthRevocationEndpoint = &empty
	}

	// Encrypt the auth token using the immutable server ID as AAD.
	if req.AuthToken != nil {
		enc, encErr := crypto.EncryptString(*req.AuthToken, h.EncryptionKey, mcpServerAAD(id))
		if encErr != nil {
			h.Log.ErrorContext(ctx, "update mcp server: encrypt auth token", slog.String("id", id), slog.String("error", encErr.Error()))
			return apierror.InternalError(c, "failed to encrypt auth token")
		}
		params.AuthTokenEnc = &enc
	}
	// Encrypt the OAuth client secret using the immutable server ID as AAD.
	if req.OAuthClientSecret != nil {
		enc, encErr := crypto.EncryptString(*req.OAuthClientSecret, h.EncryptionKey, mcpServerAAD(id))
		if encErr != nil {
			h.Log.ErrorContext(ctx, "update mcp server: encrypt oauth client secret", slog.String("id", id), slog.String("error", encErr.Error()))
			return apierror.InternalError(c, "failed to encrypt oauth client secret")
		}
		params.OAuthClientSecretEnc = &enc
	}

	s, err := h.DB.UpdateMCPServer(ctx, id, params)
	if err != nil {
		undoDCR()
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		if errors.Is(err, db.ErrDestinationChanged) {
			return apierror.Conflict(c, "server destination changed, retry")
		}
		if errors.Is(err, db.ErrServerChanged) {
			return apierror.Send(c, fiber.StatusConflict, "server_changed", "the server was changed while discovery was running; nothing was stored, run discovery again")
		}
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "an MCP server with this alias already exists")
		}
		h.Log.ErrorContext(ctx, "update mcp server", slog.String("id", id), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update MCP server")
	}

	if h.UserTools != nil && existing.AuthType == mcp.AuthTypeOAuthUser && mcpAuthOrTransportFieldsChanged(existing, s) {
		h.UserTools.InvalidateServer(s.ID)
	}

	// An auth- or transport-relevant change invalidates this server's cached
	// tool listing, not only its transport (docs/mcp-v2.md Fund 9). Order
	// matters here (docs/mcp-v2.md review round, Fund 2 / Window A):
	// h.refreshMCPCaches MUST run first, so MCPTransportCache.LoadAll has
	// already rebuilt this server's *mcp.HTTPTransport under the NEW
	// credential before the tool cache is invalidated. Invalidating first
	// would leave a window in which a concurrent tool-cache miss can still
	// grab the OLD transport, start its fetch AFTER this generation bump, and
	// therefore isn't discarded by RefreshServer's generation check — it
	// would publish a listing (and any x-mcp-header bindings mirrored from
	// it) fetched with the credential that update just replaced. Refreshing
	// transports first closes that window: any fetch that starts after this
	// point, whenever it started relative to the invalidation below, uses the
	// new transport. The tool cache is a SEPARATE cache, keyed by server ID
	// alone, and was never invalidated by a plain UpdateMCPServer call before
	// this fix (see mcpAuthOrTransportFieldsChanged and
	// MCPTransportCache.LoadAll's own doc for why this exact field set).
	// InvalidateWithStore is the same mechanism DeleteMCPServer and
	// setMCPServerActive(false) already use for the identical "this server's
	// cached listing is no longer trustworthy" situation — reused here rather
	// than duplicated.
	h.refreshMCPCaches(ctx)

	if h.ToolCache != nil && mcpAuthOrTransportFieldsChanged(existing, s) {
		h.ToolCache.InvalidateWithStore(ctx, s.ID)
	}

	// A rename, scope change, or CodeModeEnabled flip can change both who
	// could see this server BEFORE the mutation and who can see it AFTER —
	// those are not necessarily the same set (item 1: a rename or a
	// CodeModeEnabled false->true flip both change what a subscriber already
	// in scope sees rendered without removing them from scope, while an
	// OrgID/TeamID change can add or remove subscribers outright). before
	// (existing, fetched above) and h.ToolCache.SetOnChange's own
	// ServerID-scoped trigger are NOT redundant with each other here: that
	// trigger only fires when the CACHED TOOL LISTING itself differs
	// (toolsListingChanged), which an alias/scope/CodeModeEnabled-only change
	// never touches — so this call is what actually reaches both sides for
	// exactly this class of mutation. See NotifyMCPServerScopeChange's own
	// doc.
	if h.NotifyMCPServerScopeChange != nil && mcpVisibilityScopeChanged(existing, s) {
		before := mcpServerScopeSnapshot(existing)
		h.NotifyMCPServerScopeChange(&before, s.ID)
	}

	return h.sendMCPServer(c, fiber.StatusOK, s)
}

// mcpAuthOrTransportFieldsChanged reports whether any field that affects how
// VoidLLM authenticates to or reaches an MCP server differs between before
// and after — the same field set MCPTransportCache.LoadAll compares to
// decide whether to rebuild a server's *mcp.HTTPTransport (see its own doc),
// checked here a second time so UpdateMCPServer can invalidate that server's
// cached tool listing (h.ToolCache) in lockstep with the transport rebuild
// (docs/mcp-v2.md Fund 8/Fund 9). Name, Alias, and CodeModeEnabled
// deliberately do NOT participate: none of them changes what credential is
// sent or where it is sent to, so none of them makes a previously fetched
// tool listing stale.
func mcpAuthOrTransportFieldsChanged(before, after *db.MCPServer) bool {
	return before.URL != after.URL ||
		before.AuthType != after.AuthType ||
		before.AuthHeader != after.AuthHeader ||
		strPtrValue(before.AuthTokenEnc) != strPtrValue(after.AuthTokenEnc) ||
		strPtrValue(before.OAuthClientSecretEnc) != strPtrValue(after.OAuthClientSecretEnc) ||
		before.OAuthTokenURL != after.OAuthTokenURL ||
		before.OAuthClientID != after.OAuthClientID ||
		before.OAuthScopes != after.OAuthScopes ||
		before.ProtocolVersion != after.ProtocolVersion
}

// mcpVisibilityScopeChanged reports whether an UpdateMCPServer mutation
// changed any field that affects what a caller sees rendered on a Code Mode
// subscriptions/listen stream: Alias, OrgID, TeamID, or CodeModeEnabled.
// Alias participates because it is rendered directly into the Code Mode
// TypeScript type declarations (GenerateToolTypeDefs) and every tool
// invocation surface — a rename changes what tools/list itself renders for a
// caller who could already see this server, even though it does not change
// WHO can see it (unlike mcpAuthOrTransportFieldsChanged, which excludes
// Alias for the DIFFERENT reason that it never changes the credential or
// transport a cached tool listing was fetched under).
func mcpVisibilityScopeChanged(before, after *db.MCPServer) bool {
	return before.Alias != after.Alias ||
		strPtrValue(before.OrgID) != strPtrValue(after.OrgID) ||
		strPtrValue(before.TeamID) != strPtrValue(after.TeamID) ||
		before.CodeModeEnabled != after.CodeModeEnabled
}

// mcpServerScopeSnapshot captures sv's own ID, Alias, scope, Source,
// CodeModeEnabled, and IsActive into an mcp.NotifiedServerScope — see that
// type's own doc for why callers take this snapshot BEFORE a mutation that
// may remove or change the server's visibility (deletion, deactivation, or a
// scope-affecting update) runs, rather than resolving the server's scope
// again afterward.
func mcpServerScopeSnapshot(sv *db.MCPServer) mcp.NotifiedServerScope {
	return mcp.NotifiedServerScope{
		ID:              sv.ID,
		Alias:           sv.Alias,
		OrgID:           sv.OrgID,
		TeamID:          sv.TeamID,
		OwnerUserID:     sv.OwnerUserID,
		Source:          sv.Source,
		CodeModeEnabled: sv.CodeModeEnabled,
		Active:          sv.IsActive,
	}
}

// strPtrValue dereferences p, or returns "" for a nil pointer — the same
// nil-to-empty-string normalization internal/proxy/mcp_transport_cache.go's
// LoadAll applies to AuthTokenEnc/OAuthClientSecretEnc before comparing them,
// reused here so both change-detection sites treat "nil" and "pointer to an
// empty string" identically rather than as a spurious difference.
func strPtrValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// DeleteMCPServer handles DELETE /api/v1/mcp-servers/:server_id.
// The deletion is a soft-delete; the record is retained with deleted_at set.
// The scope permission is checked after fetching the server.
//
// @Summary      Delete an MCP server
// @Description  Soft-deletes an MCP server. Access is scope-checked against the caller's role. Team keys and team service accounts are refused with 403.
// @Tags         mcp-servers
// @Param        server_id  path  string  true  "MCP server ID"
// @Success      204
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      403  {object}  swaggerErrorResponse
// @Failure      404  {object}  swaggerErrorResponse
// @Failure      500  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id} [delete]
func (h *Handler) DeleteMCPServer(c fiber.Ctx) error {
	ctx := c.Context()
	id := c.Params("server_id")

	existing, err := h.DB.GetMCPServer(ctx, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "delete mcp server: get server", slog.String("id", id), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get MCP server")
	}

	ki := auth.KeyInfoFromCtx(c)
	if permErr := h.checkMCPServerDeletePermission(c, existing, ki); permErr != nil {
		return handled(permErr)
	}
	audit.SetOrg(c, strPtrValue(existing.OrgID))
	if existing.IsPersonal() {
		audit.MarkPersonal(c, existing.ID)
	}
	if teamMachineKey(ki) {
		return apierror.Forbidden(c, teamMachineKeyLifecycleDenial)
	}

	if err := h.DB.DeleteMCPServer(ctx, id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "delete mcp server", slog.String("id", id), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to delete MCP server")
	}

	h.afterMCPServersDeleted(ctx, *existing)

	return c.SendStatus(fiber.StatusNoContent)
}

// afterMCPServersDeleted brings the in-memory state in line after servers were
// deleted. deleted holds the servers as they were before the delete.
func (h *Handler) afterMCPServersDeleted(ctx context.Context, deleted ...db.MCPServer) {
	// Refresh the transport cache before invalidating the tool cache — see
	// UpdateMCPServer's identical ordering comment (docs/mcp-v2.md review
	// round, Fund 2 / Window A) for why the reverse order leaves a window in
	// which a concurrent fetch can still grab the transport this server just
	// lost and publish a listing fetched under it after the invalidation.
	h.refreshMCPCaches(ctx)

	for i := range deleted {
		if h.ToolCache != nil {
			h.ToolCache.InvalidateWithStore(ctx, deleted[i].ID)
		}
		if h.UserTools != nil {
			h.UserTools.InvalidateServer(deleted[i].ID)
		}

		// The scope is that of the server BEFORE the delete, see
		// NotifyMCPServerScopeChange's own doc for why this snapshot, not a
		// live cache lookup, is what a deleted server needs. The live-ServerID
		// half is deliberately omitted (empty serverID): a deleted server can
		// never again be visible to anyone after refreshMCPCaches above, so
		// there is no "after" set to notify.
		if h.NotifyMCPServerScopeChange != nil {
			before := mcpServerScopeSnapshot(&deleted[i])
			h.NotifyMCPServerScopeChange(&before, "")
		}
	}
}

// auditServersDeleted writes one audit entry for every MCP server removed
// together with something else, with the actor and request id of the request
// that removed it. reason names what was removed ("removed_with_team" and so
// on) and reasonID is its id. Entries carry ids only. It does nothing while
// audit logging is off.
func (h *Handler) auditServersDeleted(c fiber.Ctx, reason, reasonID string, servers []db.MCPServer) {
	if h.AuditLogger == nil {
		return
	}
	actorID, actorType, actorKeyID := audit.Actor(auth.KeyInfoFromCtx(c))
	for i := range servers {
		h.AuditLogger.Log(audit.Event{
			Timestamp:    time.Now().UTC(),
			OrgID:        strPtrValue(servers[i].OrgID),
			ActorID:      actorID,
			ActorType:    actorType,
			ActorKeyID:   actorKeyID,
			Action:       "delete",
			ResourceType: "mcp_server",
			ResourceID:   servers[i].ID,
			Description:  marshalDescription(map[string]string{reason: reasonID}),
			IPAddress:    audit.ClientIP(c),
			StatusCode:   fiber.StatusNoContent,
			RequestID:    apierror.RequestIDFromCtx(c),
		})
	}
}

// ActivateMCPServer handles PATCH /api/v1/mcp-servers/:server_id/activate.
// It sets is_active = true on the server. Access is scope-checked.
//
// @Summary      Activate an MCP server
// @Description  Marks the MCP server as active. Access is scope-checked against the caller's role. Team keys and team service accounts are refused with 403.
// @Tags         mcp-servers
// @Produce      json
// @Param        server_id  path      string  true  "MCP server ID"
// @Success      200        {object}  mcpServerResponse
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      500        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/activate [patch]
func (h *Handler) ActivateMCPServer(c fiber.Ctx) error {
	return h.setMCPServerActive(c, true)
}

// DeactivateMCPServer handles PATCH /api/v1/mcp-servers/:server_id/deactivate.
// It sets is_active = false on the server. Access is scope-checked.
//
// @Summary      Deactivate an MCP server
// @Description  Marks the MCP server as inactive. Access is scope-checked against the caller's role. Team keys and team service accounts are refused with 403.
// @Tags         mcp-servers
// @Produce      json
// @Param        server_id  path      string  true  "MCP server ID"
// @Success      200        {object}  mcpServerResponse
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      500        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/deactivate [patch]
func (h *Handler) DeactivateMCPServer(c fiber.Ctx) error {
	return h.setMCPServerActive(c, false)
}

// setMCPServerActive is the shared implementation for ActivateMCPServer and
// DeactivateMCPServer. It fetches the server, checks scope permissions, and
// writes the updated is_active value. It writes its own error responses and
// returns the result of apierror calls directly, so it must only ever be used
// as a tail return (`return h.setMCPServerActive(...)`) of a route handler,
// never as a check whose error a caller inspects.
func (h *Handler) setMCPServerActive(c fiber.Ctx, active bool) error {
	ctx := c.Context()
	serverID := c.Params("server_id")

	server, err := h.DB.GetMCPServer(ctx, serverID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "set mcp server active: get server",
			slog.String("id", serverID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get MCP server")
	}

	ki := auth.KeyInfoFromCtx(c)
	if permErr := h.checkMCPServerScopePermission(c, server, ki); permErr != nil {
		return handled(permErr)
	}
	audit.SetOrg(c, strPtrValue(server.OrgID))
	if server.IsPersonal() {
		audit.MarkPersonal(c, server.ID)
	}
	if teamMachineKey(ki) {
		return apierror.Forbidden(c, teamMachineKeyLifecycleDenial)
	}

	updated, err := h.DB.UpdateMCPServer(ctx, serverID, db.UpdateMCPServerParams{IsActive: &active})
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "set mcp server active: update",
			slog.String("id", serverID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update MCP server")
	}

	// Refresh the transport cache before touching the tool cache — see
	// UpdateMCPServer's identical ordering comment (docs/mcp-v2.md review
	// round, Fund 2 / Window A). This matters most for the deactivate branch
	// below: without this ordering, a concurrent fetch could still grab the
	// transport MCPTransportCache.LoadAll is about to drop and publish a
	// listing for a server that is no longer active. The activate branch's
	// RefreshServer call runs in its own goroutine and already only starts
	// after this line, so it always sees the just-reloaded transport too.
	h.refreshMCPCaches(ctx)

	if h.ToolCache != nil {
		if active {
			serverID := updated.ID
			go func() {
				rCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				h.ToolCache.RefreshServer(rCtx, serverID) //nolint:errcheck
			}()
		} else {
			h.ToolCache.InvalidateWithStore(ctx, updated.ID)
		}
	}
	if h.UserTools != nil && !active {
		h.UserTools.InvalidateServer(updated.ID)
	}

	// Both directions are checked explicitly (item 1) rather than relying on
	// h.ToolCache.SetOnChange's own ServerID-scoped trigger to eventually
	// cover activation: that trigger only fires once the RefreshServer
	// goroutine above actually completes AND finds a tool listing that
	// differs from what was cached before (toolsListingChanged) — neither is
	// guaranteed (the fetch can fail, or the listing can come back byte-for-
	// byte identical to what was cached before deactivation), so a
	// subscriber gaining visibility here would otherwise not always be told
	// promptly, or at all.
	//
	// Deactivation always removes this server from every subscriber's
	// visible set (a deactivated server never appears in
	// proxy.MCPServerCache — see refreshMCPCaches, which already ran above),
	// so only the "before" half applies: server (fetched before this method's
	// own UpdateMCPServer call ran) is the pre-deactivation snapshot
	// NotifyMCPServerScopeChange needs — see its own doc. Activation is the
	// mirror image: there is no "before" (nobody could see an inactive
	// server), so only the live serverID half applies.
	if h.NotifyMCPServerScopeChange != nil {
		if active {
			h.NotifyMCPServerScopeChange(nil, updated.ID)
		} else {
			before := mcpServerScopeSnapshot(server)
			h.NotifyMCPServerScopeChange(&before, "")
		}
	}

	return h.sendMCPServer(c, fiber.StatusOK, updated)
}

// addMCPBlocklistRequest is the JSON body accepted by AddMCPServerBlocklist.
type addMCPBlocklistRequest struct {
	ToolName string `json:"tool_name"`
	Reason   string `json:"reason"`
}

// mcpRefreshToolsResponse is the JSON body returned by HandleRefreshMCPServerTools.
type mcpRefreshToolsResponse struct {
	ToolCount int `json:"tool_count"`
}

// ListMCPServerBlocklist handles GET /api/v1/mcp-servers/:server_id/blocklist.
// It returns all blocklist entries for the given MCP server.
// Read permission is checked against the caller's scope.
//
// @Summary      List tool blocklist for an MCP server
// @Description  Returns all tool blocklist entries for the given MCP server. Access is scope-checked against the caller's role.
// @Tags         mcp-servers
// @Produce      json
// @Param        server_id  path      string  true  "MCP server ID"
// @Success      200        {array}   db.ToolBlocklistEntry
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      500        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/blocklist [get]
func (h *Handler) ListMCPServerBlocklist(c fiber.Ctx) error {
	ctx := c.Context()
	serverID := c.Params("server_id")

	server, err := h.DB.GetMCPServer(ctx, serverID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "list mcp blocklist: get server",
			slog.String("id", serverID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get MCP server")
	}

	ki := auth.KeyInfoFromCtx(c)
	if permErr := h.checkMCPServerReadPermission(c, server, ki); permErr != nil {
		return handled(permErr)
	}

	entries, err := h.DB.ListToolBlocklist(ctx, serverID)
	if err != nil {
		h.Log.ErrorContext(ctx, "list mcp blocklist",
			slog.String("server_id", serverID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list tool blocklist")
	}

	return c.JSON(entries)
}

// AddMCPServerBlocklist handles POST /api/v1/mcp-servers/:server_id/blocklist.
// It adds a tool to the blocklist for the given MCP server.
// Write permission is scope-checked.
//
// @Summary      Add a tool to the MCP server blocklist
// @Description  Adds a tool to the blocklist for the given MCP server. Access is scope-checked against the caller's role.
// @Tags         mcp-servers
// @Accept       json
// @Produce      json
// @Param        server_id  path      string                  true  "MCP server ID"
// @Param        body       body      addMCPBlocklistRequest  true  "Tool to block"
// @Success      201        {object}  db.ToolBlocklistEntry
// @Failure      400        {object}  swaggerErrorResponse
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      409        {object}  swaggerErrorResponse
// @Failure      500        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/blocklist [post]
func (h *Handler) AddMCPServerBlocklist(c fiber.Ctx) error {
	ctx := c.Context()
	serverID := c.Params("server_id")

	server, err := h.DB.GetMCPServer(ctx, serverID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "add mcp blocklist: get server",
			slog.String("id", serverID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get MCP server")
	}

	ki := auth.KeyInfoFromCtx(c)
	if permErr := h.checkMCPServerScopePermission(c, server, ki); permErr != nil {
		return handled(permErr)
	}

	var req addMCPBlocklistRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	if req.ToolName == "" {
		return apierror.BadRequest(c, "tool_name is required")
	}
	if len(req.ToolName) > 256 {
		return apierror.BadRequest(c, "tool_name must be 256 characters or fewer")
	}

	createdBy := ""
	if ki != nil {
		createdBy = ki.UserID
	}

	entry, err := h.DB.CreateToolBlocklistEntry(ctx, serverID, req.ToolName, req.Reason, createdBy)
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "tool is already on the blocklist for this server")
		}
		h.Log.ErrorContext(ctx, "add mcp blocklist",
			slog.String("server_id", serverID),
			slog.String("tool_name", req.ToolName),
			slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to add tool to blocklist")
	}

	if h.AfterMCPBlocklistChange != nil {
		h.AfterMCPBlocklistChange(serverID)
	}

	return c.Status(fiber.StatusCreated).JSON(entry)
}

// RemoveMCPServerBlocklist handles DELETE /api/v1/mcp-servers/:server_id/blocklist.
// The tool name is passed as the ?tool_name query parameter to avoid path-routing
// issues with tool names that contain slashes or other special characters.
// Write permission is scope-checked.
//
// @Summary      Remove a tool from the MCP server blocklist
// @Description  Removes a tool from the blocklist for the given MCP server. Access is scope-checked against the caller's role. Team keys and team service accounts are refused with 403.
// @Tags         mcp-servers
// @Param        server_id  path   string  true  "MCP server ID"
// @Param        tool_name  query  string  true  "Tool name to remove from blocklist"
// @Success      204
// @Failure      400  {object}  swaggerErrorResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      403  {object}  swaggerErrorResponse
// @Failure      404  {object}  swaggerErrorResponse
// @Failure      500  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/blocklist [delete]
func (h *Handler) RemoveMCPServerBlocklist(c fiber.Ctx) error {
	ctx := c.Context()
	serverID := c.Params("server_id")
	toolName := c.Query("tool_name")
	if toolName == "" {
		return apierror.BadRequest(c, "tool_name query parameter is required")
	}

	server, err := h.DB.GetMCPServer(ctx, serverID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "remove mcp blocklist: get server",
			slog.String("id", serverID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get MCP server")
	}

	ki := auth.KeyInfoFromCtx(c)
	if permErr := h.checkMCPServerScopePermission(c, server, ki); permErr != nil {
		return handled(permErr)
	}
	if teamMachineKey(ki) {
		return apierror.Forbidden(c, teamMachineKeyUnblockDenial)
	}

	if err := h.DB.DeleteToolBlocklistEntry(ctx, serverID, toolName); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "blocklist entry not found")
		}
		h.Log.ErrorContext(ctx, "remove mcp blocklist",
			slog.String("server_id", serverID),
			slog.String("tool_name", toolName),
			slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to remove tool from blocklist")
	}

	if h.AfterMCPBlocklistChange != nil {
		h.AfterMCPBlocklistChange(serverID)
	}

	return c.SendStatus(fiber.StatusNoContent)
}

// HandleRefreshMCPServerTools handles POST /api/v1/mcp-servers/:server_id/refresh-tools.
// It forces a re-fetch of the tool list for the server from the upstream MCP
// endpoint and returns the number of tools now cached. Requires Code Mode to be
// enabled (h.ToolCache non-nil). Read permission is scope-checked.
//
// @Summary      Refresh cached tools for an MCP server
// @Description  Forces a re-fetch of the tool list from the upstream MCP server and returns the updated tool count. Requires Code Mode to be enabled.
// @Tags         mcp-servers
// @Produce      json
// @Param        server_id  path      string  true  "MCP server ID"
// @Success      200        {object}  mcpRefreshToolsResponse
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      500        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/refresh-tools [post]
func (h *Handler) HandleRefreshMCPServerTools(c fiber.Ctx) error {
	ctx := c.Context()
	serverID := c.Params("server_id")

	server, err := h.DB.GetMCPServer(ctx, serverID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "refresh mcp server tools: get server",
			slog.String("id", serverID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get MCP server")
	}

	ki := auth.KeyInfoFromCtx(c)
	if permErr := h.checkMCPServerReadPermission(c, server, ki); permErr != nil {
		return handled(permErr)
	}

	if h.isInProcessBuiltin(server) {
		tools := h.BuiltinTools()
		if h.ToolCache != nil {
			// Keep Code Mode discovery in sync with the in-process tools.
			h.ToolCache.SetTools(server.ID, tools)
		}
		return c.JSON(mcpRefreshToolsResponse{ToolCount: len(tools)})
	}

	if server.AuthType == mcp.AuthTypeOAuthUser {
		return handled(h.refreshUserTools(c, server, ki))
	}

	if h.ToolCache == nil {
		return apierror.Send(c, fiber.StatusServiceUnavailable, "code_mode_disabled",
			"Code Mode is not enabled on this instance")
	}

	const refreshCooldown = 60 * time.Second
	if age := h.ToolCache.FreshFor(server.ID); age >= 0 && age < refreshCooldown {
		return c.Status(fiber.StatusTooManyRequests).JSON(fiber.Map{
			"error":               "tool cache was refreshed recently, try again later",
			"retry_after_seconds": int((refreshCooldown - age).Seconds()),
		})
	}

	if err := h.ToolCache.RefreshServer(ctx, server.ID); err != nil {
		h.Log.ErrorContext(ctx, "refresh mcp server tools",
			slog.String("server_id", serverID),
			slog.String("alias", server.Alias),
			slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to refresh tools from upstream MCP server")
	}

	return c.JSON(mcpRefreshToolsResponse{
		ToolCount: h.ToolCache.ToolCount(server.ID),
	})
}

// cachedMCPServerTools returns the tools already cached for server without
// contacting it or its authorization server: from the caller's own listing for
// a server with per-user OAuth, otherwise from the shared cache. It returns
// nil when nothing is cached.
func (h *Handler) cachedMCPServerTools(server *db.MCPServer, ki *auth.KeyInfo) []mcp.Tool {
	if server.AuthType == mcp.AuthTypeOAuthUser {
		if h.UserTools == nil || ki == nil || ki.UserID == "" {
			return nil
		}
		tools, _ := h.UserTools.Snapshot(server.ID, ki.UserID)
		return tools
	}
	if h.ToolCache == nil {
		return nil
	}
	return h.ToolCache.Snapshot(server.ID)
}

// mcpToolResponse is the JSON representation of a single cached MCP tool
// returned by HandleListMCPServerTools. Blocked indicates that the tool is
// present on the server's blocklist and will not be executed by Code Mode.
type mcpToolResponse struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Blocked     bool   `json:"blocked"`
}

// HandleListMCPServerTools handles GET /api/v1/mcp-servers/:server_id/tools.
// It returns the cached tool schemas for the server, annotated with each
// tool's blocked status. If the cache is empty for an active server a fetch is
// triggered first; for an inactive one nothing is ever fetched (see
// cachedMCPServerTools). An active external server with a shared tool list
// requires Code Mode to be enabled (h.ToolCache non-nil).
// Read permission is that of GetMCPServer, except that another user's personal
// server is never open. For a global server, callers below system admin also
// need an access grant (see checkMCPServerToolsGrant).
//
// @Summary      List cached tools for an MCP server
// @Description  Returns cached tool schemas with blocked status. Triggers an upstream fetch if the cache of an active server is empty; for an inactive server only already cached tools are returned, possibly none. A global server is listed only to callers who may use it (org, team and key access grants; system admins and the built-in server need none). Team servers are open to the members of the team (inactive ones to its team admin and org admins). Otherwise access is scope-checked against the caller's role.
// @Tags         mcp-servers
// @Produce      json
// @Param        server_id  path      string  true  "MCP server ID"
// @Success      200        {array}   mcpToolResponse
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      502        {object}  swaggerErrorResponse
// @Failure      503        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/tools [get]
func (h *Handler) HandleListMCPServerTools(c fiber.Ctx) error {
	ctx := c.Context()
	serverID := c.Params("server_id")

	server, err := h.DB.GetMCPServer(ctx, serverID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "list mcp server tools: get server",
			slog.String("id", serverID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get MCP server")
	}

	ki := auth.KeyInfoFromCtx(c)
	if permErr := h.checkMCPServerDetailPermission(c, server, ki); permErr != nil {
		return handled(permErr)
	}
	// Before any tool lookup, so a refused caller reaches no upstream.
	if permErr := h.checkMCPServerToolsGrant(c, server, ki); permErr != nil {
		return handled(permErr)
	}

	var tools []mcp.Tool
	if h.isInProcessBuiltin(server) {
		tools = h.BuiltinTools()
	} else if !server.IsActive {
		tools = h.cachedMCPServerTools(server, ki)
	} else if server.AuthType == mcp.AuthTypeOAuthUser {
		var userErr error
		tools, userErr = h.userTools(c, server, ki)
		if userErr != nil {
			return handled(userErr)
		}
	} else {
		if h.ToolCache == nil {
			return apierror.Send(c, fiber.StatusServiceUnavailable, "code_mode_disabled",
				"Code Mode is not enabled on this instance")
		}
		tools, err = h.ToolCache.GetTools(ctx, server.ID)
	}
	if err != nil {
		h.Log.ErrorContext(ctx, "list mcp server tools: get tools",
			slog.String("server_id", serverID),
			slog.String("alias", server.Alias),
			slog.String("error", err.Error()))
		return apierror.Send(c, fiber.StatusBadGateway, "upstream_error",
			"failed to retrieve tools from upstream MCP server")
	}

	blockedNames, err := h.DB.ListBlockedToolNames(ctx, server.ID)
	if err != nil {
		h.Log.ErrorContext(ctx, "list mcp server tools: list blocklist",
			slog.String("server_id", serverID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to retrieve tool blocklist")
	}

	blockedSet := make(map[string]struct{}, len(blockedNames))
	for _, name := range blockedNames {
		blockedSet[name] = struct{}{}
	}

	resp := make([]mcpToolResponse, len(tools))
	for i, t := range tools {
		_, blocked := blockedSet[t.Name]
		resp[i] = mcpToolResponse{
			Name:        t.Name,
			Description: t.Description,
			Blocked:     blocked,
		}
	}

	return c.JSON(resp)
}

// TestMCPServerConnection handles POST /api/v1/mcp-servers/:server_id/test.
// It sends a tools/list JSON-RPC request to the MCP server and reports the
// number of available tools on success, or an error message on failure.
// The scope permission is checked after fetching the server.
//
// @Summary      Test an MCP server connection
// @Description  Sends a tools/list request to the MCP server and reports available tool count. Access is scope-checked against the caller's role.
// @Tags         mcp-servers
// @Produce      json
// @Param        server_id  path      string  true  "MCP server ID"
// @Success      200        {object}  testMCPServerResponse
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      500        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/test [post]
func (h *Handler) TestMCPServerConnection(c fiber.Ctx) error {
	ctx := c.Context()
	id := c.Params("server_id")

	s, err := h.DB.GetMCPServer(ctx, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "test mcp server: get server", slog.String("id", id), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get MCP server")
	}

	ki := auth.KeyInfoFromCtx(c)
	if permErr := h.checkMCPServerScopePermission(c, s, ki); permErr != nil {
		return handled(permErr)
	}

	// The built-in server runs in-process and has no URL, so there is no
	// transport to probe: report its registered tool count directly.
	if h.isInProcessBuiltin(s) {
		return c.JSON(testMCPServerResponse{
			Success: true,
			Tools:   len(h.BuiltinTools()),
		})
	}

	// Build a transport using the same helper as the proxy path — handles both
	// bearer/header auth and OAuth Client Credentials Flow.
	transport, buildErr := h.buildAdHocTransport(s, mcpTestTimeout)
	if buildErr != nil {
		h.Log.ErrorContext(ctx, "test mcp server: build transport", slog.String("id", id), slog.String("error", buildErr.Error()))
		return apierror.InternalError(c, "failed to prepare transport")
	}
	defer transport.Close()

	listing, probeErr := transport.ListTools(h.userAuthCtx(ctx, ki))
	if probeErr != nil {
		// If the server uses deprecated SSE transport, auto-deactivate it.
		if errors.Is(probeErr, mcp.ErrSSENotSupported) {
			isActive := false
			h.DB.UpdateMCPServer(ctx, s.ID, db.UpdateMCPServerParams{IsActive: &isActive}) //nolint:errcheck
		}
		return c.JSON(testMCPServerResponse{
			Success: false,
			Error:   testConnectionErrorMessage(probeErr),
		})
	}
	return c.JSON(testMCPServerResponse{
		Success: true,
		Tools:   len(listing.Tools),
	})
}

// isInProcessBuiltin reports whether s is the built-in VoidLLM management
// server and its tools are available in-process via h.BuiltinTools.
func (h *Handler) isInProcessBuiltin(s *db.MCPServer) bool {
	return s.Source == "builtin" && h.BuiltinTools != nil
}

// mcpProtocolVersionsResponse is the response body of ListMCPProtocolVersions.
// Besides the supported protocol versions it reports the instance-wide Code
// Mode state so the UI can hide controls that need it.
type mcpProtocolVersionsResponse struct {
	// SupportedProtocolVersions lists every MCP specification revision VoidLLM
	// understands, newest first. A server's protocol_version is either
	// "auto" or one of these values.
	SupportedProtocolVersions []string `json:"supported_protocol_versions"`
	// CodeModeEnabled is true when Code Mode is enabled on this instance
	// (settings.mcp.code_mode.enabled). When false, the shared tool cache and
	// Code Mode are off: tool list and refresh for external servers return
	// 503. Built-in and per-user OAuth tool lists and refresh still work.
	CodeModeEnabled bool `json:"code_mode_enabled"`
}

// ListMCPProtocolVersions handles GET /api/v1/mcp-servers/protocol-versions.
// It returns the MCP specification revisions a server's protocol_version may
// be pinned to, so clients render the same list the API validates against,
// and whether Code Mode is enabled on this instance.
//
// @Summary      List supported MCP protocol versions and instance Code Mode state
// @Description  Returns the MCP specification revisions VoidLLM understands, newest first (a server's protocol_version is "auto", the default, or one of these values), and whether Code Mode is enabled on this instance (code_mode_enabled=false means the shared tool cache and Code Mode are off; built-in and per-user OAuth tool lists and refresh still work).
// @Tags         mcp-servers
// @Produce      json
// @Success      200  {object}  mcpProtocolVersionsResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/protocol-versions [get]
func (h *Handler) ListMCPProtocolVersions(c fiber.Ctx) error {
	supported := mcp.SupportedVersions()
	versions := make([]string, len(supported))
	for i, v := range supported {
		versions[i] = string(v)
	}
	return c.JSON(mcpProtocolVersionsResponse{
		SupportedProtocolVersions: versions,
		CodeModeEnabled:           h.ToolCache != nil,
	})
}

// ListMCPServerHealth handles GET /api/v1/mcp-servers/health.
// It returns the most recent health probe results for all registered MCP
// servers. When health monitoring is not enabled an empty array is returned.
//
// @Summary      List MCP server health
// @Description  Returns the most recent health probe results for all registered MCP servers. Returns an empty array when health monitoring is disabled.
// @Tags         mcp-servers
// @Produce      json
// @Success      200  {array}   health.MCPServerHealth
// @Failure      401  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/health [get]
func (h *Handler) ListMCPServerHealth(c fiber.Ctx) error {
	if h.MCPHealthChecker == nil {
		return c.JSON([]health.MCPServerHealth{})
	}
	results := h.MCPHealthChecker.GetAllHealth()
	if results == nil {
		results = []health.MCPServerHealth{}
	}

	ki := auth.KeyInfoFromCtx(c)
	if ki == nil {
		return apierror.Unauthorized(c, "authentication required")
	}
	ctx := c.Context()
	if ki.Role == auth.RoleSystemAdmin {
		// A system admin sees the health of every active shared server plus
		// the caller's own personal servers. The set is an allowlist built
		// from the active server rows, so a stale health record of a deleted
		// or deactivated server (personal or not) is never returned. On lookup
		// failure, fail closed.
		all, loadErr := h.DB.LoadAllActiveMCPServers(ctx)
		if loadErr != nil {
			h.Log.ErrorContext(ctx, "list mcp server health: load servers",
				slog.String("error", loadErr.Error()))
			return apierror.InternalError(c, "failed to list MCP server health")
		}
		allowed := make(map[string]struct{}, len(all))
		for i := range all {
			if mcpServerUsableByCaller(&all[i], ki) {
				allowed[all[i].ID] = struct{}{}
			}
		}
		shown := make([]health.MCPServerHealth, 0, len(results))
		for _, r := range results {
			if _, ok := allowed[r.ServerID]; ok {
				shown = append(shown, r)
			}
		}
		return c.JSON(shown)
	}

	// Mirror the visibility rule ListOrgMCPServers applies via
	// db.ListMCPServersByOrg: org-scoped and global servers visible to the
	// caller's organization, plus the caller's own personal servers. Team-scoped
	// servers are excluded, matching that query's "AND team_id IS NULL" clause.
	// On lookup failure, fail closed by returning no entries rather than the
	// unfiltered set.
	visibleServers, err := h.DB.ListMCPServersByOrg(ctx, ki.OrgID, ki.UserID)
	if err != nil {
		h.Log.ErrorContext(ctx, "list mcp server health: list visible servers",
			slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list MCP server health")
	}

	visibleIDs := make(map[string]struct{}, len(visibleServers))
	for _, s := range visibleServers {
		visibleIDs[s.ID] = struct{}{}
	}

	filtered := make([]health.MCPServerHealth, 0, len(results))
	for _, r := range results {
		if _, ok := visibleIDs[r.ServerID]; ok {
			filtered = append(filtered, r)
		}
	}
	return c.JSON(filtered)
}

// callerUserID returns the user id of the authenticated caller, or "" when the
// request carries no user key (service account and team keys, or no key).
func callerUserID(c fiber.Ctx) string {
	if ki := auth.KeyInfoFromCtx(c); ki != nil {
		return ki.UserID
	}
	return ""
}

// testConnectionErrorMessage maps a failed connection-test probe to an admin
// readable message built only from fixed text. The probe error itself is never
// echoed, because it can quote upstream response bytes or remote addresses.
func testConnectionErrorMessage(err error) string {
	sanitized := mcp.SanitizeTransportError(err)
	var te *mcp.TransportError
	if !errors.As(sanitized, &te) {
		return sanitized.Error()
	}
	switch te.Category() {
	case "connection_refused":
		return "connection refused by the server"
	case "connection_reset":
		return "connection reset by the server"
	case "timeout":
		return "timed out"
	case "canceled":
		return "request canceled"
	case "dns_failed":
		return "DNS lookup failed"
	case "tls_failed":
		return "TLS handshake failed"
	case "read_failed":
		return "failed to read the server response"
	case "duplicate_tool":
		return "server listed the same tool name more than once"
	case "tools_list_limit":
		return "server tool listing exceeded the allowed limits"
	}
	return "connection to the server failed"
}

// oauthClientRegistrationOf returns the client registration preference to
// report for s: only servers with per-user OAuth have one.
func oauthClientRegistrationOf(s *db.MCPServer) string {
	if s.AuthType != mcp.AuthTypeOAuthUser {
		return ""
	}
	return effectiveRegistration(s.OAuthClientRegistration)
}
