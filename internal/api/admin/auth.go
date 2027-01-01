package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"
	"golang.org/x/crypto/bcrypt"

	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/internal/proxy"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// marshalDescription serializes a map to compact JSON for audit event descriptions.
func marshalDescription(v any) string {
	b, err := jsonx.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// dummyHash is used to burn CPU time on failed login paths, preventing
// timing-based user enumeration (valid email ~100ms vs invalid email ~0ms).
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("void-dummy-timing-pad"), bcrypt.DefaultCost)

// auditLoginFailed records a failed login attempt in the audit log.
func (h *Handler) auditLoginFailed(c fiber.Ctx, email string, statusCode int) {
	if h.AuditLogger == nil {
		return
	}
	h.AuditLogger.Log(audit.Event{
		Timestamp:    time.Now().UTC(),
		Action:       "login_failed",
		ResourceType: "session",
		Description:  marshalDescription(map[string]string{"email": email}),
		IPAddress:    auth.ClientIP(c),
		StatusCode:   statusCode,
		RequestID:    apierror.RequestIDFromCtx(c),
	})
}

// loginRequest is the JSON body for POST /api/v1/auth/login.
type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// meResponse is the JSON body returned for the authenticated user's profile.
type meResponse struct {
	ID            string `json:"id"`
	Email         string `json:"email"`
	DisplayName   string `json:"display_name"`
	Role          string `json:"role"`
	OrgID         string `json:"org_id,omitempty"`
	IsSystemAdmin bool   `json:"is_system_admin"`
	// Theme is the caller's UI theme preference. Null until the user picks one.
	Theme *string `json:"theme"`
	// Currency is the currency of cost limits and model prices, always "USD".
	Currency string `json:"currency"`
	// MCPPersonalServersEnabled reports whether the caller's current
	// organization allows members to create personal MCP servers. Populated
	// by GET /me and the login response; false when the key has no organization.
	MCPPersonalServersEnabled bool `json:"mcp_personal_servers_enabled"`
	// Teams lists the teams of the caller's organization the caller belongs to
	// with the caller's role in each (team_admin or member). It is the source
	// of per-team rights: Role is the organization role only. Empty when the
	// caller belongs to no team.
	Teams []meTeam `json:"teams"`
}

// meTeam is a team of the caller together with the caller's role in it.
type meTeam struct {
	// TeamID is the ID of the team.
	TeamID string `json:"team_id"`
	// Name is the display name of the team.
	Name string `json:"name"`
	// Role is the caller's role in the team: team_admin or member.
	Role string `json:"role"`
}

// meTeams returns the teams of orgID that userID belongs to with the user's
// role in each. The result is never nil.
func (h *Handler) meTeams(ctx context.Context, userID, orgID string) ([]meTeam, error) {
	rows, err := h.DB.ListUserTeamRoles(ctx, userID, orgID)
	if err != nil {
		return nil, fmt.Errorf("list user teams: %w", err)
	}
	teams := make([]meTeam, len(rows))
	for i, r := range rows {
		teams[i] = meTeam{TeamID: r.TeamID, Name: r.Name, Role: r.Role}
	}
	return teams, nil
}

// loginResponse is the JSON body returned on successful authentication.
type loginResponse struct {
	Token     string     `json:"token"`
	ExpiresAt string     `json:"expires_at"`
	User      meResponse `json:"user"`
}

// Login handles POST /api/v1/auth/login. It verifies email and password and
// returns a short-lived session token valid for 24 hours. The session token is
// a real api_keys row and works with the existing auth middleware.
// This endpoint does not require prior authentication.
//
// @Summary      Authenticate with email and password
// @Description  Verifies credentials and returns a 24-hour session token. Revokes any existing session for the user.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Param        body  body      loginRequest  true  "Login credentials"
// @Success      200   {object}  loginResponse
// @Failure      400   {object}  swaggerErrorResponse
// @Failure      401   {object}  swaggerErrorResponse
// @Failure      500   {object}  swaggerErrorResponse
// @Router       /auth/login [post]
func (h *Handler) Login(c fiber.Ctx) error {
	var req loginRequest
	if err := c.Bind().JSON(&req); err != nil {
		h.auditLoginFailed(c, req.Email, fiber.StatusBadRequest)
		return apierror.BadRequest(c, "invalid request body")
	}
	if req.Email == "" {
		h.auditLoginFailed(c, req.Email, fiber.StatusBadRequest)
		return apierror.BadRequest(c, "email is required")
	}
	if req.Password == "" {
		h.auditLoginFailed(c, req.Email, fiber.StatusBadRequest)
		return apierror.BadRequest(c, "password is required")
	}

	// Brute-force protection: per-IP rate limit and per-account lockout.
	// Called after field validation so that missing-field 400s are not throttled.
	if h.LoginThrottle != nil {
		clientIP := auth.ClientIP(c)
		if err := h.LoginThrottle.Allow(clientIP, req.Email); err != nil {
			h.Log.LogAttrs(c.Context(), slog.LevelWarn, "login throttled",
				slog.String("ip", clientIP),
				slog.String("email", req.Email),
			)
			// Burn bcrypt time before returning 429 so that a throttled response
			// takes ~the same wall time as a normal failed-password response.
			// Without this, an attacker can distinguish "account locked" (fast)
			// from "wrong password" (slow ~100ms) via timing. The error is
			// intentionally discarded — the burn's only purpose is elapsed time.
			_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(req.Password))
			return apierror.Send(c, fiber.StatusTooManyRequests, "too_many_requests", "too many login attempts, try again later")
		}
	}

	ctx := c.Context()

	userID, hash, err := h.DB.GetUserPasswordHash(ctx, req.Email)
	if err != nil {
		// Burn bcrypt time to prevent timing-based email enumeration.
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(req.Password))
		if errors.Is(err, db.ErrNotFound) || errors.Is(err, db.ErrNoPassword) {
			if h.LoginThrottle != nil {
				h.LoginThrottle.RecordFailure(req.Email)
			}
			h.auditLoginFailed(c, req.Email, fiber.StatusUnauthorized)
			return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "invalid email or password")
		}
		h.Log.ErrorContext(ctx, "login: get user password hash", slog.String("error", err.Error()))
		return apierror.InternalError(c, "authentication failed")
	}

	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)); err != nil {
		if h.LoginThrottle != nil {
			h.LoginThrottle.RecordFailure(req.Email)
		}
		h.auditLoginFailed(c, req.Email, fiber.StatusUnauthorized)
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "invalid email or password")
	}

	role, orgID, err := h.DB.ResolveUserRole(ctx, userID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			h.auditLoginFailed(c, req.Email, fiber.StatusUnauthorized)
			return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "user has no organization membership")
		}
		h.Log.ErrorContext(ctx, "login: resolve user role", slog.String("error", err.Error()))
		return apierror.InternalError(c, "authentication failed")
	}

	// Defense-in-depth guard for legacy/inconsistent data: under the current
	// invariant every user belongs to an org, so orgID is never empty here.
	// Deployments affected by the old bug may have org-less users in their DB.
	// Return the same generic 401 as a wrong password to prevent enumeration —
	// an attacker who already supplied the correct password must not learn that
	// the account exists but has no org. The specific reason is written to the
	// server log for operators.
	if orgID == "" {
		h.Log.WarnContext(ctx, "login: user has no organization membership",
			slog.String("email", req.Email))
		h.auditLoginFailed(c, req.Email, fiber.StatusUnauthorized)
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "invalid email or password")
	}

	key, err := keygen.Generate(keygen.KeyTypeSession)
	if err != nil {
		h.Log.ErrorContext(ctx, "login: generate session key", slog.String("error", err.Error()))
		return apierror.InternalError(c, "authentication failed")
	}

	keyHash := keygen.Hash(key, h.HMACSecret)
	keyHint := keygen.Hint(key)
	expiresAt := time.Now().UTC().Add(24 * time.Hour)
	expiresAtStr := db.FormatTimestamp(expiresAt)

	// The session is stored only while the verified password is still the
	// stored one, and it replaces the previous sessions of the user.
	apiKey, revoked, err := h.DB.CreateSession(ctx, db.CreateAPIKeyParams{
		KeyHash:   keyHash,
		KeyHint:   keyHint,
		KeyType:   keygen.KeyTypeSession,
		Name:      "Login session",
		OrgID:     orgID,
		UserID:    &userID,
		ExpiresAt: &expiresAtStr,
		CreatedBy: userID,
	}, hash)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			// The user, the organization or the password changed after the
			// check; no session was created.
			h.auditLoginFailed(c, req.Email, fiber.StatusUnauthorized)
			return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "invalid email or password")
		}
		h.Log.ErrorContext(ctx, "login: create api key", slog.String("error", err.Error()))
		return apierror.InternalError(c, "authentication failed")
	}
	h.evictRevokedSessions(ctx, revoked)

	// Populate the cache from a fresh read of the session key with its full
	// org, team, and per-user membership limits resolved via JOIN, so the
	// session is subject to its complete limit hierarchy immediately instead
	// of waiting for the next periodic cache reload. A lookup or mapping
	// failure is logged and the cache write is skipped rather than failing
	// the login — the key was already created, and the next reload (at most
	// 30s later) will pick it up.
	rec, err := h.DB.LoadActiveKey(ctx, apiKey.ID)
	if err != nil {
		h.Log.ErrorContext(ctx, "login: load session key for cache", slog.String("error", err.Error()))
	} else if !auth.Cacheable(*rec) {
		h.Log.LogAttrs(ctx, slog.LevelWarn, "login: skipping non-cacheable key",
			slog.String("key_id", rec.ID),
			slog.String("key_type", rec.KeyType),
		)
	} else {
		ki, ok := auth.KeyInfoFromRecord(*rec)
		if !ok {
			h.Log.LogAttrs(ctx, slog.LevelWarn, "login: could not resolve a definite role, defaulting to member",
				slog.String("key_type", rec.KeyType),
				slog.String("key_id", rec.ID),
			)
		}
		h.KeyCache.Set(rec.KeyHash, ki)
	}

	user, err := h.DB.GetUser(ctx, userID)
	if err != nil {
		h.Log.ErrorContext(ctx, "login: get user", slog.String("error", err.Error()))
		return apierror.InternalError(c, "authentication failed")
	}

	if h.LoginThrottle != nil {
		h.LoginThrottle.RecordSuccess(req.Email)
	}

	if h.AuditLogger != nil {
		h.AuditLogger.Log(audit.Event{
			Timestamp:    time.Now().UTC(),
			OrgID:        orgID,
			ActorID:      user.ID,
			ActorType:    "user",
			ActorKeyID:   apiKey.ID,
			Action:       "login",
			ResourceType: "session",
			ResourceID:   apiKey.ID,
			Description:  marshalDescription(map[string]string{"email": req.Email}),
			IPAddress:    auth.ClientIP(c),
			StatusCode:   fiber.StatusOK,
			RequestID:    apierror.RequestIDFromCtx(c),
		})
	}

	// The flag is a UI hint. The session and audit event already exist, so a
	// lookup failure must not turn a successful login into an error.
	personalEnabled, err := h.orgPersonalMCPEnabled(ctx, orgID)
	if err != nil {
		h.Log.LogAttrs(ctx, slog.LevelWarn, "login: get org for mcp personal flag, defaulting to false",
			slog.String("error", err.Error()))
		personalEnabled = false
	}

	teams, err := h.meTeams(ctx, userID, orgID)
	if err != nil {
		h.Log.LogAttrs(ctx, slog.LevelWarn, "login: list teams for profile, defaulting to none",
			slog.String("error", err.Error()))
		teams = []meTeam{}
	}

	return c.Status(fiber.StatusOK).JSON(loginResponse{
		Token:     key,
		ExpiresAt: expiresAtStr,
		User: meResponse{
			ID:            user.ID,
			Email:         user.Email,
			DisplayName:   user.DisplayName,
			Role:          role,
			OrgID:         orgID,
			IsSystemAdmin: user.IsSystemAdmin,
			Theme:         user.Theme,
			Currency:      money.Currency,

			MCPPersonalServersEnabled: personalEnabled,
			Teams:                     teams,
		},
	})
}

// availableModelsResponse is the JSON body returned by AvailableModels.
type availableModelsResponse struct {
	Models []proxy.AvailableModel `json:"models"`
}

// AvailableModels handles GET /api/v1/me/available-models.
// It returns the list of models accessible to the current key's scope,
// respecting the org → team → key access hierarchy enforced by the access cache.
// Any authenticated key may call this endpoint — no additional role is required.
//
// @Summary      List models available to the authenticated key
// @Description  Returns models accessible to the caller's org, team, and key scope. Wildcard entries are marked pattern and carry examples: concrete model ids from the price catalog that the entry serves and the caller may use, newest first.
// @Tags         auth
// @Produce      json
// @Success      200  {object}  availableModelsResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /me/available-models [get]
func (h *Handler) AvailableModels(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}

	models := proxy.ListAvailableModels(h.Registry, h.AccessCache, h.AliasCache, h.catalog(), keyInfo.OrgID, keyInfo.TeamID, keyInfo.ID)

	return c.JSON(availableModelsResponse{Models: models})
}

// changeOwnPasswordRequest is the JSON body for POST /api/v1/me/password.
type changeOwnPasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// publishKeyInvalidation tells peer nodes over Redis to drop the given key
// hash from their caches. It is a no-op when Redis is not configured, and a
// publish failure is logged rather than returned.
func (h *Handler) publishKeyInvalidation(ctx context.Context, keyHash string) {
	if h.Redis == nil {
		return
	}
	if err := h.Redis.PublishInvalidation(ctx, voidredis.ChannelKeys, keyHash); err != nil {
		h.Log.LogAttrs(ctx, slog.LevelWarn, "redis: publish key invalidation failed",
			slog.String("error", err.Error()),
		)
	}
}

// evictRevokedSessions removes the given key hashes from the local key cache
// and publishes each one on Redis so peer nodes drop them too. Callers pass
// the hashes returned by the DB revocation methods, so sessions that were only
// cached on another node are covered.
func (h *Handler) evictRevokedSessions(ctx context.Context, keyHashes []string) {
	for _, keyHash := range keyHashes {
		h.KeyCache.Delete(keyHash)
		h.publishKeyInvalidation(ctx, keyHash)
	}
}

// Logout handles POST /api/v1/auth/logout. When the calling key is a session
// key it is deleted from the database and evicted from the key cache, so the
// token is rejected immediately. Any other key type (user, team, service
// account) is left untouched and the call still succeeds, which lets clients
// call logout unconditionally.
//
// @Summary      Log out
// @Description  Revokes the calling session key. For non-session API keys this is a no-op that still returns 204.
// @Tags         auth
// @Success      204  "No Content"
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      500  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /auth/logout [post]
func (h *Handler) Logout(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	if keyInfo.KeyType != keygen.KeyTypeSession {
		return c.SendStatus(fiber.StatusNoContent)
	}

	ctx := c.Context()
	hashes, err := h.DB.RevokeSessionKey(ctx, keyInfo.ID)
	if err != nil {
		h.Log.ErrorContext(ctx, "logout: revoke session key", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to log out")
	}
	if len(hashes) == 0 {
		// The row is already gone; still drop the presented token from the cache.
		hashes = []string{keyInfo.Hash}
	}
	h.evictRevokedSessions(ctx, hashes)

	if h.AuditLogger != nil {
		h.AuditLogger.Log(audit.Event{
			Timestamp:    time.Now().UTC(),
			OrgID:        keyInfo.OrgID,
			ActorID:      keyInfo.UserID,
			ActorType:    "user",
			ActorKeyID:   keyInfo.ID,
			Action:       "logout",
			ResourceType: "session",
			ResourceID:   keyInfo.ID,
			IPAddress:    auth.ClientIP(c),
			StatusCode:   fiber.StatusNoContent,
			RequestID:    apierror.RequestIDFromCtx(c),
		})
	}

	return c.SendStatus(fiber.StatusNoContent)
}

// ChangeOwnPassword handles POST /api/v1/me/password. It verifies the caller's
// current password, then replaces it with the new one and invalidates all other
// active sessions for the user. The current session remains valid.
// Only local (non-SSO) accounts may use this endpoint.
//
// @Summary      Change own password
// @Description  Verifies the current password and sets a new one. Revokes all other active sessions. Requires a user-scoped session key.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Param        body  body      changeOwnPasswordRequest  true  "Password change request"
// @Success      200   "OK"
// @Failure      400   {object}  swaggerErrorResponse
// @Failure      401   {object}  swaggerErrorResponse
// @Failure      500   {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /me/password [post]
func (h *Handler) ChangeOwnPassword(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	if keyInfo.UserID == "" {
		return apierror.Send(c, fiber.StatusBadRequest, "bad_request", "this endpoint requires a user-scoped key")
	}

	var req changeOwnPasswordRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	if req.CurrentPassword == "" {
		return apierror.BadRequest(c, "current_password is required")
	}
	if len(req.NewPassword) < 8 {
		return apierror.BadRequest(c, "new_password must be at least 8 characters")
	}
	if len(req.NewPassword) > 72 {
		return apierror.BadRequest(c, "new_password must be at most 72 bytes")
	}

	ctx := c.Context()

	authProvider, currentHash, err := h.DB.GetUserPasswordHashByID(ctx, keyInfo.UserID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "user not found")
		}
		if errors.Is(err, db.ErrNoPassword) {
			// Burn bcrypt time to prevent timing-based account-type enumeration.
			// The error from CompareHashAndPassword is intentionally ignored here.
			_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(req.CurrentPassword))
			return apierror.BadRequest(c, "password change not available for this account")
		}
		h.Log.ErrorContext(ctx, "change own password: get password hash", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to verify current password")
	}

	// SSO accounts never have a local password even if auth_provider is set.
	// The ErrNoPassword sentinel above covers the NULL hash case; this guard
	// catches rows where auth_provider is set to a non-local value but the hash
	// column is somehow populated — defensive, belt-and-suspenders.
	if authProvider != "local" {
		// Burn bcrypt time to prevent timing-based account-type enumeration.
		// The error from CompareHashAndPassword is intentionally ignored here.
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(req.CurrentPassword))
		return apierror.BadRequest(c, "password change not available for this account")
	}

	if err := bcrypt.CompareHashAndPassword([]byte(currentHash), []byte(req.CurrentPassword)); err != nil {
		return apierror.Send(c, fiber.StatusBadRequest, "bad_request", "current password is incorrect")
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		if errors.Is(err, bcrypt.ErrPasswordTooLong) {
			return apierror.BadRequest(c, "new_password must be at most 72 bytes")
		}
		h.Log.ErrorContext(ctx, "change own password: bcrypt", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to hash new password")
	}
	newHashStr := string(newHash)

	// Update the password hash and revoke all other sessions atomically.
	// If either operation fails the transaction rolls back, leaving the DB
	// consistent: neither the password nor the session list is partially updated.
	revoked, err := h.DB.ChangePasswordAndRevokeOtherSessions(ctx, keyInfo.UserID, currentHash, newHashStr, keyInfo.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "the account changed, sign in again")
		}
		h.Log.ErrorContext(ctx, "change own password: update password and revoke sessions", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update password")
	}

	// Evict exactly the sessions the DB revoked, locally and on peers, so they
	// are rejected immediately even if they were only cached on another node.
	h.evictRevokedSessions(ctx, revoked)

	if h.AuditLogger != nil {
		h.AuditLogger.Log(audit.Event{
			Timestamp:    time.Now().UTC(),
			ActorID:      keyInfo.UserID,
			ActorType:    "user",
			ActorKeyID:   keyInfo.ID,
			Action:       "password_change",
			ResourceType: "user",
			ResourceID:   keyInfo.UserID,
			IPAddress:    auth.ClientIP(c),
			StatusCode:   fiber.StatusOK,
			RequestID:    apierror.RequestIDFromCtx(c),
		})
	}

	return c.SendStatus(fiber.StatusOK)
}

// orgPersonalMCPEnabled reports whether orgID allows personal MCP servers. It
// returns false for an empty or unknown org.
func (h *Handler) orgPersonalMCPEnabled(ctx context.Context, orgID string) (bool, error) {
	if orgID == "" {
		return false, nil
	}
	org, err := h.DB.GetOrg(ctx, orgID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("get org %s: %w", orgID, err)
	}
	return org.MCPPersonalServersEnabled, nil
}

// Me returns the authenticated user's profile.
//
// @Summary      Get authenticated user profile
// @Description  Returns the profile of the user associated with the current session key, including whether the key's organization allows personal MCP servers (mcp_personal_servers_enabled, false when the key has no organization) and the teams of the organization the user belongs to with the role in each (teams).
// @Tags         auth
// @Produce      json
// @Success      200  {object}  meResponse
// @Failure      400  {object}  swaggerErrorResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      404  {object}  swaggerErrorResponse
// @Failure      500  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /me [get]
func (h *Handler) Me(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	if keyInfo.UserID == "" {
		return apierror.Send(c, fiber.StatusBadRequest, "bad_request", "this endpoint requires a user-scoped key")
	}
	user, err := h.DB.GetUser(c.Context(), keyInfo.UserID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "user not found")
		}
		h.Log.ErrorContext(c.Context(), "me: get user", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to retrieve user profile")
	}
	personalEnabled, err := h.orgPersonalMCPEnabled(c.Context(), keyInfo.OrgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "me: get org", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to retrieve user profile")
	}
	teams, err := h.meTeams(c.Context(), keyInfo.UserID, keyInfo.OrgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "me: list teams", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to retrieve user profile")
	}
	return c.JSON(meResponse{
		ID:                        user.ID,
		Email:                     user.Email,
		DisplayName:               user.DisplayName,
		Role:                      keyInfo.Role,
		OrgID:                     keyInfo.OrgID,
		IsSystemAdmin:             user.IsSystemAdmin,
		Theme:                     user.Theme,
		Currency:                  money.Currency,
		MCPPersonalServersEnabled: personalEnabled,
		Teams:                     teams,
	})
}

// updatePreferencesRequest is the JSON body for PATCH /api/v1/me/preferences.
type updatePreferencesRequest struct {
	// Theme is the requested UI theme: dark, light or system. It is required.
	Theme *string `json:"theme"`
}

// UpdatePreferences handles PATCH /api/v1/me/preferences. It stores the
// caller's UI theme preference on their user record. Theme changes are
// cosmetic and are not written to the audit log.
//
// @Summary      Update own preferences
// @Description  Sets the authenticated user's UI theme preference to dark, light or system. Requires a user-scoped key. Theme changes are not audited.
// @Tags         auth
// @Accept       json
// @Produce      json
// @Param        body  body      updatePreferencesRequest  true  "Preferences update"
// @Success      200   {object}  map[string]string
// @Failure      400   {object}  swaggerErrorResponse
// @Failure      401   {object}  swaggerErrorResponse
// @Failure      404   {object}  swaggerErrorResponse
// @Failure      500   {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /me/preferences [patch]
func (h *Handler) UpdatePreferences(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	if keyInfo.UserID == "" {
		return apierror.Send(c, fiber.StatusBadRequest, "bad_request", "this endpoint requires a user-scoped key")
	}

	var req updatePreferencesRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body: theme must be one of dark, light, system")
	}
	if req.Theme == nil {
		return apierror.BadRequest(c, "theme is required and must be one of dark, light, system")
	}
	switch *req.Theme {
	case "dark", "light", "system":
	default:
		return apierror.BadRequest(c, "theme must be one of dark, light, system")
	}

	ctx := c.Context()
	if err := h.DB.UpdateUserTheme(ctx, keyInfo.UserID, req.Theme); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "user not found")
		}
		h.Log.ErrorContext(ctx, "update preferences: set theme", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update preferences")
	}

	return c.JSON(fiber.Map{"theme": *req.Theme})
}
