package admin

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp"
)

// personalMCPAuthTypes is the set of auth types a personal MCP server may use.
// The OAuth client credentials flow ("oauth") is a shared-credential flow for
// organization-wide servers and is not offered for personal servers; "oauth_user"
// (the owner signs in with their own account) is.
var personalMCPAuthTypes = map[string]bool{
	"none":                true,
	"bearer":              true,
	"header":              true,
	mcp.AuthTypeOAuthUser: true,
}

// mcpServerUsableByCaller reports whether the caller identified by ki may use
// server through the MCP proxy or Code Mode. Servers that are not personal are
// always usable here (their own access rules apply elsewhere). A personal
// server is usable only by its owner: callers without a user (service account
// and team keys) never match, and neither does any other user.
func mcpServerUsableByCaller(server *db.MCPServer, ki *auth.KeyInfo) bool {
	if ki == nil {
		return server.OwnerUserID == nil
	}
	return server.UsableByUser(ki.UserID, ki.OrgID)
}

// isMCPServerOwner reports whether ki is the owner of the personal server.
func isMCPServerOwner(server *db.MCPServer, ki *auth.KeyInfo) bool {
	return server.OwnerUserID != nil && mcpServerUsableByCaller(server, ki)
}

// isPersonalMCPServerAdmin reports whether ki may manage another user's
// personal server for offboarding: an org_admin of the server's org, or a
// system_admin, authenticated with a user key.
func isPersonalMCPServerAdmin(server *db.MCPServer, ki *auth.KeyInfo) bool {
	if ki == nil || ki.UserID == "" || server.OrgID == nil {
		return false
	}
	if auth.HasRole(ki.Role, auth.RoleSystemAdmin) {
		return true
	}
	return auth.HasRole(ki.Role, auth.RoleOrgAdmin) && ki.OrgID == *server.OrgID
}

// checkPersonalMCPServerAccess authorizes ki for a personal server. The owner
// is always allowed. When allowOrgAdmin is true, an org admin of the server's
// org (or a system admin) is allowed as well; this is reserved for reading the
// server's metadata and for deleting it. Everyone else, including callers
// without a user, receives 404 so that the existence of someone else's
// personal server is not disclosed. It writes the response and returns an
// error when access is denied.
func checkPersonalMCPServerAccess(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo, allowOrgAdmin bool) error {
	if ki == nil {
		return responseWritten(apierror.Unauthorized(c, "authentication required"))
	}
	if isMCPServerOwner(server, ki) {
		return nil
	}
	if allowOrgAdmin && isPersonalMCPServerAdmin(server, ki) {
		return nil
	}
	return responseWritten(apierror.NotFound(c, "MCP server not found"))
}

// checkMCPServerMetadataPermission authorizes reading a single server's
// metadata (GET /mcp-servers/:server_id). It equals
// checkMCPServerReadPermission except that an org admin may also read the
// metadata of a personal server in their org.
func (h *Handler) checkMCPServerMetadataPermission(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo) error {
	if server.OwnerUserID != nil {
		return checkPersonalMCPServerAccess(c, server, ki, true)
	}
	return h.checkMCPServerReadPermission(c, server, ki)
}

// checkMCPServerDeletePermission authorizes deleting a server. It equals
// checkMCPServerScopePermission except that an org admin may also delete a
// personal server in their org (offboarding).
func (h *Handler) checkMCPServerDeletePermission(c fiber.Ctx, server *db.MCPServer, ki *auth.KeyInfo) error {
	if server.OwnerUserID != nil {
		return checkPersonalMCPServerAccess(c, server, ki, true)
	}
	return h.checkMCPServerScopePermission(c, server, ki)
}

// requireMCPUserKey returns the caller's KeyInfo when it belongs to a user.
// Keys without a user (service account and team keys) have no personal
// servers; for them it writes 403 and reports false.
func requireMCPUserKey(c fiber.Ctx) (*auth.KeyInfo, bool) {
	ki := auth.KeyInfoFromCtx(c)
	if ki == nil {
		_ = apierror.Unauthorized(c, "authentication required")
		return nil, false
	}
	if ki.UserID == "" {
		_ = apierror.Send(c, fiber.StatusForbidden, "user_key_required",
			"personal MCP servers require a user key")
		return nil, false
	}
	return ki, true
}

// personalMCPServerSummary is the offboarding view of a personal server: what
// an org admin needs to identify and remove it, without the URL or any other
// configuration the owner connected to.
type personalMCPServerSummary struct {
	ID          string `json:"id"`
	Alias       string `json:"alias"`
	Name        string `json:"name"`
	OwnerUserID string `json:"owner_user_id"`
	// OwnerEmail and OwnerName identify the owner for offboarding; empty when
	// the owner no longer exists.
	OwnerEmail string `json:"owner_email"`
	OwnerName  string `json:"owner_name"`
	IsActive   bool   `json:"is_active"`
	CreatedAt  string `json:"created_at"`
}

// personalSummaryOf reduces a personal server to its offboarding view.
func personalSummaryOf(s *db.MCPServer) personalMCPServerSummary {
	return personalMCPServerSummary{
		ID:          s.ID,
		Alias:       s.Alias,
		Name:        s.Name,
		OwnerUserID: strPtrValue(s.OwnerUserID),
		IsActive:    s.IsActive,
		CreatedAt:   db.CanonicalTimestamp(s.CreatedAt),
	}
}

// ListMyMCPServers handles GET /api/v1/me/mcp-servers.
// It returns the caller's own personal MCP servers, including inactive ones.
//
// @Summary      List my personal MCP servers
// @Description  Returns the personal MCP servers owned by the caller. Requires a user key.
// @Tags         mcp-servers
// @Produce      json
// @Success      200  {array}   mcpServerResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      403  {object}  swaggerErrorResponse
// @Failure      500  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /me/mcp-servers [get]
func (h *Handler) ListMyMCPServers(c fiber.Ctx) error {
	ki, ok := requireMCPUserKey(c)
	if !ok {
		return nil
	}

	ctx := c.Context()
	servers, err := h.DB.ListMCPServersByOwner(ctx, ki.UserID, ki.OrgID)
	if err != nil {
		h.Log.ErrorContext(ctx, "list personal mcp servers", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list MCP servers")
	}

	return h.sendMCPServers(c, servers)
}

// CreateMyMCPServer handles POST /api/v1/me/mcp-servers.
// It creates a personal MCP server owned by the caller in the caller's org.
// Creation is refused with 403 feature_disabled while the org has switched
// personal servers off; servers created earlier keep working.
//
// @Summary      Create a personal MCP server
// @Description  Creates an MCP server visible to and usable by the caller only. Allowed auth types are none, bearer, header and oauth_user. Requires a user key and an organization that has personal MCP servers enabled.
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
// @Router       /me/mcp-servers [post]
func (h *Handler) CreateMyMCPServer(c fiber.Ctx) error {
	ki, ok := requireMCPUserKey(c)
	if !ok {
		return nil
	}
	ctx := c.Context()
	if ki.OrgID == "" {
		return apierror.Send(c, fiber.StatusForbidden, "org_required",
			"personal MCP servers require a key that belongs to an organization")
	}

	org, err := h.DB.GetOrg(ctx, ki.OrgID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "organization not found")
		}
		h.Log.ErrorContext(ctx, "create personal mcp server: get org", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to create MCP server")
	}
	if !org.MCPPersonalServersEnabled {
		return apierror.Send(c, fiber.StatusForbidden, "feature_disabled",
			"personal MCP servers are disabled for this organization")
	}

	var req createMCPServerRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	authType, valid := validateAndNormalizeMCPServerRequest(c, &req, h)
	if !valid {
		return nil
	}
	if !personalMCPAuthTypes[authType] {
		return apierror.BadRequest(c, "auth_type must be one of: none, bearer, header, oauth_user")
	}
	if authType != mcp.AuthTypeOAuthUser && (req.OAuthTokenURL != "" || req.OAuthClientID != "" || req.OAuthClientSecret != "" || req.OAuthScopes != "") {
		return apierror.BadRequest(c, "oauth fields are only accepted for auth_type oauth_user on personal MCP servers")
	}

	orgID := ki.OrgID
	userID := ki.UserID
	s, err := h.createMCPServerWithTokenAndOAuth(c, db.CreateMCPServerParams{
		Name:                    req.Name,
		Alias:                   req.Alias,
		URL:                     req.URL,
		AuthType:                authType,
		AuthHeader:              req.AuthHeader,
		OrgID:                   &orgID,
		OwnerUserID:             &userID,
		CreatedBy:               userID,
		Source:                  "api",
		ProtocolVersion:         req.ProtocolVersion,
		OAuthClientID:           req.OAuthClientID,
		OAuthScopes:             req.OAuthScopes,
		OAuthClientRegistration: req.OAuthClientRegistration,
	}, req.AuthToken, req.OAuthClientSecret)
	if err != nil {
		switch {
		case errors.Is(err, errResponseWritten):
			return nil
		case errors.Is(err, db.ErrConflict):
			return apierror.Conflict(c, "you already have an MCP server with this alias")
		case errors.Is(err, db.ErrNotFound):
			return apierror.NotFound(c, "organization not found")
		case errors.Is(err, db.ErrInvalidOwner):
			return apierror.Forbidden(c, "caller is not a member of the organization")
		case errors.Is(err, db.ErrPersonalServersDisabled):
			return apierror.Send(c, fiber.StatusForbidden, "feature_disabled",
				"personal MCP servers are disabled for this organization")
		}
		h.Log.ErrorContext(ctx, "create personal mcp server", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to create MCP server")
	}

	audit.SetOrg(c, strPtrValue(s.OrgID))
	audit.MarkPersonal(c, s.ID)

	h.refreshMCPCaches(ctx)

	if h.ToolCache != nil {
		serverID := s.ID
		go func() {
			rCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			h.ToolCache.RefreshServer(rCtx, serverID) //nolint:errcheck
		}()
	}

	// No "before" (the server did not exist): only the live serverID half
	// applies, and the access checker resolves it to the owner alone.
	if h.NotifyMCPServerScopeChange != nil {
		h.NotifyMCPServerScopeChange(nil, s.ID)
	}

	return h.sendMCPServer(c, fiber.StatusCreated, s)
}

// ListOrgPersonalMCPServers handles GET /api/v1/orgs/:org_id/mcp-servers/personal.
// It lists every personal MCP server in the org so an org admin can offboard a
// user. Only metadata is returned; no credential is ever exposed.
//
// @Summary      List personal MCP servers of an organization
// @Description  Lists all personal MCP servers in the organization, for offboarding. Returns id, alias, name, owner, active flag and creation time only. Requires org admin and a user key.
// @Tags         mcp-servers
// @Produce      json
// @Param        org_id  path      string  true  "Organization ID"
// @Success      200     {array}   personalMCPServerSummary
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/mcp-servers/personal [get]
func (h *Handler) ListOrgPersonalMCPServers(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	ki, ok := requireOrgAdmin(c, orgID)
	if !ok {
		return nil
	}
	if ki.UserID == "" {
		return apierror.Send(c, fiber.StatusForbidden, "user_key_required",
			"personal MCP servers require a user key")
	}

	ctx := c.Context()
	servers, err := h.DB.ListPersonalMCPServersByOrg(ctx, orgID)
	if err != nil {
		h.Log.ErrorContext(ctx, "list org personal mcp servers",
			slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list MCP servers")
	}

	resp := make([]personalMCPServerSummary, 0, len(servers))
	for i := range servers {
		sum := personalSummaryOf(&servers[i].MCPServer)
		sum.OwnerEmail = servers[i].OwnerEmail
		sum.OwnerName = servers[i].OwnerName
		resp = append(resp, sum)
	}
	return c.JSON(resp)
}
