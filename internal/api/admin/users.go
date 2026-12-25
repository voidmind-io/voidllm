package admin

import (
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"golang.org/x/crypto/bcrypt"
)

// createUserRequest is the JSON body accepted by CreateUser.
// OrgID is required for all users, including system admins. Every user belongs
// to exactly one organization; there are no org-less users. Role is the
// organization membership role (defaults to "member" when omitted).
type createUserRequest struct {
	Email         string `json:"email"`
	DisplayName   string `json:"display_name"`
	Password      string `json:"password"`
	IsSystemAdmin bool   `json:"is_system_admin"`
	OrgID         string `json:"org_id"`
	Role          string `json:"role"`
}

// updateUserRequest is the JSON body accepted by UpdateUser.
// All fields are optional; a nil pointer means the field is left unchanged.
type updateUserRequest struct {
	Email         *string `json:"email"`
	DisplayName   *string `json:"display_name"`
	Password      *string `json:"password"`
	IsSystemAdmin *bool   `json:"is_system_admin"`
}

// userResponse is the JSON representation of a user returned by the API.
// password_hash and external_id are never included.
type userResponse struct {
	ID            string  `json:"id"`
	Email         string  `json:"email"`
	DisplayName   string  `json:"display_name"`
	AuthProvider  string  `json:"auth_provider"`
	IsSystemAdmin bool    `json:"is_system_admin"`
	CreatedAt     string  `json:"created_at"`
	UpdatedAt     string  `json:"updated_at"`
	DeletedAt     *string `json:"deleted_at,omitempty"`
}

// createUserResponse is the body of POST /api/v1/users: the created user plus
// the organization membership that was created with it.
type createUserResponse struct {
	userResponse
	// OrgID is the organization the user was added to.
	OrgID string `json:"org_id"`
	// OrgRole is the membership role in that organization.
	OrgRole string `json:"org_role"`
}

// paginatedUsersResponse wraps a page of users with pagination metadata.
type paginatedUsersResponse struct {
	Data    []userResponse `json:"data"`
	HasMore bool           `json:"has_more"`
	Cursor  string         `json:"next_cursor,omitempty"`
	// Summary is present only when the request has summary=true.
	Summary *usersSummaryResponse `json:"summary,omitempty"`
}

// usersSummaryResponse holds aggregate figures over every listed user,
// independent of pagination.
type usersSummaryResponse struct {
	// Total is the number of users in scope.
	Total int `json:"total"`
	// SystemAdmins is the number of system admins who can sign in: not deleted
	// and member of an organization that is not deleted.
	SystemAdmins int `json:"system_admins"`
	// SSO is the number of users authenticated through OIDC.
	SSO int `json:"sso"`
}

// userToResponse converts a db.User to its API wire representation. For
// soft-deleted users the email column is stripped of its tombstone suffix
// (see db.StripTombstone) so admins viewing include_deleted listings see the
// original email rather than the mangled one used to free it for reuse.
func userToResponse(u *db.User) userResponse {
	email := u.Email
	if u.DeletedAt != nil {
		email = db.StripTombstone(email, u.ID)
	}
	return userResponse{
		ID:            u.ID,
		Email:         email,
		DisplayName:   u.DisplayName,
		AuthProvider:  u.AuthProvider,
		IsSystemAdmin: u.IsSystemAdmin,
		CreatedAt:     db.CanonicalTimestamp(u.CreatedAt),
		UpdatedAt:     db.CanonicalTimestamp(u.UpdatedAt),
		DeletedAt:     db.CanonicalTimestampPtr(u.DeletedAt),
	}
}

// CreateUser handles POST /api/v1/users.
// Requires org_admin or higher. Only system admins may create system admin users.
//
// @Summary      Create a user
// @Description  Creates a new user account and adds it to the organization given by org_id with the given role (default member). The response echoes org_id and org_role. Only system admins may set is_system_admin=true.
// @Tags         users
// @Accept       json
// @Produce      json
// @Param        body  body      createUserRequest  true  "User parameters"
// @Success      201   {object}  createUserResponse
// @Failure      400   {object}  swaggerErrorResponse
// @Failure      401   {object}  swaggerErrorResponse
// @Failure      403   {object}  swaggerErrorResponse
// @Failure      409   {object}  swaggerErrorResponse
// @Failure      500   {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /users [post]
func (h *Handler) CreateUser(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions")
	}
	if isMachineKey(keyInfo) {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "creating a user requires a user key")
	}

	var req createUserRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	req.Email = strings.TrimSpace(req.Email)
	req.DisplayName = strings.TrimSpace(req.DisplayName)

	if req.Email == "" {
		return apierror.BadRequest(c, "email is required")
	}
	if !strings.Contains(req.Email, "@") {
		return apierror.BadRequest(c, "invalid email format")
	}
	if db.ContainsTombstoneMarker(req.Email) {
		return apierror.BadRequest(c, `email must not contain ":deleted:"`)
	}
	if req.DisplayName == "" {
		return apierror.BadRequest(c, "display_name is required")
	}
	if len(req.Password) < 8 {
		return apierror.BadRequest(c, "password must be at least 8 characters")
	}
	if len(req.Password) > 72 {
		return apierror.BadRequest(c, "password must be at most 72 bytes")
	}
	if req.IsSystemAdmin && !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "only system admins may create system admin users")
	}

	// Every user must belong to an org — there are no org-less users.
	if req.OrgID == "" {
		return apierror.BadRequest(c, "org_id is required")
	}

	// Non-system-admin callers may only assign users to their own org.
	if !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) {
		if req.OrgID != keyInfo.OrgID {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "org_id must match your organization")
		}
	}

	// Validate and default the membership role.
	membershipRole := req.Role
	if membershipRole == "" {
		membershipRole = auth.RoleMember
	}
	switch membershipRole {
	case auth.RoleMember:
		// valid membership role for all callers
	case auth.RoleOrgAdmin:
		// only system admins may grant the org_admin membership role
		if !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "only system admins may assign the org_admin role")
		}
	default:
		return apierror.BadRequest(c, "role must be one of: member, org_admin")
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		if errors.Is(err, bcrypt.ErrPasswordTooLong) {
			return apierror.BadRequest(c, "password must be at most 72 bytes")
		}
		h.Log.ErrorContext(c.Context(), "create user: bcrypt", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to hash password")
	}
	hashStr := string(hash)

	user, err := h.DB.CreateUserWithMembership(c.Context(), db.CreateUserParams{
		Email:         req.Email,
		DisplayName:   req.DisplayName,
		PasswordHash:  &hashStr,
		AuthProvider:  "local",
		IsSystemAdmin: req.IsSystemAdmin,
	}, req.OrgID, membershipRole)
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "email already in use")
		}
		if errors.Is(err, db.ErrNotFound) || errors.Is(err, db.ErrForeignKey) {
			return apierror.BadRequest(c, "organization not found")
		}
		if errors.Is(err, db.ErrReservedValue) {
			return apierror.BadRequest(c, `email must not contain ":deleted:"`)
		}
		h.Log.ErrorContext(c.Context(), "create user", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to create user")
	}

	audit.SetOrg(c, req.OrgID)
	if h.AuditLogger != nil {
		h.AuditLogger.Log(audit.Event{
			Timestamp:    time.Now().UTC(),
			OrgID:        req.OrgID,
			ActorID:      keyInfo.UserID,
			ActorType:    "user",
			ActorKeyID:   keyInfo.ID,
			Action:       "user_created",
			ResourceType: "user",
			ResourceID:   user.ID,
			Description: marshalDescription(map[string]string{
				"email":           req.Email,
				"org_id":          req.OrgID,
				"role":            membershipRole,
				"is_system_admin": strconv.FormatBool(req.IsSystemAdmin),
			}),
			IPAddress:  audit.ClientIP(c),
			StatusCode: fiber.StatusCreated,
			RequestID:  apierror.RequestIDFromCtx(c),
		})
	}

	return c.Status(fiber.StatusCreated).JSON(createUserResponse{
		userResponse: userToResponse(user),
		OrgID:        req.OrgID,
		OrgRole:      membershipRole,
	})
}

// GetUser handles GET /api/v1/users/:user_id.
// Requires org_admin or higher. system_admin may fetch any user. Other callers
// may fetch only users that hold a membership row in their own organization;
// no privilege comparison applies to reads.
//
// @Summary      Get a user
// @Description  Returns a single user. Org admins may only fetch users within their org; system admins may fetch any user.
// @Tags         users
// @Produce      json
// @Param        user_id  path      string  true  "User ID"
// @Success      200      {object}  userResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /users/{user_id} [get]
func (h *Handler) GetUser(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions")
	}

	id := c.Params("user_id")

	user, err := h.DB.GetUser(c.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "user not found")
		}
		h.Log.ErrorContext(c.Context(), "get user", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get user")
	}

	if !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) {
		if _, err := h.DB.GetOrgMembershipRole(c.Context(), id, keyInfo.OrgID); err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return apierror.NotFound(c, "user not found")
			}
			h.Log.ErrorContext(c.Context(), "get user: verify org membership", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to verify user access")
		}
	}

	return c.JSON(userToResponse(user))
}

// ListUsers handles GET /api/v1/users.
// Requires system_admin. Accepts query parameters: limit, cursor, include_deleted (system_admin only).
//
// @Summary      List users
// @Description  Returns a cursor-paginated list of all users. Requires system admin.
// @Tags         users
// @Produce      json
// @Param        limit            query     int     false  "Page size (default 20, max 100)"
// @Param        cursor           query     string  false  "Pagination cursor (UUIDv7 of the last seen user)"
// @Param        include_deleted  query     bool    false  "Include soft-deleted users"
// @Param        summary          query     bool    false  "Include aggregate counts over all users"
// @Success      200              {object}  paginatedUsersResponse
// @Failure      400              {object}  swaggerErrorResponse
// @Failure      401              {object}  swaggerErrorResponse
// @Failure      403              {object}  swaggerErrorResponse
// @Failure      500              {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /users [get]
func (h *Handler) ListUsers(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	if !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions")
	}

	p, err := parsePagination(c)
	if err != nil {
		return apierror.BadRequest(c, err.Error())
	}
	includeDeleted := c.Query("include_deleted") == "true" && auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin)

	users, err := h.DB.ListUsers(c.Context(), p.Cursor, p.Limit+1, includeDeleted)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "list users", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list users")
	}

	hasMore := len(users) > p.Limit
	if hasMore {
		users = users[:p.Limit]
	}

	resp := paginatedUsersResponse{
		Data:    make([]userResponse, len(users)),
		HasMore: hasMore,
	}
	for i := range users {
		resp.Data[i] = userToResponse(&users[i])
	}
	if hasMore && len(users) > 0 {
		resp.Cursor = users[len(users)-1].ID
	}
	if wantsSummary(c) {
		summary, err := h.DB.SummarizeUsers(c.Context(), includeDeleted)
		if err != nil {
			h.Log.ErrorContext(c.Context(), "summarize users", slog.String("error", err.Error()))
		} else {
			resp.Summary = &usersSummaryResponse{Total: summary.Total, SystemAdmins: summary.SystemAdmins, SSO: summary.SSO}
		}
	}
	return c.JSON(resp)
}

// UpdateUser handles PATCH /api/v1/users/:user_id.
// Requires org_admin or higher. system_admin may update any user. Any other
// caller may update itself; for another user the target must hold a membership
// in the caller's organization, must not be a system admin, and must hold a
// strictly lower org role than the caller. Changing a password or email
// additionally requires that the target has no membership in any other
// organization. Display-name changes need only the first three conditions.
// Only system admins may change is_system_admin.
//
// @Summary      Update a user
// @Description  Updates user profile fields. Only system admins may change is_system_admin; the change applies at once, the last system admin cannot be demoted and a user without an organization cannot be made system admin (409). 409 is also the answer when concurrent changes of system admins or memberships keep interfering with the request; send it again. Setting a password ends all sessions of the user; a user who sets their own keeps the current one.
// @Tags         users
// @Accept       json
// @Produce      json
// @Param        user_id  path      string             true  "User ID"
// @Param        body     body      updateUserRequest  true  "Fields to update"
// @Success      200      {object}  userResponse
// @Failure      400      {object}  swaggerErrorResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      409      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /users/{user_id} [patch]
func (h *Handler) UpdateUser(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions")
	}

	id := c.Params("user_id")

	var req updateUserRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	status, msg, err := h.canActOnUser(c.Context(), keyInfo, keyInfo.OrgID, id, req.Password != nil || req.Email != nil)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "update user: authorize target", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to verify user access")
	}
	if status == fiber.StatusNotFound {
		return apierror.NotFound(c, msg)
	}
	if status != 0 {
		return apierror.Send(c, status, "forbidden", msg)
	}

	if req.IsSystemAdmin != nil && !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "only system admins may change is_system_admin")
	}

	if req.Email != nil {
		trimmed := strings.TrimSpace(*req.Email)
		if trimmed == "" {
			return apierror.BadRequest(c, "email must not be empty")
		}
		if !strings.Contains(trimmed, "@") {
			return apierror.BadRequest(c, "invalid email format")
		}
		if db.ContainsTombstoneMarker(trimmed) {
			return apierror.BadRequest(c, `email must not contain ":deleted:"`)
		}
		req.Email = &trimmed
	}

	if req.DisplayName != nil {
		trimmed := strings.TrimSpace(*req.DisplayName)
		if trimmed == "" {
			return apierror.BadRequest(c, "display_name must not be empty")
		}
		req.DisplayName = &trimmed
	}

	params := db.UpdateUserParams{
		Email:         req.Email,
		DisplayName:   req.DisplayName,
		IsSystemAdmin: req.IsSystemAdmin,
	}

	var newPasswordHash string
	if req.Password != nil {
		target, err := h.DB.GetUser(c.Context(), id)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return apierror.NotFound(c, "user not found")
			}
			h.Log.ErrorContext(c.Context(), "update user: get target", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to get user")
		}
		if target.AuthProvider != "local" {
			return apierror.BadRequest(c, "password cannot be set for accounts that sign in through SSO")
		}
		if len(*req.Password) < 8 {
			return apierror.BadRequest(c, "password must be at least 8 characters")
		}
		if len(*req.Password) > 72 {
			return apierror.BadRequest(c, "password must be at most 72 bytes")
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(*req.Password), bcrypt.DefaultCost)
		if err != nil {
			if errors.Is(err, bcrypt.ErrPasswordTooLong) {
				return apierror.BadRequest(c, "password must be at most 72 bytes")
			}
			h.Log.ErrorContext(c.Context(), "update user: bcrypt", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to hash password")
		}
		newPasswordHash = string(hash)
	}

	var change *db.PasswordChange
	if newPasswordHash != "" {
		// A new password ends the sessions of the user, except the one of a
		// user who changes their own.
		change = &db.PasswordChange{Hash: newPasswordHash}
		if keyInfo.UserID == id {
			change.KeepSessionKeyID = keyInfo.ID
		}
	}
	update, err := h.DB.ApplyUserUpdate(c.Context(), id, params, change)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "user not found")
		}
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "email already in use")
		}
		if errors.Is(err, db.ErrReservedValue) {
			return apierror.BadRequest(c, `email must not contain ":deleted:"`)
		}
		if errors.Is(err, db.ErrLastSystemAdmin) {
			return apierror.Conflict(c, "cannot demote the last system admin; make another user system admin first")
		}
		if errors.Is(err, db.ErrNoOrganization) {
			return apierror.Conflict(c, "a system admin needs an organization; add the user to one first")
		}
		if errors.Is(err, db.ErrSystemAdminsChanged) {
			return apierror.Conflict(c, adminsChangedMsg)
		}
		h.Log.ErrorContext(c.Context(), "update user", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update user")
	}

	h.evictRevokedSessions(c.Context(), update.RevokedSessions)
	// The role is part of every cached key of the user: reload here and on
	// other instances so it applies at once.
	if update.SystemAdminChanged {
		h.refreshKeyCachesForRole(c.Context(), "update user", id, "")
	} else if req.IsSystemAdmin != nil {
		h.refreshKeyCaches(c.Context(), "update user", auth.KeyInvalidationReload)
	}
	return c.JSON(userToResponse(update.User))
}

// DeleteUser handles DELETE /api/v1/users/:user_id.
// Requires system_admin. Deletion is a soft-delete that also removes the
// user's memberships and user and session keys. Those keys are immediately evicted from the
// in-memory key cache (and, when Redis is configured, invalidated on other
// instances) so the user's keys stop authenticating without waiting for the
// next periodic cache reload.
//
// @Summary      Delete a user
// @Description  Soft-deletes a user and immediately revokes every API key they own. Requires system admin. The last system admin cannot be deleted (409). 409 is also the answer when concurrent changes of system admins keep interfering with the deletion; send it again.
// @Tags         users
// @Produce      json
// @Param        user_id  path  string  true  "User ID"
// @Success      204      "No Content"
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      409      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /users/{user_id} [delete]
func (h *Handler) DeleteUser(c fiber.Ctx) error {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		return apierror.Send(c, fiber.StatusUnauthorized, "unauthorized", "missing authentication")
	}
	if !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions")
	}

	id := c.Params("user_id")

	hashes, servers, err := h.DB.DeleteUserAndCleanup(c.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "user not found")
		}
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "delete blocked: another row occupies the reserved deleted-name for this record; rename it and retry")
		}
		if errors.Is(err, db.ErrSystemAdminsChanged) {
			return apierror.Conflict(c, adminsChangedMsg)
		}
		if errors.Is(err, db.ErrLastSystemAdmin) {
			return apierror.Conflict(c, "cannot delete the last system admin; make another user system admin first")
		}
		h.Log.ErrorContext(c.Context(), "delete user", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to delete user")
	}

	// The user, their memberships and their keys are already gone from the
	// database. Evict the deleted keys so they stop authenticating at once,
	// publish the eviction to other instances, and reload the cache so
	// membership-derived limits and access drop everywhere.
	for _, keyHash := range hashes {
		h.KeyCache.Delete(keyHash)
	}
	h.auditServersDeleted(c, "removed_with_user", id, servers)
	if h.Redis != nil && len(hashes) > 0 {
		go h.publishKeyInvalidations("delete user", hashes)
	}
	h.refreshKeyCaches(c.Context(), "delete user", auth.KeyInvalidationReload)
	// The user's personal MCP servers were removed with the user.
	h.afterMCPServersDeleted(c.Context(), servers...)

	return c.SendStatus(fiber.StatusNoContent)
}
