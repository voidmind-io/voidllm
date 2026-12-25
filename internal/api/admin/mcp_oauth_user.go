package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// oauthDiscoveryTimeout bounds discovery and dynamic registration done while
// handling one request.
const oauthDiscoveryTimeout = 30 * time.Second

// oauthCallbackPath is where the authorization server sends the browser back.
const oauthCallbackPath = "/api/v1/mcp/oauth/callback"

// oauthUIPath is the UI page the callback returns the browser to.
const oauthUIPath = "/mcp-servers"

// oauthPrepared is the outcome of discovery for a server with auth type
// oauth_user: what was found and how VoidLLM identifies itself.
type oauthPrepared struct {
	disc *userauth.Discovery
	mode string
	// registration is the client registration preference the mode was chosen
	// under.
	registration string
	// metadataPublic and reason are the reachability of the client metadata
	// document and the explanation of the choice; see userauth.ClientChoice.
	metadataPublic bool
	reason         string
}

// validClientRegistration reports whether v is a client registration
// preference: auto, cimd or dcr.
func validClientRegistration(v string) bool {
	switch v {
	case db.OAuthClientRegistrationAuto, db.OAuthClientRegistrationCIMD, db.OAuthClientRegistrationDCR:
		return true
	}
	return false
}

// clientRegistrationError is the message of a 400 for an unknown preference.
const clientRegistrationError = "oauth_client_registration must be one of auto, cimd or dcr"

// effectiveRegistration returns v, or auto when v is empty.
func effectiveRegistration(v string) string {
	if v == "" {
		return db.OAuthClientRegistrationAuto
	}
	return v
}

// oauthUserGate checks that per-user OAuth is available: a public URL must be
// configured, and shared (non-personal) servers need a Pro license. It writes
// the error response and returns errResponseWritten when the gate is closed.
func (h *Handler) oauthUserGate(c fiber.Ctx, personal bool) error {
	if h.OAuthUser == nil || !h.OAuthUser.Enabled() {
		return responseWritten(apierror.Send(c, fiber.StatusBadRequest, "public_url_required",
			"auth_type oauth_user requires server.public_url to be configured"))
	}
	if !personal && (h.License == nil || !license.MCPUserOAuthEnabled(h.License.Load())) {
		return responseWritten(apierror.Send(c, fiber.StatusForbidden, "feature_unavailable",
			"per-user sign-in on shared MCP servers requires a Pro license"))
	}
	return nil
}

// prepareOAuthUser discovers the OAuth configuration of serverURL and chooses
// how VoidLLM identifies itself to the authorization server. manualClientID is
// an administrator supplied client id, which takes precedence; registration is
// the client registration preference (auto, cimd or dcr). It writes the
// error response and returns errResponseWritten on failure.
func (h *Handler) prepareOAuthUser(c fiber.Ctx, serverURL, manualClientID, registration string, personal bool) (*oauthPrepared, error) {
	if err := h.oauthUserGate(c, personal); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Context(), oauthDiscoveryTimeout)
	defer cancel()
	disc, err := h.OAuthUser.Discover(ctx, serverURL)
	if err != nil {
		return nil, responseWritten(apierror.Send(c, fiber.StatusBadRequest, "oauth_discovery_failed", err.Error()))
	}
	registration = effectiveRegistration(registration)
	choice, err := h.OAuthUser.ChooseClientMode(ctx, disc, manualClientID, registration)
	if err != nil {
		return nil, h.clientRequiredResponse(c, disc, err)
	}
	return &oauthPrepared{disc: disc, mode: choice.Mode, registration: registration, metadataPublic: choice.MetadataPublic, reason: choice.Reason}, nil
}

// applyCreate copies the discovered configuration into create params.
func (p *oauthPrepared) applyCreate(params *db.CreateMCPServerParams, svc *userauth.Service) {
	params.OAuthTokenURL = p.disc.TokenEndpoint
	params.OAuthIssuer = p.disc.Issuer
	params.OAuthAuthorizationEndpoint = p.disc.AuthorizationEndpoint
	params.OAuthRevocationEndpoint = p.disc.RevocationEndpoint
	params.OAuthResource = p.disc.Resource
	params.OAuthRedirectURI = svc.RedirectURIFor(p.disc.Issuer, p.disc.IssParameterSupported)
	params.OAuthClientMode = p.mode
	params.OAuthClientRegistration = p.registration
	if params.OAuthScopes == "" {
		params.OAuthScopes = p.disc.Scopes
		params.OAuthScopesFromDiscovery = true
	}
	if p.mode == userauth.ClientModeCIMD {
		params.OAuthClientID = svc.ClientMetadataURL()
	}
}

// applyUpdate copies the discovered configuration into update params.
func (p *oauthPrepared) applyUpdate(params *db.UpdateMCPServerParams, svc *userauth.Service, scopesGiven bool) {
	params.OAuthTokenURL = &p.disc.TokenEndpoint
	params.OAuthIssuer = &p.disc.Issuer
	params.OAuthAuthorizationEndpoint = &p.disc.AuthorizationEndpoint
	params.OAuthRevocationEndpoint = &p.disc.RevocationEndpoint
	params.OAuthResource = &p.disc.Resource
	redirectURI := svc.RedirectURIFor(p.disc.Issuer, p.disc.IssParameterSupported)
	params.OAuthRedirectURI = &redirectURI
	params.OAuthClientMode = &p.mode
	params.OAuthClientRegistration = &p.registration
	if !scopesGiven {
		fromDiscovery := true
		params.OAuthScopes = &p.disc.Scopes
		params.OAuthScopesFromDiscovery = &fromDiscovery
	}
	if p.mode == userauth.ClientModeCIMD {
		id := svc.ClientMetadataURL()
		params.OAuthClientID = &id
	}
}

// clientRequiredResponse answers 400 oauth_client_required: no way to identify
// VoidLLM applies. The details carry the issuer and the redirect URI an
// administrator registers with the authorization server for a client entered
// by hand. Callers return its result through handled.
func (h *Handler) clientRequiredResponse(c fiber.Ctx, disc *userauth.Discovery, err error) error {
	return responseWritten(apierror.SendWithDetails(c, fiber.StatusBadRequest, "oauth_client_required", err.Error(), map[string]string{
		"issuer":       disc.Issuer,
		"redirect_uri": h.OAuthUser.RedirectURIFor(disc.Issuer, disc.IssParameterSupported),
	}))
}

// dropStaleSecret clears the client secret a server keeps from its previous
// client when the client metadata document becomes its client: that client has
// no secret, and a leftover one would be sent to the token endpoint. It does
// nothing when the update installs a secret itself or no secret is stored.
func (p *oauthPrepared) dropStaleSecret(params *db.UpdateMCPServerParams, existing *db.MCPServer) {
	if p.mode != userauth.ClientModeCIMD || params.OAuthClientSecretEnc != nil {
		return
	}
	if existing.OAuthClientSecretEnc == nil || *existing.OAuthClientSecretEnc == "" {
		return
	}
	none := ""
	params.OAuthClientSecretEnc = &none
}

// installDCR registers VoidLLM with the authorization server of p, or reuses
// the registration this server already has for that issuer, and sets the issued
// client on params. It runs before the row is updated, so a failed
// registration leaves the server's configuration untouched. The update
// installing the client is exempt from the purge of registered clients its own
// binding change would otherwise trigger.
//
// The returned undo removes a registration this call newly made; the caller
// runs it when the update that was to install the client fails, so no
// registration is left behind. It is a no-op for a reused registration.
func (h *Handler) installDCR(ctx context.Context, s *db.MCPServer, p *oauthPrepared, params *db.UpdateMCPServerParams) (undo func(), err error) {
	undo = func() {}
	if p.mode != userauth.ClientModeDCR {
		return undo, nil
	}
	regCtx, cancel := context.WithTimeout(ctx, oauthDiscoveryTimeout)
	defer cancel()
	reg, err := h.OAuthUser.RegisterClient(regCtx, s.ID, p.disc)
	if err != nil {
		return undo, err
	}
	if reg.Created {
		undo = func() {
			if rollbackErr := reg.RollBack(context.WithoutCancel(ctx), h.OAuthUser); rollbackErr != nil {
				h.Log.ErrorContext(ctx, "mcp oauth: remove unused client registration", slog.String("error", rollbackErr.Error()))
			}
		}
	}
	if !reg.Created && s.OAuthClientID == reg.ClientID {
		// The server already runs with this registration: nothing to install,
		// and no new secret to invalidate the sign-ins started meanwhile. If the
		// update moves the server, the registration in use must survive its
		// purge.
		params.KeepOAuthClients = true
		return undo, nil
	}
	secret := ""
	if reg.ClientSecret != "" {
		enc, encErr := crypto.EncryptString(reg.ClientSecret, h.EncryptionKey, mcpServerAAD(s.ID))
		if encErr != nil {
			undo()
			return func() {}, errors.New("encrypt client secret")
		}
		secret = enc
	}
	params.OAuthClientID = &reg.ClientID
	params.OAuthClientSecretEnc = &secret
	params.KeepOAuthClients = true
	return undo, nil
}

// finishOAuthUser completes the client identity of a server that was just
// created: when dynamic registration is the chosen mode it registers VoidLLM
// and stores the issued client on the row. It returns the current row.
func (h *Handler) finishOAuthUser(ctx context.Context, s *db.MCPServer, p *oauthPrepared) (*db.MCPServer, error) {
	if p.mode != userauth.ClientModeDCR {
		return s, nil
	}
	update := db.UpdateMCPServerParams{
		ExpectedURL:           &s.URL,
		ExpectedOAuthTokenURL: &s.OAuthTokenURL,
		ExpectedAuthType:      &s.AuthType,
	}
	undo, err := h.installDCR(ctx, s, p, &update)
	if err != nil {
		return nil, err
	}
	updated, err := h.DB.UpdateMCPServer(ctx, s.ID, update)
	if err != nil {
		undo()
		return nil, fmt.Errorf("store registered client: %w", err)
	}
	return updated, nil
}

// userAuthCtx returns ctx extended with the calling user's token source, which
// HTTPTransport uses for servers with per-user OAuth and ignores otherwise.
func (h *Handler) userAuthCtx(ctx context.Context, ki *auth.KeyInfo) context.Context {
	if h.OAuthUser == nil || ki == nil || ki.UserID == "" {
		return ctx
	}
	return mcp.WithUserAuth(ctx, mcp.UserAuth{UserID: ki.UserID, OrgID: ki.OrgID, Source: h.OAuthUser})
}

// userAuthRequiredResponse is the JSON-RPC error answered when the caller has
// not connected an account for server. It carries the path that starts the
// connection and nothing secret.
func userAuthRequiredResponse(server *db.MCPServer, ki *auth.KeyInfo, id jsonx.RawMessage) mcp.Response {
	message := "Connect your account for this MCP server in VoidLLM, then retry."
	if ki == nil || ki.UserID == "" {
		message = "This MCP server needs a personal sign-in; use a user key and connect your account in VoidLLM."
	}
	return mcp.Response{JSONRPC: "2.0", ID: id, Error: &mcp.Error{
		Code:    mcp.CodeUserAuthRequired,
		Message: message,
		Data: map[string]string{
			"server_id":    server.ID,
			"server_alias": server.Alias,
			"connect_path": "/api/v1/mcp-servers/" + server.ID + "/oauth/connect",
		},
	}}
}

// mcpOAuthDiscoveryResponse describes what discovery found.
type mcpOAuthDiscoveryResponse struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	Resource              string `json:"resource"`
	Scopes                string `json:"scopes"`
	// ClientMode is how VoidLLM identifies itself: manual, cimd or dcr.
	ClientMode string `json:"client_mode"`
	// OAuthClientRegistration is the preference the mode was chosen under:
	// auto, cimd or dcr.
	OAuthClientRegistration string `json:"oauth_client_registration"`
	// ClientMetadataPublic reports whether the client metadata document of
	// this VoidLLM is reachable from the public internet.
	ClientMetadataPublic bool `json:"client_metadata_public"`
	// ClientModeReason explains the choice when it is not self-evident, for
	// example why dynamic registration is used in automatic mode or why no
	// mode applies.
	ClientModeReason      string `json:"client_mode_reason,omitempty"`
	RevocationSupported   bool   `json:"revocation_supported"`
	IssParameterSupported bool   `json:"iss_parameter_supported"`
	// RedirectURI is the redirect URI an administrator registers with the
	// authorization server for a manual client. It is specific to the issuer
	// when the server does not return the iss parameter.
	RedirectURI string `json:"redirect_uri"`
	// RedirectURIChanged is set by rediscovery when the redirect URI differs
	// from the one the server had: a client entered by hand has to be
	// registered for the new one.
	RedirectURIChanged bool `json:"redirect_uri_changed,omitempty"`
}

// mcpOAuthDiscoverRequest is the optional JSON body of DiscoverMCPServerOAuth.
type mcpOAuthDiscoverRequest struct {
	// ResetClient drops a client entered by hand and its secret and selects the
	// client identity automatically again.
	ResetClient bool `json:"reset_client"`
	// OAuthClientRegistration, when set, changes the stored client
	// registration preference (auto, cimd or dcr) before choosing the client.
	OAuthClientRegistration *string `json:"oauth_client_registration"`
}

func (h *Handler) discoveryResponse(p *oauthPrepared) mcpOAuthDiscoveryResponse {
	return mcpOAuthDiscoveryResponse{
		RedirectURI:             h.OAuthUser.RedirectURIFor(p.disc.Issuer, p.disc.IssParameterSupported),
		Issuer:                  p.disc.Issuer,
		AuthorizationEndpoint:   p.disc.AuthorizationEndpoint,
		TokenEndpoint:           p.disc.TokenEndpoint,
		Resource:                p.disc.Resource,
		Scopes:                  p.disc.Scopes,
		ClientMode:              p.mode,
		OAuthClientRegistration: p.registration,
		ClientMetadataPublic:    p.metadataPublic,
		ClientModeReason:        p.reason,
		RevocationSupported:     p.disc.RevocationEndpoint != "",
		IssParameterSupported:   p.disc.IssParameterSupported,
	}
}

// mcpOAuthCheckRequest is the JSON body of CheckMCPServerOAuth.
type mcpOAuthCheckRequest struct {
	URL string `json:"url"`
	// OAuthClientRegistration is the preference to evaluate: auto (default),
	// cimd or dcr.
	OAuthClientRegistration string `json:"oauth_client_registration"`
	// OAuthClientID, when set, is a client entered by hand; it wins over the
	// preference, as it does when the server is saved.
	OAuthClientID string `json:"oauth_client_id"`
}

// CheckMCPServerOAuth handles POST /api/v1/mcp-servers/oauth-check. It
// discovers the OAuth configuration of an MCP server URL without storing
// anything, so a UI can show the issuer, scopes and client mode before the
// server is created.
//
// @Summary      Check the OAuth configuration of an MCP server URL
// @Description  Discovers the protected resource and authorization server of an MCP server and reports issuer, scopes and how VoidLLM would identify itself. Nothing is stored. Requires server.public_url.
// @Tags         mcp-servers
// @Accept       json
// @Produce      json
// @Param        body  body      mcpOAuthCheckRequest  true  "Server URL"
// @Success      200   {object}  mcpOAuthDiscoveryResponse
// @Failure      400   {object}  swaggerErrorResponse
// @Failure      401   {object}  swaggerErrorResponse
// @Failure      429   {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/oauth-check [post]
func (h *Handler) CheckMCPServerOAuth(c fiber.Ctx) error {
	if limited := h.oauthProbeLimited(c); limited != nil {
		return handled(limited)
	}
	var req mcpOAuthCheckRequest
	if err := c.Bind().JSON(&req); err != nil || req.URL == "" {
		return apierror.BadRequest(c, "url is required")
	}
	if req.OAuthClientRegistration != "" && !validClientRegistration(req.OAuthClientRegistration) {
		return apierror.BadRequest(c, clientRegistrationError)
	}
	if err := validateMCPServerURL(c.Context(), h.hostResolver(), req.URL, h.mcpSSRFPolicy()); err != nil {
		return apierror.BadRequest(c, err.Error())
	}
	if h.OAuthUser == nil || !h.OAuthUser.Enabled() {
		return apierror.Send(c, fiber.StatusBadRequest, "public_url_required",
			"auth_type oauth_user requires server.public_url to be configured")
	}
	ctx, cancel := context.WithTimeout(c.Context(), oauthDiscoveryTimeout)
	defer cancel()
	disc, err := h.OAuthUser.Discover(ctx, req.URL)
	if err != nil {
		return apierror.Send(c, fiber.StatusBadRequest, "oauth_discovery_failed", err.Error())
	}
	registration := effectiveRegistration(req.OAuthClientRegistration)
	choice, modeErr := h.OAuthUser.ChooseClientMode(ctx, disc, req.OAuthClientID, registration)
	if modeErr != nil {
		return handled(h.clientRequiredResponse(c, disc, modeErr))
	}
	return c.JSON(h.discoveryResponse(&oauthPrepared{
		disc: disc, mode: choice.Mode, registration: registration,
		metadataPublic: choice.MetadataPublic, reason: choice.Reason,
	}))
}

// DiscoverMCPServerOAuth handles POST /api/v1/mcp-servers/:server_id/oauth/discover.
// It runs discovery again for a server with auth type oauth_user and stores
// the result. A changed issuer, endpoint, resource or client disconnects the
// users that were connected.
//
// @Summary      Discover the OAuth configuration of an MCP server
// @Description  Re-runs discovery for a server with auth type oauth_user and stores issuer, endpoints, resource, scopes and client mode. Requires permission to modify the server. Team keys and team service accounts are refused with 403.
// @Tags         mcp-servers
// @Produce      json
// @Param        server_id  path      string                    true   "MCP server ID"
// @Param        body       body      mcpOAuthDiscoverRequest   false  "Options"
// @Success      200        {object}  mcpOAuthDiscoveryResponse
// @Failure      400        {object}  swaggerErrorResponse
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      409        {object}  swaggerErrorResponse
// @Failure      429        {object}  swaggerErrorResponse
// @Failure      500        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/oauth/discover [post]
func (h *Handler) DiscoverMCPServerOAuth(c fiber.Ctx) error {
	if limited := h.oauthProbeLimited(c); limited != nil {
		return handled(limited)
	}
	ctx := c.Context()
	server, err := h.DB.GetMCPServer(ctx, c.Params("server_id"))
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "mcp oauth discover: get server", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get MCP server")
	}
	ki := auth.KeyInfoFromCtx(c)
	if permErr := h.checkMCPServerScopePermission(c, server, ki); permErr != nil {
		return handled(permErr)
	}
	if teamMachineKey(ki) {
		return apierror.Forbidden(c, teamMachineKeyDiscoveryDenial)
	}
	if server.AuthType != mcp.AuthTypeOAuthUser {
		return apierror.BadRequest(c, "server does not use auth_type oauth_user")
	}

	var req mcpOAuthDiscoverRequest
	if len(c.Body()) > 0 {
		if err := c.Bind().JSON(&req); err != nil {
			return apierror.BadRequest(c, "invalid request body")
		}
	}
	// A client entered by hand stays in use until the administrator asks to
	// drop it with reset_client.
	manualID := ""
	if server.OAuthClientMode == userauth.ClientModeManual && !req.ResetClient {
		manualID = server.OAuthClientID
	}
	registration := server.OAuthClientRegistration
	if req.OAuthClientRegistration != nil {
		if !validClientRegistration(*req.OAuthClientRegistration) {
			return apierror.BadRequest(c, clientRegistrationError)
		}
		registration = *req.OAuthClientRegistration
	}
	prep, prepErr := h.prepareOAuthUser(c, server.URL, manualID, registration, server.IsPersonal())
	if prepErr != nil {
		return handled(prepErr)
	}
	update := db.UpdateMCPServerParams{}
	// Scopes an administrator configured stay; scopes that came from the
	// metadata of the provider are replaced by the current ones.
	prep.applyUpdate(&update, h.OAuthUser, server.OAuthScopes != "" && !server.OAuthScopesFromDiscovery)
	// The update applies only to the server discovery started from: one that
	// was reconfigured meanwhile (a switch to another auth type, a move, a
	// binding change) is left as it is.
	update.Require = &db.UpdateRequirement{OAuthGeneration: server.OAuthGeneration, AuthType: server.AuthType, URL: server.URL}
	if req.ResetClient && prep.mode != userauth.ClientModeDCR {
		// The manual client's secret goes with it.
		noSecret := ""
		update.OAuthClientSecretEnc = &noSecret
	}
	// Register first: a failed registration must not leave a half-updated server.
	undoDCR, regErr := h.installDCR(ctx, server, prep, &update)
	if regErr != nil {
		h.Log.ErrorContext(ctx, "mcp oauth discover: register client", slog.String("error", regErr.Error()))
		return apierror.Send(c, fiber.StatusBadGateway, "oauth_registration_failed", "client registration with the authorization server failed")
	}
	prep.dropStaleSecret(&update, server)
	if _, err := h.DB.UpdateMCPServer(ctx, server.ID, update); err != nil {
		undoDCR()
		if errors.Is(err, db.ErrServerChanged) {
			return apierror.Send(c, fiber.StatusConflict, "server_changed", "the server was changed while discovery was running; nothing was stored, run discovery again")
		}
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "MCP server not found")
		}
		h.Log.ErrorContext(ctx, "mcp oauth discover: update server", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to store OAuth configuration")
	}
	h.refreshMCPCaches(ctx)
	if h.UserTools != nil {
		h.UserTools.InvalidateServer(server.ID)
	}
	resp := h.discoveryResponse(prep)
	resp.RedirectURIChanged = server.OAuthRedirectURI != "" && server.OAuthRedirectURI != resp.RedirectURI
	return c.JSON(resp)
}

// mcpServerUsableForSignIn reports whether the caller may connect and check an
// account for server (for removing one see loadDisconnectServer). A team server is open to org admins of its
// org and to the members of the team (see reachesTeam), active or not. It does
// not widen what the MCP proxy resolves: a team server is called with a key
// bound to the team. It writes the error response and returns
// errResponseWritten otherwise.
func (h *Handler) mcpServerUsableForSignIn(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo) error {
	if server.OwnerUserID != nil {
		return checkPersonalMCPServerAccess(c, server, ki, false)
	}
	deny := func() error {
		return responseWritten(apierror.NotFound(c, "MCP server not found"))
	}
	if ki == nil {
		return responseWritten(apierror.Unauthorized(c, "authentication required"))
	}
	if auth.HasRole(ki.Role, auth.RoleSystemAdmin) {
		return nil
	}
	switch {
	case server.OrgID == nil:
		allowed, accessErr := h.mcpGrantAllows(c.Context(), ki, server.ID)
		if accessErr != nil {
			h.Log.ErrorContext(c.Context(), "mcp oauth: check access", slog.String("error", accessErr.Error()))
			return responseWritten(apierror.InternalError(c, "failed to check access"))
		}
		if !allowed {
			return deny()
		}
	case *server.OrgID != ki.OrgID:
		return deny()
	case server.TeamID != nil && !auth.HasRole(ki.Role, auth.RoleOrgAdmin):
		member, err := h.reachesTeam(c.Context(), ki, *server.TeamID)
		if err != nil {
			h.Log.ErrorContext(c.Context(), "mcp oauth: check team membership", slog.String("error", err.Error()))
			return responseWritten(apierror.InternalError(c, "failed to verify team membership"))
		}
		if !member {
			return deny()
		}
	}
	return nil
}

// loadSignInServer loads the server of a sign-in route and checks that the
// caller may use it and that it uses per-user OAuth. It writes the error
// response and returns errResponseWritten otherwise.
func (h *Handler) loadSignInServer(c fiber.Ctx) (*db.MCPServer, *auth.KeyInfo, error) {
	ki, ok := requireMCPUserKey(c)
	if !ok {
		return nil, nil, errResponseWritten
	}
	ctx := c.Context()
	server, err := h.DB.GetMCPServer(ctx, c.Params("server_id"))
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, nil, responseWritten(apierror.NotFound(c, "MCP server not found"))
		}
		h.Log.ErrorContext(ctx, "mcp oauth: get server", slog.String("error", err.Error()))
		return nil, nil, responseWritten(apierror.InternalError(c, "failed to get MCP server"))
	}
	if err := h.mcpServerUsableForSignIn(c, server, ki); err != nil {
		return nil, nil, err
	}
	if server.AuthType != mcp.AuthTypeOAuthUser {
		return nil, nil, responseWritten(apierror.BadRequest(c, "server does not use auth_type oauth_user"))
	}
	return server, ki, nil
}

// loadDisconnectServer loads the server of a disconnect. A caller who holds a
// connection for it may remove it whatever access they have left: it only takes
// away a credential of the caller's own, so a key bound to another team of the
// same user may do it too. Without a connection the rules of loadSignInServer
// apply. It writes the error response and returns errResponseWritten otherwise.
func (h *Handler) loadDisconnectServer(c fiber.Ctx) (*db.MCPServer, *auth.KeyInfo, error) {
	ki, ok := requireMCPUserKey(c)
	if !ok {
		return nil, nil, errResponseWritten
	}
	ctx := c.Context()
	serverID := c.Params("server_id")
	if _, err := h.DB.GetMCPUserToken(ctx, serverID, ki.UserID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return h.loadSignInServer(c)
		}
		h.Log.ErrorContext(ctx, "mcp oauth disconnect: read connection", slog.String("error", err.Error()))
		return nil, nil, responseWritten(apierror.InternalError(c, "failed to read connection"))
	}
	server, err := h.DB.GetMCPServer(ctx, serverID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, nil, responseWritten(apierror.NotFound(c, "MCP server not found"))
		}
		h.Log.ErrorContext(ctx, "mcp oauth disconnect: get server", slog.String("error", err.Error()))
		return nil, nil, responseWritten(apierror.InternalError(c, "failed to get MCP server"))
	}
	return server, ki, nil
}

// mcpOAuthConnectResponse is the JSON body returned by ConnectMCPServer.
type mcpOAuthConnectResponse struct {
	// AuthorizationURL is where the browser goes to sign in.
	AuthorizationURL string `json:"authorization_url"`
	// ExpiresAt is when the started sign-in stops being accepted.
	ExpiresAt string `json:"expires_at"`
}

// ConnectMCPServer handles POST /api/v1/mcp-servers/:server_id/oauth/connect.
// It starts the sign-in of the caller for a server with auth type oauth_user
// and returns the authorization URL to open in the browser.
//
// @Summary      Start connecting an account to an MCP server
// @Description  Starts the OAuth authorization of the calling user for a server with auth type oauth_user and returns the authorization URL. Requires a user key. A team server is open to the members of its team (a key bound to a team: that team only) and to org admins.
// @Tags         mcp-servers
// @Produce      json
// @Param        server_id  path      string  true  "MCP server ID"
// @Success      200        {object}  mcpOAuthConnectResponse
// @Failure      400        {object}  swaggerErrorResponse
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      409        {object}  swaggerErrorResponse
// @Failure      500        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/oauth/connect [post]
func (h *Handler) ConnectMCPServer(c fiber.Ctx) error {
	server, ki, err := h.loadSignInServer(c)
	if err != nil {
		return handled(err)
	}
	if gateErr := h.oauthUserGate(c, server.IsPersonal()); gateErr != nil {
		return handled(gateErr)
	}
	if !server.IsActive {
		return apierror.Send(c, fiber.StatusConflict, "server_inactive", "MCP server is disabled")
	}
	ctx, cancel := context.WithTimeout(c.Context(), oauthDiscoveryTimeout)
	defer cancel()
	begin, err := h.OAuthUser.Begin(ctx, server, ki.UserID, ki.OrgID, oauthUIPath)
	if err != nil {
		switch {
		case errors.Is(err, userauth.ErrNoAccess):
			return apierror.NotFound(c, "MCP server not found")
		case errors.Is(err, userauth.ErrClientRegistrationChanged):
			return apierror.Send(c, fiber.StatusConflict, "oauth_not_ready", "client registration changed, run discovery again")
		case errors.Is(err, userauth.ErrNotEnabled):
			return apierror.Send(c, fiber.StatusBadRequest, "public_url_required", "per-user sign-in requires server.public_url to be configured")
		case errors.Is(err, userauth.ErrServerNotReady):
			return apierror.Send(c, fiber.StatusConflict, "oauth_not_ready",
				"the OAuth configuration of this server is incomplete or outdated; run discovery again")
		}
		h.Log.ErrorContext(c.Context(), "mcp oauth connect", slog.String("server_id", server.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to start sign-in")
	}
	c.Cookie(&fiber.Cookie{
		Name:     userauth.CookieName(begin.State),
		Value:    begin.BrowserBinding,
		Path:     oauthCallbackPath,
		MaxAge:   int(userauth.StateTTL.Seconds()),
		Secure:   true,
		HTTPOnly: true,
		SameSite: fiber.CookieSameSiteLaxMode,
	})
	return c.JSON(mcpOAuthConnectResponse{
		AuthorizationURL: begin.AuthorizationURL,
		ExpiresAt:        db.FormatTimestamp(begin.ExpiresAt),
	})
}

// OAuthCallback handles GET /api/v1/mcp/oauth/callback. It is public: the
// browser arrives from the authorization server, bound to the sign-in by the
// state and a cookie set when the sign-in started. It always answers with a
// redirect to the UI carrying a fixed result code, never provider text.
//
// @Summary      OAuth callback for MCP server sign-in
// @Description  Receives the authorization response of a per-user MCP server sign-in and redirects to the UI with oauth=connected or oauth=error and a fixed code.
// @Tags         mcp-servers
// @Param        state  query  string  false  "Opaque state"
// @Param        code   query  string  false  "Authorization code"
// @Param        iss    query  string  false  "Issuer identifier"
// @Param        error  query  string  false  "Provider error code"
// @Param        issuer_key  path  string  false  "Issuer key of the callback of an authorization server without iss support"
// @Success      302
// @Router       /mcp/oauth/callback [get]
// @Router       /mcp/oauth/callback/{issuer_key} [get]
func (h *Handler) OAuthCallback(c fiber.Ctx) error {
	c.Set("Cache-Control", "no-store")
	c.Set("Referrer-Policy", "no-referrer")
	if h.OAuthUser == nil || !h.OAuthUser.Enabled() {
		return apierror.NotFound(c, "not found")
	}
	// The public callback is limited per client address like the login: a
	// forged response storm cannot burn states or probe the exchange.
	if h.OAuthCallbackThrottle != nil {
		if err := h.OAuthCallbackThrottle.Allow(audit.ClientIP(c), ""); err != nil {
			return c.Redirect().Status(fiber.StatusFound).To(h.OAuthUser.PublicURL() + oauthUIPath + "?oauth=error&code=rate_limited")
		}
	}
	state := c.Query("state")
	binding := ""
	if state != "" {
		binding = c.Cookies(userauth.CookieName(state))
		c.Cookie(&fiber.Cookie{
			Name:     userauth.CookieName(state),
			Value:    "",
			Path:     oauthCallbackPath,
			MaxAge:   -1,
			Secure:   true,
			HTTPOnly: true,
			SameSite: fiber.CookieSameSiteLaxMode,
		})
	}
	done := h.OAuthUser.Complete(c.Context(), userauth.CallbackParams{
		State:          state,
		Code:           c.Query("code"),
		Iss:            c.Query("iss"),
		Error:          c.Query("error"),
		IssuerKey:      strings.Clone(c.Params("issuer_key")),
		BrowserBinding: binding,
	})
	if done.ErrorCode == "" && h.UserTools != nil {
		// A new sign-in may change what the user sees on the server.
		h.UserTools.Invalidate(done.ServerID, done.UserID)
	}
	target := h.OAuthUser.PublicURL() + oauthUIPath
	q := url.Values{}
	if done.ErrorCode == "" {
		q.Set("oauth", "connected")
	} else {
		q.Set("oauth", "error")
		q.Set("code", done.ErrorCode)
	}
	if done.ServerID != "" {
		q.Set("server", done.ServerID)
	}
	return c.Redirect().Status(fiber.StatusFound).To(target + "?" + q.Encode())
}

// mcpOAuthConnectionResponse is the sign-in state of the caller for a server.
type mcpOAuthConnectionResponse struct {
	ServerID string `json:"server_id"`
	// Status is connected, not_connected or refresh_failed.
	Status      string `json:"status"`
	Scopes      string `json:"scopes,omitempty"`
	ConnectedAt string `json:"connected_at,omitempty"`
	ExpiresAt   string `json:"expires_at,omitempty"`
}

func connectionResponse(serverID string, conn *userauth.Connection) mcpOAuthConnectionResponse {
	return mcpOAuthConnectionResponse{
		ServerID:    serverID,
		Status:      conn.Status,
		Scopes:      conn.Scopes,
		ConnectedAt: conn.ConnectedAt,
		ExpiresAt:   conn.ExpiresAt,
	}
}

// GetMCPServerConnection handles GET /api/v1/mcp-servers/:server_id/oauth/connection.
//
// @Summary      Get the sign-in state for an MCP server
// @Description  Returns whether the calling user has connected an account for a server with auth type oauth_user. A team server is open to the members of its team (a key bound to a team: that team only) and to org admins.
// @Tags         mcp-servers
// @Produce      json
// @Param        server_id  path      string  true  "MCP server ID"
// @Success      200        {object}  mcpOAuthConnectionResponse
// @Failure      400        {object}  swaggerErrorResponse
// @Failure      401        {object}  swaggerErrorResponse
// @Failure      403        {object}  swaggerErrorResponse
// @Failure      404        {object}  swaggerErrorResponse
// @Failure      500        {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/oauth/connection [get]
func (h *Handler) GetMCPServerConnection(c fiber.Ctx) error {
	server, ki, err := h.loadSignInServer(c)
	if err != nil {
		return handled(err)
	}
	if h.OAuthUser == nil {
		return c.JSON(mcpOAuthConnectionResponse{ServerID: server.ID, Status: userauth.StateNotConnected})
	}
	conn, err := h.OAuthUser.Connection(c.Context(), server, ki.UserID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "mcp oauth connection", slog.String("server_id", server.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to read connection")
	}
	return c.JSON(connectionResponse(server.ID, conn))
}

// DisconnectMCPServer handles DELETE /api/v1/mcp-servers/:server_id/oauth/connection.
//
// @Summary      Disconnect the account from an MCP server
// @Description  Deletes the calling user's tokens for a server with auth type oauth_user and asks the authorization server to revoke them. A user who has a connection for the server can always remove it, also after losing access to the server and with a key bound to another team. Without a connection the answer is 404 for a caller who may not use the server.
// @Tags         mcp-servers
// @Param        server_id  path  string  true  "MCP server ID"
// @Success      204
// @Failure      400  {object}  swaggerErrorResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      403  {object}  swaggerErrorResponse
// @Failure      404  {object}  swaggerErrorResponse
// @Failure      500  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /mcp-servers/{server_id}/oauth/connection [delete]
func (h *Handler) DisconnectMCPServer(c fiber.Ctx) error {
	server, ki, err := h.loadDisconnectServer(c)
	if err != nil {
		return handled(err)
	}
	if h.OAuthUser == nil {
		return c.SendStatus(fiber.StatusNoContent)
	}
	if _, err := h.OAuthUser.Disconnect(c.Context(), server, ki.UserID); err != nil {
		h.Log.ErrorContext(c.Context(), "mcp oauth disconnect", slog.String("server_id", server.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to disconnect")
	}
	if h.UserTools != nil {
		h.UserTools.Invalidate(server.ID, ki.UserID)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// myMCPConnectionResponse is one connected account of the caller.
type myMCPConnectionResponse struct {
	mcpOAuthConnectionResponse
	Alias string `json:"alias"`
	Name  string `json:"name"`
	// Scope is the scope of the server: global, org, team or user.
	Scope string `json:"scope"`
	// IsActive reports whether the server is enabled; an inactive server is
	// not callable even while the account stays connected.
	IsActive bool `json:"is_active"`
}

// ListMyMCPConnections handles GET /api/v1/me/mcp-connections.
//
// @Summary      List my connected MCP accounts
// @Description  Lists the MCP servers the calling user has connected an account for.
// @Tags         mcp-servers
// @Produce      json
// @Success      200  {array}   myMCPConnectionResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      403  {object}  swaggerErrorResponse
// @Failure      500  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /me/mcp-connections [get]
func (h *Handler) ListMyMCPConnections(c fiber.Ctx) error {
	ki, ok := requireMCPUserKey(c)
	if !ok {
		return nil
	}
	ctx := c.Context()
	rows, err := h.DB.ListMCPUserTokensByUser(ctx, ki.UserID)
	if err != nil {
		h.Log.ErrorContext(ctx, "list mcp connections", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list connections")
	}
	out := make([]myMCPConnectionResponse, 0, len(rows))
	for i := range rows {
		server, getErr := h.DB.GetMCPServer(ctx, rows[i].ServerID)
		if getErr != nil || !mcpServerUsableByCaller(server, ki) {
			continue
		}
		out = append(out, myMCPConnectionResponse{
			mcpOAuthConnectionResponse: connectionResponse(server.ID, userauth.ConnectionOf(server, &rows[i])),
			Alias:                      server.Alias,
			Name:                       server.Name,
			Scope:                      mcpServerToResponse(server).Scope,
			IsActive:                   server.IsActive,
		})
	}
	return c.JSON(out)
}

// ClientMetadata handles GET /oauth/client-metadata.json. It serves VoidLLM's
// OAuth client ID metadata document, whose URL is the client id used with
// authorization servers that support such documents. The route lives at the
// root of the public URL, outside the /api/v1 base path of the OpenAPI
// specification, so it is deliberately not annotated for it.
func (h *Handler) ClientMetadata(c fiber.Ctx) error {
	if h.OAuthUser == nil || !h.OAuthUser.Enabled() {
		return apierror.NotFound(c, "not found")
	}
	doc, err := h.OAuthUser.ClientMetadataDocument()
	if err != nil {
		return apierror.InternalError(c, "failed to build client metadata")
	}
	c.Set("Content-Type", "application/json")
	c.Set("Cache-Control", "public, max-age=3600")
	return c.Send(doc)
}

// userToolsRefreshCooldown is the shortest time between two forced refreshes of
// one user's tool listing.
const userToolsRefreshCooldown = 60 * time.Second

// userTools returns the tools the caller sees on a server with per-user OAuth,
// fetched with the caller's own token. It writes the error response and
// returns errResponseWritten on failure.
func (h *Handler) userTools(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo) ([]mcp.Tool, error) {
	if h.UserTools == nil || ki == nil || ki.UserID == "" {
		return nil, responseWritten(apierror.Send(c, fiber.StatusConflict, "oauth_connection_required",
			"this server lists tools per user; use a user key and connect your account"))
	}
	ctx := h.userAuthCtx(c.Context(), ki)
	tools, err := h.UserTools.GetTools(ctx, server.ID, ki.UserID)
	if err != nil {
		return nil, h.userToolsError(c, server, err)
	}
	return tools, nil
}

// userToolsError answers a failed per-user tool fetch.
func (h *Handler) userToolsError(c fiber.Ctx, server *db.MCPServer, err error) error {
	if errors.Is(err, mcp.ErrUserAuthRequired) {
		return responseWritten(apierror.Send(c, fiber.StatusConflict, "oauth_connection_required",
			"connect your account for this MCP server first"))
	}
	h.Log.ErrorContext(c.Context(), "mcp user tools",
		slog.String("server_id", server.ID), slog.String("alias", server.Alias), slog.String("error", err.Error()))
	return responseWritten(apierror.Send(c, fiber.StatusBadGateway, "upstream_error",
		"failed to retrieve tools from upstream MCP server"))
}

// refreshUserTools answers POST .../refresh-tools for a server with per-user
// OAuth: it re-fetches the caller's own listing. Callers return its result
// through handled.
func (h *Handler) refreshUserTools(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo) error {
	if h.UserTools == nil || ki == nil || ki.UserID == "" {
		return responseWritten(apierror.Send(c, fiber.StatusConflict, "oauth_connection_required",
			"this server lists tools per user; use a user key and connect your account"))
	}
	if age := h.UserTools.FreshFor(server.ID, ki.UserID); age >= 0 && age < userToolsRefreshCooldown {
		return c.Status(fiber.StatusTooManyRequests).JSON(fiber.Map{
			"error":               "tool cache was refreshed recently, try again later",
			"retry_after_seconds": int((userToolsRefreshCooldown - age).Seconds()),
		})
	}
	if err := h.UserTools.Refresh(h.userAuthCtx(c.Context(), ki), server.ID, ki.UserID); err != nil {
		return h.userToolsError(c, server, err)
	}
	return c.JSON(mcpRefreshToolsResponse{ToolCount: h.UserTools.ToolCount(server.ID, ki.UserID)})
}

// oauthProbeCooldown is the shortest time between two discovery requests of one
// key. Discovery makes VoidLLM fetch URLs of the caller's choosing.
const oauthProbeCooldown = 5 * time.Second

// oauthProbeLimited enforces oauthProbeCooldown per key. It writes the 429
// response and returns errResponseWritten when the key asked again too soon.
func (h *Handler) oauthProbeLimited(c fiber.Ctx) error {
	ki := auth.KeyInfoFromCtx(c)
	if ki == nil {
		return nil
	}
	now := time.Now()
	h.oauthProbeMu.Lock()
	if h.oauthProbeLast == nil {
		h.oauthProbeLast = make(map[string]time.Time)
	}
	cooldown := h.OAuthProbeCooldown
	if cooldown == 0 {
		cooldown = oauthProbeCooldown
	}
	if last, ok := h.oauthProbeLast[ki.ID]; ok && now.Sub(last) < cooldown {
		h.oauthProbeMu.Unlock()
		c.Set("Retry-After", "5")
		return responseWritten(apierror.Send(c, fiber.StatusTooManyRequests, "rate_limited",
			"discovery was requested too recently, try again in a few seconds"))
	}
	if len(h.oauthProbeLast) > 4096 {
		for id, at := range h.oauthProbeLast {
			if now.Sub(at) >= cooldown {
				delete(h.oauthProbeLast, id)
			}
		}
	}
	h.oauthProbeLast[ki.ID] = now
	h.oauthProbeMu.Unlock()
	return nil
}
