package admin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/money"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// createAPIKeyRequest is the JSON body accepted by CreateAPIKey.
type createAPIKeyRequest struct {
	Name              string  `json:"name"`
	KeyType           string  `json:"key_type"`
	TeamID            *string `json:"team_id"`
	UserID            *string `json:"user_id"`
	ServiceAccountID  *string `json:"service_account_id"`
	DailyTokenLimit   int64   `json:"daily_token_limit"`
	MonthlyTokenLimit int64   `json:"monthly_token_limit"`
	RequestsPerMinute int     `json:"requests_per_minute"`
	RequestsPerDay    int     `json:"requests_per_day"`
	// TokensPerMinute is the maximum tokens (cached prompt-cache reads excluded) per minute. 0 means unlimited.
	TokensPerMinute int64 `json:"tokens_per_minute"`
	// DailyCostLimit is the daily cost budget in major currency units as a
	// decimal string, for example "25.00". "0" or omitted means unlimited.
	// Requires a license with cost budgets.
	DailyCostLimit json.RawMessage `json:"daily_cost_limit" swaggertype:"string" example:"25.00"`
	// MonthlyCostLimit is the monthly cost budget in major currency units as a
	// decimal string, for example "500.00". "0" or omitted means unlimited.
	// Requires a license with cost budgets.
	MonthlyCostLimit json.RawMessage `json:"monthly_cost_limit" swaggertype:"string" example:"500.00"`
	ExpiresAt        *string         `json:"expires_at"`
}

// updateAPIKeyRequest is the JSON body accepted by UpdateAPIKey.
// All fields are optional; a nil pointer means the field is left unchanged.
type updateAPIKeyRequest struct {
	Name              *string `json:"name"`
	DailyTokenLimit   *int64  `json:"daily_token_limit"`
	MonthlyTokenLimit *int64  `json:"monthly_token_limit"`
	RequestsPerMinute *int    `json:"requests_per_minute"`
	RequestsPerDay    *int    `json:"requests_per_day"`
	// TokensPerMinute is the maximum tokens (cached prompt-cache reads excluded) per minute. 0 means unlimited.
	TokensPerMinute *int64 `json:"tokens_per_minute"`
	// DailyCostLimit is the daily cost budget in major currency units as a
	// decimal string, for example "25.00". Omitted or null leaves it
	// unchanged, "0" means unlimited. Requires a license with cost budgets.
	DailyCostLimit json.RawMessage `json:"daily_cost_limit" swaggertype:"string" example:"25.00"`
	// MonthlyCostLimit is the monthly cost budget in major currency units as a
	// decimal string, for example "500.00". Omitted or null leaves it
	// unchanged, "0" means unlimited. Requires a license with cost budgets.
	MonthlyCostLimit json.RawMessage `json:"monthly_cost_limit" swaggertype:"string" example:"500.00"`
	ExpiresAt        *string         `json:"expires_at"`
}

// createAPIKeyResponse is the JSON representation returned by CreateAPIKey.
// It includes the plaintext key, which is shown exactly once at creation time.
type createAPIKeyResponse struct {
	ID                string  `json:"id"`
	Key               string  `json:"key"`
	KeyHint           string  `json:"key_hint"`
	KeyType           string  `json:"key_type"`
	Name              string  `json:"name"`
	OrgID             string  `json:"org_id"`
	TeamID            *string `json:"team_id,omitempty"`
	UserID            *string `json:"user_id,omitempty"`
	ServiceAccountID  *string `json:"service_account_id,omitempty"`
	DailyTokenLimit   int64   `json:"daily_token_limit"`
	MonthlyTokenLimit int64   `json:"monthly_token_limit"`
	RequestsPerMinute int     `json:"requests_per_minute"`
	RequestsPerDay    int     `json:"requests_per_day"`
	// TokensPerMinute is the maximum tokens (cached prompt-cache reads excluded) per minute. 0 means unlimited.
	TokensPerMinute int64 `json:"tokens_per_minute"`
	// DailyCostLimit is the daily cost budget as a decimal string in major
	// currency units. "0.00" means unlimited.
	DailyCostLimit money.Micros `json:"daily_cost_limit" swaggertype:"string" example:"25.00"`
	// MonthlyCostLimit is the monthly cost budget as a decimal string in major
	// currency units. "0.00" means unlimited.
	MonthlyCostLimit money.Micros `json:"monthly_cost_limit" swaggertype:"string" example:"500.00"`
	ExpiresAt        *string      `json:"expires_at,omitempty"`
	CreatedBy        string       `json:"created_by"`
	CreatedAt        string       `json:"created_at"`
	UpdatedAt        string       `json:"updated_at"`
}

// apiKeyResponse is the JSON representation of an API key returned by GET and LIST operations.
// It never includes the plaintext key or the key_hash.
type apiKeyResponse struct {
	ID                string  `json:"id"`
	KeyHint           string  `json:"key_hint"`
	KeyType           string  `json:"key_type"`
	Name              string  `json:"name"`
	OrgID             string  `json:"org_id"`
	TeamID            *string `json:"team_id,omitempty"`
	UserID            *string `json:"user_id,omitempty"`
	ServiceAccountID  *string `json:"service_account_id,omitempty"`
	DailyTokenLimit   int64   `json:"daily_token_limit"`
	MonthlyTokenLimit int64   `json:"monthly_token_limit"`
	RequestsPerMinute int     `json:"requests_per_minute"`
	RequestsPerDay    int     `json:"requests_per_day"`
	// TokensPerMinute is the maximum tokens (cached prompt-cache reads excluded) per minute. 0 means unlimited.
	TokensPerMinute int64 `json:"tokens_per_minute"`
	// DailyCostLimit is the daily cost budget as a decimal string in major
	// currency units. "0.00" means unlimited.
	DailyCostLimit money.Micros `json:"daily_cost_limit" swaggertype:"string" example:"25.00"`
	// MonthlyCostLimit is the monthly cost budget as a decimal string in major
	// currency units. "0.00" means unlimited.
	MonthlyCostLimit money.Micros `json:"monthly_cost_limit" swaggertype:"string" example:"500.00"`
	ExpiresAt        *string      `json:"expires_at,omitempty"`
	LastUsedAt       *string      `json:"last_used_at,omitempty"`
	CreatedBy        string       `json:"created_by"`
	CreatedAt        string       `json:"created_at"`
	UpdatedAt        string       `json:"updated_at"`
}

// paginatedAPIKeysResponse wraps a page of API keys with pagination metadata.
type paginatedAPIKeysResponse struct {
	Data    []apiKeyResponse `json:"data"`
	HasMore bool             `json:"has_more"`
	Cursor  string           `json:"next_cursor,omitempty"`
	// Summary is present only when the request has summary=true.
	Summary *apiKeysSummaryResponse `json:"summary,omitempty"`
}

// apiKeysSummaryResponse holds aggregate figures over every key the caller can
// list, independent of pagination.
type apiKeysSummaryResponse struct {
	// Total is the number of keys in scope.
	Total int `json:"total"`
	// Active is the number of non-deleted keys without an expiry or with an expiry in the future.
	Active int `json:"active"`
	// ExpiringSoon is the number of active keys that expire within the next 7 days.
	ExpiringSoon int `json:"expiring_soon"`
}

// validKeyTypes is the set of accepted key_type values.
var validKeyTypes = map[string]bool{
	keygen.KeyTypeUser: true,
	keygen.KeyTypeTeam: true,
	keygen.KeyTypeSA:   true,
}

// apiKeyToResponse converts a db.APIKey to its API wire representation.
// The key_hash field is intentionally excluded.
func apiKeyToResponse(k *db.APIKey) apiKeyResponse {
	return apiKeyResponse{
		ID:                k.ID,
		KeyHint:           k.KeyHint,
		KeyType:           k.KeyType,
		Name:              k.Name,
		OrgID:             k.OrgID,
		TeamID:            k.TeamID,
		UserID:            k.UserID,
		ServiceAccountID:  k.ServiceAccountID,
		DailyTokenLimit:   k.DailyTokenLimit,
		MonthlyTokenLimit: k.MonthlyTokenLimit,
		RequestsPerMinute: k.RequestsPerMinute,
		RequestsPerDay:    k.RequestsPerDay,
		TokensPerMinute:   k.TokensPerMinute,
		DailyCostLimit:    k.DailyCostLimit,
		MonthlyCostLimit:  k.MonthlyCostLimit,
		ExpiresAt:         db.CanonicalTimestampPtr(k.ExpiresAt),
		LastUsedAt:        db.CanonicalTimestampPtr(k.LastUsedAt),
		CreatedBy:         k.CreatedBy,
		CreatedAt:         db.CanonicalTimestamp(k.CreatedAt),
		UpdatedAt:         db.CanonicalTimestamp(k.UpdatedAt),
	}
}

// errInvalidExpiresAt is returned by normalizeExpiresAt when the supplied
// value cannot be parsed as RFC3339. Its message is sent verbatim as the 400
// response body.
var errInvalidExpiresAt = errors.New("expires_at must be a valid RFC3339 timestamp")

// normalizeExpiresAt validates and canonicalizes a client-supplied expires_at
// value. A nil raw (the field was omitted from the request) returns nil,
// nil — the column is left unchanged. Any non-nil value, including an empty
// string, must parse as RFC3339(Nano); on success it is reformatted into the
// canonical UTC storage format (db.FormatTimestamp) so every stored expiry
// compares correctly as plain TEXT against other canonical timestamps. Past
// dates are accepted — setting expires_at to an already-past time is a valid
// way to revoke a key immediately.
func normalizeExpiresAt(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, *raw)
	if err != nil {
		return nil, errInvalidExpiresAt
	}
	formatted := db.FormatTimestamp(t)
	return &formatted, nil
}

// canSetKeyLimits reports whether the caller is permitted to set rate and
// token limits on the given key. Only org admins and system admins may set
// limits — team admins are never permitted, even on keys scoped to their own
// team, because a team-scoped key (team_key or team-bound sa_key) has no
// distinct owner and a team admin could otherwise raise or remove the limits
// on a key they themselves use.
//
// Human callers (a user key or session key, identified by a non-empty
// caller.UserID) with org_admin or system_admin role may set limits on any
// key in the org.
//
// Machine callers (caller.UserID == "") can only ever be an org-level
// service-account key. The role check above already excludes team-scoped
// sa_keys and team_keys, since auth.KeyInfoFromRecord resolves those to
// team_admin (a team-bound sa_key's role is derived from the owning service
// account's team_id). So once the org_admin check has passed, a machine caller can
// only be an org-scoped sa_key, and no further role/team check is needed
// here. Such a caller may set limits on any other key in the org, but never
// on a key belonging to its own service account and never on itself, so a
// machine caller can never grant itself a higher or unlimited budget.
func canSetKeyLimits(caller *auth.KeyInfo, key *db.APIKey) bool {
	if !auth.HasRole(caller.Role, auth.RoleOrgAdmin) {
		return false
	}
	if caller.UserID != "" {
		return true
	}
	if caller.KeyType != keygen.KeyTypeSA {
		return false
	}
	if key.ServiceAccountID != nil && *key.ServiceAccountID == caller.ServiceAccountID {
		return false
	}
	if key.ID == caller.ID {
		return false
	}
	return true
}

// apiKeyVisibleToCallerKey reports whether the given API key is within the
// visible scope of a machine caller below org_admin, and whether a user caller
// owns it. Everyone sees the keys they own. A machine key of at least
// team_admin level with a team context additionally sees the team keys of that
// team. Another person's user key is never visible, even when it carries the
// caller's team_id. The team keys a person sees through their team admin role
// are decided by Handler.callerSeesKey.
func apiKeyVisibleToCallerKey(key *db.APIKey, caller *auth.KeyInfo) bool {
	if callerOwnsKey(caller, key) {
		return true
	}
	return caller.UserID == "" && auth.HasRole(caller.Role, auth.RoleTeamAdmin) &&
		key.KeyType == keygen.KeyTypeTeam &&
		caller.TeamID != "" && key.TeamID != nil && *key.TeamID == caller.TeamID
}

// callerOwnsKey reports whether key belongs to the caller's user and the caller
// may manage it. A user key bound to a team manages only itself and keys with
// the same team binding, so rotation, update and delete cannot move the owner's
// unbound keys or keys of other teams under it. Session keys, unbound user keys
// and org admins manage all keys of their user.
func callerOwnsKey(caller *auth.KeyInfo, key *db.APIKey) bool {
	if caller.UserID == "" || key.UserID == nil || *key.UserID != caller.UserID {
		return false
	}
	if caller.TeamID == "" || auth.HasRole(caller.Role, auth.RoleOrgAdmin) {
		return true
	}
	return key.TeamID != nil && *key.TeamID == caller.TeamID
}

// callerSeesKey reports whether key is within the visible scope of a caller
// below org_admin: the keys they own, plus the team keys of the teams they
// administer by their team_memberships role (for a person) or of their own
// team (for a machine key, see apiKeyVisibleToCallerKey). When a storage error
// occurs it writes the 500 response and returns ok false.
func (h *Handler) callerSeesKey(c fiber.Ctx, key *db.APIKey, caller *auth.KeyInfo) (visible, ok bool) {
	if apiKeyVisibleToCallerKey(key, caller) {
		return true, true
	}
	if caller.UserID == "" || key.KeyType != keygen.KeyTypeTeam || key.TeamID == nil {
		return false, true
	}
	admin, err := h.administersTeam(c.Context(), caller, *key.TeamID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "key visibility: check team admin", slog.String("key_id", key.ID), slog.String("error", err.Error()))
		_ = apierror.InternalError(c, "failed to verify team membership")
		return false, false
	}
	return admin, true
}

// canRotateAPIKey reports whether the caller may rotate the given key based on
// the key and caller alone. Rotation returns the new plaintext, so it is
// narrower than visibility. org_admin and above may rotate keys that carry no
// user owner (team keys, service-account keys) and their own keys; a key owned
// by another user is decided by Handler.canRotateKey, which also checks the
// owner's standing in the org and the caller's team admin role. A machine
// caller (a team_key or a team-bound sa_key, both resolved to team_admin) may
// additionally rotate the team keys of its own team, which never raises its
// privilege. A member never qualifies. Other users' keys and service-account
// keys are never rotatable below org_admin, even when they carry the caller's
// team_id.
func canRotateAPIKey(caller *auth.KeyInfo, key *db.APIKey) bool {
	if callerOwnsKey(caller, key) {
		return true
	}
	if auth.HasRole(caller.Role, auth.RoleOrgAdmin) {
		return key.UserID == nil
	}
	return caller.UserID == "" && auth.HasRole(caller.Role, auth.RoleTeamAdmin) &&
		key.KeyType == keygen.KeyTypeTeam &&
		caller.TeamID != "" && key.TeamID != nil && *key.TeamID == caller.TeamID
}

// canRotateKey reports whether the caller may rotate the given key. System
// admins may rotate any key. Otherwise canRotateAPIKey decides, and an
// org_admin caller may additionally rotate a key owned by another user only
// when that user holds a membership in the key's org, is not a system admin,
// and holds a strictly lower org role than the caller, and, because rotation
// issues a new credential for that user, has no membership in any other
// non-deleted org. A non-nil error reports a storage failure.
//
// Unlike authorizeKeyOwner there is no fallback for an owner who has left the
// org: rotation hands out a fresh working credential for that user, and an
// owner without a membership here must not receive one from this org's admins.
func (h *Handler) canRotateKey(ctx context.Context, caller *auth.KeyInfo, key *db.APIKey) (bool, error) {
	if auth.HasRole(caller.Role, auth.RoleSystemAdmin) || canRotateAPIKey(caller, key) {
		return true, nil
	}
	if key.KeyType == keygen.KeyTypeTeam && key.TeamID != nil && key.UserID == nil {
		admin, err := h.administersTeam(ctx, caller, *key.TeamID)
		if err != nil {
			return false, err
		}
		if admin {
			return true, nil
		}
	}
	if !auth.HasRole(caller.Role, auth.RoleOrgAdmin) || key.UserID == nil {
		return false, nil
	}
	status, _, err := h.canActOnUser(ctx, caller, key.OrgID, *key.UserID, true)
	if err != nil {
		return false, err
	}
	return status == 0, nil
}

// authorizeKeyOwner applies the owner-standing rule to org_admin callers that
// are not system admins and act on a key owned by another user: the owner must
// hold a membership in the key's org, must not be a system admin, and must hold
// a strictly lower org role than the caller. Keys without a user owner, the
// caller's own keys, keys whose owner no longer has a membership in the org
// (unless the owner is a system admin), system admin callers and callers below
// org_admin (whose scope is checked separately) return status 0. A non-nil err reports a
// storage failure.
func (h *Handler) authorizeKeyOwner(ctx context.Context, caller *auth.KeyInfo, key *db.APIKey) (int, string, error) {
	if !auth.HasRole(caller.Role, auth.RoleOrgAdmin) || auth.HasRole(caller.Role, auth.RoleSystemAdmin) {
		return 0, "", nil
	}
	if key.UserID == nil || (caller.UserID != "" && *key.UserID == caller.UserID) {
		return 0, "", nil
	}
	status, msg, err := h.canActOnUser(ctx, caller, key.OrgID, *key.UserID, false)
	if err != nil || status != fiber.StatusNotFound {
		return status, msg, err
	}
	// The owner no longer holds a membership in the org, so they carry no org
	// role to protect and the key may still be updated or removed. A system
	// admin's keys stay protected regardless of membership.
	owner, err := h.DB.GetUser(ctx, *key.UserID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return 0, "", nil
		}
		return 0, "", err
	}
	if owner.IsSystemAdmin {
		return fiber.StatusForbidden, "insufficient permissions", nil
	}
	return 0, "", nil
}

// CreateAPIKey handles POST /api/v1/orgs/:org_id/keys.
// Org admins and system admins may create any key type.
// Members may only create user_key for themselves (user_id is forced to their own ID).
// A user_key for another user requires that user to hold a membership in the
// org; for non-system-admin callers the target must also not be a system admin,
// must hold a strictly lower org role than the caller, and must hold no
// membership in any other non-deleted org.
// The plaintext key is returned exactly once in the response body.
//
// @Summary      Create an API key
// @Description  Creates a new API key for the organization. Members may only create user keys for themselves. Rate and token limit fields may only be set by org admins or system admins; non-admin callers must omit or zero these fields. expires_at, when set, must be a valid RFC3339 timestamp; it is stored normalized to UTC. The plaintext key is returned exactly once.
// @Tags         keys
// @Accept       json
// @Produce      json
// @Param        org_id  path      string               true  "Organization ID"
// @Param        body    body      createAPIKeyRequest  true  "API key parameters"
// @Success      201     {object}  createAPIKeyResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/keys [post]
func (h *Handler) CreateAPIKey(c fiber.Ctx) error {
	orgID := c.Params("org_id")

	keyInfo, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}

	if keyInfo.UserID == "" {
		return apierror.BadRequest(c, "keys can only be created by user keys")
	}

	var req createAPIKeyRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	for _, id := range []**string{&req.UserID, &req.TeamID, &req.ServiceAccountID} {
		if *id != nil && **id == "" {
			*id = nil
		}
	}

	if req.Name == "" {
		return apierror.BadRequest(c, "name is required")
	}
	if !validKeyTypes[req.KeyType] {
		return apierror.BadRequest(c, "key_type must be one of: user_key, team_key, sa_key")
	}
	if tokensPerMinuteTooLarge(&req.TokensPerMinute) {
		return apierror.BadRequest(c, errTokensPerMinuteTooLarge)
	}
	if req.DailyTokenLimit < 0 || req.MonthlyTokenLimit < 0 || req.RequestsPerMinute < 0 || req.RequestsPerDay < 0 || req.TokensPerMinute < 0 {
		return apierror.BadRequest(c, "limit fields must be >= 0")
	}
	costLimits, sent, err := parseCostLimits(c, req.DailyCostLimit, req.MonthlyCostLimit)
	if sent {
		return err
	}
	normalizedExpiresAt, err := normalizeExpiresAt(req.ExpiresAt)
	if err != nil {
		return apierror.BadRequest(c, err.Error())
	}
	req.ExpiresAt = normalizedExpiresAt

	// Members may only create user_key for themselves.
	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		if req.KeyType != keygen.KeyTypeUser {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "you can only create user keys")
		}
		req.UserID = &keyInfo.UserID

		// Only org admins and system admins may set key limits at creation.
		// A non-admin who mints their own key must not be able to grant
		// themselves a higher (or unlimited) budget than an admin assigned.
		if req.DailyTokenLimit != 0 || req.MonthlyTokenLimit != 0 || req.RequestsPerMinute != 0 || req.RequestsPerDay != 0 || req.TokensPerMinute != 0 ||
			costLimits.setsNonZero() {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "only administrators can set key limits")
		}
	}
	if _, sent, err := h.rejectUnlicensedCostLimits(c, costLimits, nil, ""); sent {
		return err
	}

	switch req.KeyType {
	case keygen.KeyTypeUser:
		if req.UserID == nil || *req.UserID == "" {
			return apierror.BadRequest(c, "user_id is required for user_key")
		}
		if req.ServiceAccountID != nil && *req.ServiceAccountID != "" {
			return apierror.BadRequest(c, "service_account_id must not be set for user_key")
		}
	case keygen.KeyTypeTeam:
		if req.TeamID == nil || *req.TeamID == "" {
			return apierror.BadRequest(c, "team_id is required for team_key")
		}
		if req.UserID != nil && *req.UserID != "" {
			return apierror.BadRequest(c, "user_id must not be set for team_key")
		}
		if req.ServiceAccountID != nil && *req.ServiceAccountID != "" {
			return apierror.BadRequest(c, "service_account_id must not be set for team_key")
		}
	case keygen.KeyTypeSA:
		if req.ServiceAccountID == nil || *req.ServiceAccountID == "" {
			return apierror.BadRequest(c, "service_account_id is required for sa_key")
		}
		if req.UserID != nil && *req.UserID != "" {
			return apierror.BadRequest(c, "user_id must not be set for sa_key")
		}
		if req.TeamID != nil && *req.TeamID != "" {
			return apierror.BadRequest(c, "team_id must not be set for sa_key")
		}
	}

	ctx := c.Context()

	// Verify referenced team belongs to this org.
	if req.TeamID != nil && *req.TeamID != "" {
		team, err := h.DB.GetTeam(ctx, *req.TeamID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return apierror.BadRequest(c, "team not found")
			}
			h.Log.ErrorContext(ctx, "create api key: get team", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to validate team")
		}
		if team.OrgID != orgID {
			return apierror.BadRequest(c, "team not found")
		}
	}

	// Verify referenced user exists and belongs to this org.
	if req.UserID != nil && *req.UserID != "" {
		if _, err := h.DB.GetUser(ctx, *req.UserID); err != nil {
			if errors.Is(err, db.ErrNotFound) {
				if !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) {
					// Same response as a missing membership so callers cannot
					// probe which user IDs exist in other orgs.
					return apierror.BadRequest(c, "user is not a member of this organization")
				}
				return apierror.BadRequest(c, "user not found")
			}
			h.Log.ErrorContext(ctx, "create api key: get user", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to validate user")
		}
		// System admin callers keep the broad check: GetUserOrgRole also accepts
		// a target that is a system admin without a membership row, so they can
		// issue keys for themselves in any org. Other callers need a real
		// membership row for the target, and the rank rules below.
		var memberErr error
		if auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) {
			_, memberErr = h.DB.GetUserOrgRole(ctx, *req.UserID, orgID)
		} else {
			_, memberErr = h.DB.GetOrgMembershipRole(ctx, *req.UserID, orgID)
		}
		if err := memberErr; err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return apierror.BadRequest(c, "user is not a member of this organization")
			}
			h.Log.ErrorContext(ctx, "create api key: verify user org membership", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to validate user")
		}
		if req.KeyType == keygen.KeyTypeUser && (keyInfo.UserID == "" || *req.UserID != keyInfo.UserID) {
			status, msg, err := h.canActOnUser(ctx, keyInfo, orgID, *req.UserID, true)
			if err != nil {
				h.Log.ErrorContext(ctx, "create api key: authorize target user", slog.String("error", err.Error()))
				return apierror.InternalError(c, "failed to validate user")
			}
			if status != 0 {
				return apierror.Send(c, status, "forbidden", msg)
			}
		}
	}

	// Verify team membership when a team_id is specified.
	// org_admin and system_admin can create keys for any team in the org.
	// member and team_admin must be a member of the specified team.
	if req.TeamID != nil && *req.TeamID != "" && !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		callerID := keyInfo.UserID
		if callerID == "" {
			callerID = keyInfo.ServiceAccountID
		}
		if callerID != "" {
			isMember, err := h.DB.IsTeamMember(ctx, callerID, *req.TeamID)
			if err != nil {
				h.Log.ErrorContext(ctx, "create api key: check team membership", slog.String("error", err.Error()))
				return apierror.InternalError(c, "failed to validate team membership")
			}
			if !isMember {
				return apierror.Send(c, fiber.StatusForbidden, "forbidden", "you are not a member of the specified team")
			}
		}
	}

	// A team-bound user key requires its owner to be a member of that team, for
	// every caller role, so a key can never carry team access its owner lacks.
	if req.KeyType == keygen.KeyTypeUser && req.UserID != nil && *req.UserID != "" &&
		req.TeamID != nil && *req.TeamID != "" {
		isMember, err := h.DB.IsTeamMember(ctx, *req.UserID, *req.TeamID)
		if err != nil {
			h.Log.ErrorContext(ctx, "create api key: check key owner team membership", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to validate team membership")
		}
		if !isMember {
			return apierror.BadRequest(c, "user is not a member of the specified team")
		}
	}

	// Verify referenced service account belongs to this org.
	if req.ServiceAccountID != nil && *req.ServiceAccountID != "" {
		sa, err := h.DB.GetServiceAccount(ctx, *req.ServiceAccountID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return apierror.BadRequest(c, "service account not found")
			}
			h.Log.ErrorContext(ctx, "create api key: get service account", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to validate service account")
		}
		if sa.OrgID != orgID {
			return apierror.BadRequest(c, "service account not found")
		}
		if status, msg, err := h.checkServiceAccountTeam(ctx, sa); err != nil {
			h.Log.ErrorContext(ctx, "create api key: get service account team", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to validate service account")
		} else if status != 0 {
			return apierror.Send(c, status, "bad_request", msg)
		}
	}

	plaintextKey, err := keygen.Generate(req.KeyType)
	if err != nil {
		h.Log.ErrorContext(ctx, "create api key: generate", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to generate key")
	}

	keyHash := keygen.Hash(plaintextKey, h.HMACSecret)
	keyHint := keygen.Hint(plaintextKey)

	// A user key that a user issues for themselves with a non-session key may
	// be at most as capable as the issuing key: it inherits the team binding,
	// limits, budget and both allowlists and does not outlive it. A session key
	// stands for the whole user, so a key created from a login session is
	// unrestricted as before, and system admins are exempt like sessions. Admins issuing keys for other users are not
	// affected.
	selfIssued := req.KeyType == keygen.KeyTypeUser && req.UserID != nil && *req.UserID == keyInfo.UserID &&
		keyInfo.KeyType != keygen.KeyTypeSession && !auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin) && keyInfo.ID != ""
	createKey := h.DB.CreateAPIKey
	if selfIssued {
		createKey = func(ctx context.Context, p db.CreateAPIKeyParams) (*db.APIKey, error) {
			return h.DB.CreateSelfIssuedKey(ctx, keyInfo.ID, p)
		}
	}
	apiKey, err := createKey(ctx, db.CreateAPIKeyParams{
		KeyHash:           keyHash,
		KeyHint:           keyHint,
		KeyType:           req.KeyType,
		Name:              req.Name,
		OrgID:             orgID,
		TeamID:            req.TeamID,
		UserID:            req.UserID,
		ServiceAccountID:  req.ServiceAccountID,
		DailyTokenLimit:   req.DailyTokenLimit,
		MonthlyTokenLimit: req.MonthlyTokenLimit,
		RequestsPerMinute: req.RequestsPerMinute,
		RequestsPerDay:    req.RequestsPerDay,
		TokensPerMinute:   req.TokensPerMinute,
		DailyCostLimit:    costLimits.dailyValue(),
		MonthlyCostLimit:  costLimits.monthlyValue(),
		ExpiresAt:         req.ExpiresAt,
		CreatedBy:         keyInfo.UserID,
	})
	if err != nil {
		if errors.Is(err, db.ErrNotFound) && selfIssued {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "the issuing key is no longer valid")
		}
		if errors.Is(err, db.ErrIssuerExpired) {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "the issuing key has expired")
		}
		if errors.Is(err, db.ErrScopeExceeded) {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "a key can only be issued for the team of the issuing key")
		}
		h.Log.ErrorContext(ctx, "create api key: db insert", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to create api key")
	}
	skipKeyCache := false
	if selfIssued {
		// The new key carries copied allowlists: load them before the key can
		// authenticate, and skip the cache write if that fails (fail closed;
		// the next periodic reload caches the key).
		if accessErr := errors.Join(
			h.reloadAccessCache(ctx),
			h.reloadMCPAccessCache(ctx, MCPAccessRefreshScope{KeyID: apiKey.ID}),
		); accessErr != nil {
			h.Log.LogAttrs(ctx, slog.LevelWarn, "create api key: access cache reload failed, not caching new key",
				slog.String("key_id", apiKey.ID), slog.String("error", accessErr.Error()))
			skipKeyCache = true
		}
		h.publishAccessInvalidation(ctx)
	}

	// Populate the cache from a fresh read of the key with its full org, team,
	// and per-user membership limits resolved via JOIN, so the key is subject
	// to its complete limit hierarchy from the very first request instead of
	// waiting for the next periodic cache reload. A lookup or mapping failure
	// is logged and the cache write is skipped rather than failing the
	// request — the key was already created, and the next reload (at most
	// 30s later) will pick it up.
	rec, err := h.DB.LoadActiveKey(ctx, apiKey.ID)
	if skipKeyCache {
		rec = nil
	} else if err != nil {
		h.Log.ErrorContext(ctx, "create api key: load for cache", slog.String("error", err.Error()))
	} else if !auth.Cacheable(*rec) {
		h.Log.LogAttrs(ctx, slog.LevelWarn, "create api key: skipping non-cacheable key",
			slog.String("key_id", rec.ID),
			slog.String("key_type", rec.KeyType),
		)
	} else {
		ki, ok := auth.KeyInfoFromRecord(*rec)
		if !ok {
			h.Log.LogAttrs(ctx, slog.LevelWarn, "create api key: could not resolve a definite role, defaulting to member",
				slog.String("key_type", rec.KeyType),
				slog.String("key_id", rec.ID),
			)
		}
		h.KeyCache.Set(rec.KeyHash, ki)
	}
	// A key created here has no key-level model or MCP allowlists (those are
	// set through separate endpoints afterwards), so peers may admit it as soon
	// as they load it without breaking the fail-closed rule. A self-issued key
	// carries copied allowlists; a peer's key reload refreshes its allowlist
	// caches before it installs the key (see auth.Reloader.SetBeforeCommit), so
	// it cannot admit the key ahead of them.
	h.publishKeyReload("create api key")

	resp := createAPIKeyResponse{
		ID:                apiKey.ID,
		Key:               plaintextKey,
		KeyHint:           apiKey.KeyHint,
		KeyType:           apiKey.KeyType,
		Name:              apiKey.Name,
		OrgID:             apiKey.OrgID,
		TeamID:            apiKey.TeamID,
		UserID:            apiKey.UserID,
		ServiceAccountID:  apiKey.ServiceAccountID,
		DailyTokenLimit:   apiKey.DailyTokenLimit,
		MonthlyTokenLimit: apiKey.MonthlyTokenLimit,
		RequestsPerMinute: apiKey.RequestsPerMinute,
		RequestsPerDay:    apiKey.RequestsPerDay,
		TokensPerMinute:   apiKey.TokensPerMinute,
		DailyCostLimit:    apiKey.DailyCostLimit,
		MonthlyCostLimit:  apiKey.MonthlyCostLimit,
		ExpiresAt:         db.CanonicalTimestampPtr(apiKey.ExpiresAt),
		CreatedBy:         apiKey.CreatedBy,
		CreatedAt:         db.CanonicalTimestamp(apiKey.CreatedAt),
		UpdatedAt:         db.CanonicalTimestamp(apiKey.UpdatedAt),
	}
	return c.Status(fiber.StatusCreated).JSON(resp)
}

// GetAPIKey handles GET /api/v1/orgs/:org_id/keys/:key_id.
// Org admins see any key in the org. Team admins see the team keys of the teams
// they administer and keys owned by themselves. Members see only their own keys.
// Returns 404 if the key belongs to a different org or the caller lacks access.
//
// @Summary      Get an API key
// @Description  Returns a single API key. Visibility is scoped by role: org admins see all keys, team admins see their team keys and their own keys, members see only their own.
// @Tags         keys
// @Produce      json
// @Param        org_id  path      string  true  "Organization ID"
// @Param        key_id  path      string  true  "API key ID"
// @Success      200     {object}  apiKeyResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/keys/{key_id} [get]
func (h *Handler) GetAPIKey(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	keyID := c.Params("key_id")

	keyInfo, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}

	apiKey, err := h.DB.GetAPIKey(c.Context(), keyID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "api key not found")
		}
		h.Log.ErrorContext(c.Context(), "get api key", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get api key")
	}
	if apiKey.OrgID != orgID {
		return apierror.NotFound(c, "api key not found")
	}

	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		visible, ok := h.callerSeesKey(c, apiKey, keyInfo)
		if !ok {
			return nil
		}
		if !visible {
			return apierror.NotFound(c, "api key not found")
		}
	}

	return c.JSON(apiKeyToResponse(apiKey))
}

// ListAPIKeys handles GET /api/v1/orgs/:org_id/keys.
// Org admins see all keys in the org. Team admins see the team keys of the teams
// they administer plus their own keys. Members see only their own keys.
// Accepts query parameters: limit, cursor, and include_deleted=true (system admin only).
//
// @Summary      List API keys
// @Description  Returns a cursor-paginated list of API keys. Scope is filtered by role.
// @Tags         keys
// @Produce      json
// @Param        org_id           path      string  true   "Organization ID"
// @Param        limit            query     int     false  "Page size (default 20, max 100)"
// @Param        cursor           query     string  false  "Pagination cursor (UUIDv7 of the last seen key)"
// @Param        include_deleted  query     bool    false  "Include soft-deleted keys (system admin only)"
// @Param        summary          query     bool    false  "Include aggregate counts over the whole visible scope"
// @Success      200              {object}  paginatedAPIKeysResponse
// @Failure      400              {object}  swaggerErrorResponse
// @Failure      401              {object}  swaggerErrorResponse
// @Failure      403              {object}  swaggerErrorResponse
// @Failure      500              {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/keys [get]
func (h *Handler) ListAPIKeys(c fiber.Ctx) error {
	orgID := c.Params("org_id")

	keyInfo, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}

	p, err := parsePagination(c)
	if err != nil {
		return apierror.BadRequest(c, err.Error())
	}
	includeDeleted := c.Query("include_deleted") == "true" && auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin)

	// Determine scope filters based on role.
	var filterUserID string
	var filterTeamIDs []string
	switch {
	case auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin):
		// org_admin sees all keys — no additional filter.
	case keyInfo.UserID != "":
		// A person sees their own keys plus the team keys of the teams they
		// administer by their team_memberships role.
		filterUserID = keyInfo.UserID
		adminTeams, err := h.adminTeamIDs(c.Context(), keyInfo, orgID)
		if err != nil {
			h.Log.ErrorContext(c.Context(), "list api keys: list admin teams", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to list api keys")
		}
		filterTeamIDs = adminTeams
	case auth.HasRole(keyInfo.Role, auth.RoleTeamAdmin) && keyInfo.TeamID != "":
		// A team-scoped machine key (team key or team-bound service account)
		// sees the team keys of its own team and nothing else.
		filterTeamIDs = []string{keyInfo.TeamID}
	}

	// Fail closed: below org_admin, the caller must always end up scoped by
	// some identifier of their own. A caller with neither filter — e.g. a
	// session key with no team context and no UserID, or any key whose identity
	// could not be resolved — would otherwise hit ListAPIKeys with both filters
	// empty, and an empty filter means "no filter" at the DB layer, returning
	// every key in the org.
	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) && filterUserID == "" && len(filterTeamIDs) == 0 {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient scope to list keys")
	}

	keys, err := h.DB.ListAPIKeys(c.Context(), orgID, filterUserID, filterTeamIDs, p.Cursor, p.Limit+1, includeDeleted)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "list api keys", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list api keys")
	}

	hasMore := len(keys) > p.Limit
	if hasMore {
		keys = keys[:p.Limit]
	}

	resp := paginatedAPIKeysResponse{
		Data:    make([]apiKeyResponse, len(keys)),
		HasMore: hasMore,
	}
	for i := range keys {
		resp.Data[i] = apiKeyToResponse(&keys[i])
	}
	if hasMore && len(keys) > 0 {
		resp.Cursor = keys[len(keys)-1].ID
	}
	if wantsSummary(c) {
		summary, err := h.DB.SummarizeAPIKeys(c.Context(), orgID, filterUserID, filterTeamIDs, includeDeleted)
		if err != nil {
			h.Log.ErrorContext(c.Context(), "summarize api keys", slog.String("error", err.Error()))
		} else {
			resp.Summary = &apiKeysSummaryResponse{Total: summary.Total, Active: summary.Active, ExpiringSoon: summary.ExpiringSoon}
		}
	}
	return c.JSON(resp)
}

// UpdateAPIKey handles PATCH /api/v1/orgs/:org_id/keys/:key_id.
// Org admins may update any org-level key and any key owned by themselves or by
// a lower-ranked non-system-admin member; keys of system admins and peer org
// admins are refused (403). Team admins may update the team keys of their team
// or keys owned by themselves. Members may only update their own keys.
// Only name, limits, and expires_at are updatable. Rate and token limit fields
// may only be changed by org admins and system admins — see canSetKeyLimits
// for the exact rule, including the restriction that an org-level
// service-account caller can never change its own limits or those of another
// key belonging to the same service account.
// Returns 404 if the key belongs to a different org or the caller lacks access.
//
// @Summary      Update an API key
// @Description  Updates name, rate limits, token limits, or expiry of an API key. Only provided fields are changed. Rate and token limit fields may only be changed by org admins or system admins — team admins can never change them, even on keys scoped to their own team. A machine caller (org-level service-account key) may set limits on other keys in the org but never on its own key or another key belonging to the same service account. Submitting a limit value unchanged from the current stored value is always allowed. expires_at, when set, must be a valid RFC3339 timestamp (including in the past, to revoke a key immediately) and is stored normalized to UTC.
// @Tags         keys
// @Accept       json
// @Produce      json
// @Param        org_id  path      string               true  "Organization ID"
// @Param        key_id  path      string               true  "API key ID"
// @Param        body    body      updateAPIKeyRequest  true  "Fields to update"
// @Success      200     {object}  apiKeyResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/keys/{key_id} [patch]
func (h *Handler) UpdateAPIKey(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	keyID := c.Params("key_id")

	keyInfo, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}

	existing, err := h.DB.GetAPIKey(c.Context(), keyID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "api key not found")
		}
		h.Log.ErrorContext(c.Context(), "update api key: get", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get api key")
	}
	if existing.OrgID != orgID {
		return apierror.NotFound(c, "api key not found")
	}

	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		visible, ok := h.callerSeesKey(c, existing, keyInfo)
		if !ok {
			return nil
		}
		if !visible {
			return apierror.NotFound(c, "api key not found")
		}
	}

	if status, msg, err := h.authorizeKeyOwner(c.Context(), keyInfo, existing); err != nil {
		h.Log.ErrorContext(c.Context(), "update api key: authorize owner", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to verify key owner")
	} else if status != 0 {
		return apierror.Send(c, status, "forbidden", msg)
	}

	var req updateAPIKeyRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	if req.DailyTokenLimit != nil && *req.DailyTokenLimit < 0 {
		return apierror.BadRequest(c, "daily_token_limit must be >= 0")
	}
	if req.MonthlyTokenLimit != nil && *req.MonthlyTokenLimit < 0 {
		return apierror.BadRequest(c, "monthly_token_limit must be >= 0")
	}
	if req.RequestsPerMinute != nil && *req.RequestsPerMinute < 0 {
		return apierror.BadRequest(c, "requests_per_minute must be >= 0")
	}
	if req.RequestsPerDay != nil && *req.RequestsPerDay < 0 {
		return apierror.BadRequest(c, "requests_per_day must be >= 0")
	}
	if req.TokensPerMinute != nil && *req.TokensPerMinute < 0 {
		return apierror.BadRequest(c, "tokens_per_minute must be >= 0")
	}
	if tokensPerMinuteTooLarge(req.TokensPerMinute) {
		return apierror.BadRequest(c, errTokensPerMinuteTooLarge)
	}
	costLimits, sent, err := parseCostLimits(c, req.DailyCostLimit, req.MonthlyCostLimit)
	if sent {
		return err
	}
	normalizedExpiresAt, err := normalizeExpiresAt(req.ExpiresAt)
	if err != nil {
		return apierror.BadRequest(c, err.Error())
	}
	req.ExpiresAt = normalizedExpiresAt

	// Below org_admin an expiry may only be shortened or kept: a key issued
	// with an expiry, such as one capped by the key that issued it, must not
	// be extended by its holder. (The field cannot be cleared, only replaced.)
	if req.ExpiresAt != nil && existing.ExpiresAt != nil && !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		current, curErr := db.ParseStoredTimestamp(*existing.ExpiresAt)
		requested, reqErr := db.ParseStoredTimestamp(*req.ExpiresAt)
		if curErr != nil || reqErr != nil {
			return apierror.BadRequest(c, "invalid expires_at")
		}
		if requested.After(current) {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "only administrators can extend a key's expiry")
		}
	}

	// Only admins (see canSetKeyLimits) may change a limit field's stored
	// value. Submitting the unchanged value back is always allowed so
	// idempotent clients that round-trip the full resource do not break.
	limitChanged := (req.DailyTokenLimit != nil && *req.DailyTokenLimit != existing.DailyTokenLimit) ||
		(req.MonthlyTokenLimit != nil && *req.MonthlyTokenLimit != existing.MonthlyTokenLimit) ||
		(req.RequestsPerMinute != nil && *req.RequestsPerMinute != existing.RequestsPerMinute) ||
		(req.RequestsPerDay != nil && *req.RequestsPerDay != existing.RequestsPerDay) ||
		(req.TokensPerMinute != nil && *req.TokensPerMinute != existing.TokensPerMinute) ||
		costLimits.differsFrom(existing.DailyCostLimit, existing.MonthlyCostLimit)
	if limitChanged && !canSetKeyLimits(keyInfo, existing) {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "only administrators can set key limits")
	}
	if !canSetKeyLimits(keyInfo, existing) {
		// The caller may not set limits at all. Even though limitChanged is
		// false here (the 403 above would otherwise have fired), the request
		// may still carry the current, unchanged limit values. Drop them
		// before building the DB params so this write can never clobber a
		// concurrent admin's limit change with a stale value the caller
		// merely echoed back — a nil pointer means "leave this column alone".
		req.DailyTokenLimit = nil
		req.MonthlyTokenLimit = nil
		req.RequestsPerMinute = nil
		req.RequestsPerDay = nil
		req.TokensPerMinute = nil
		costLimits = costLimitChange{}
	}
	storedCost := func() (money.Micros, money.Micros, error) {
		return existing.DailyCostLimit, existing.MonthlyCostLimit, nil
	}
	costLimits, sent, err = h.rejectUnlicensedCostLimits(c, costLimits, storedCost, "api key not found")
	if sent {
		return err
	}

	apiKey, err := h.DB.UpdateAPIKey(c.Context(), existing.ID, db.UpdateAPIKeyParams{
		Name:              req.Name,
		DailyTokenLimit:   req.DailyTokenLimit,
		MonthlyTokenLimit: req.MonthlyTokenLimit,
		RequestsPerMinute: req.RequestsPerMinute,
		RequestsPerDay:    req.RequestsPerDay,
		TokensPerMinute:   req.TokensPerMinute,
		DailyCostLimit:    costLimits.Daily,
		MonthlyCostLimit:  costLimits.Monthly,
		ExpiresAt:         req.ExpiresAt,
	})
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "api key not found")
		}
		h.Log.ErrorContext(c.Context(), "update api key", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update api key")
	}

	// Refresh the cache entry from a fresh DB read (with org, team, and
	// per-user membership limits resolved via JOIN), the same approach used
	// by CreateAPIKey, rather than patching the previously cached KeyInfo in
	// place. A patch-in-place cannot re-evaluate Cacheable: if the key's
	// owning user or membership state changed since it was last cached, a
	// Get/modify/Set sequence would keep a key cached that should have been
	// evicted. LoadActiveKey excludes expired keys, so a request that just
	// patched expires_at into the past gets db.ErrNotFound here instead of a
	// record — that case evicts the existing cache entry (and publishes a
	// Redis invalidation, same as DeleteAPIKey) directly rather than falling
	// into the generic error-log branch below, so the key dies immediately
	// instead of staying usable until the next periodic reload. Any other
	// lookup or mapping failure is logged and the cache is left as-is rather
	// than failing the request — the update itself already succeeded, and
	// the next periodic reload (at most 30s later) will reconcile the cache
	// regardless.
	var written []string // hashes of the entries written to the cache below
	reload, cached := h.refreshKeyCache(c.Context(), existing.ID, existing.KeyHash)
	if cached {
		written = append(written, existing.KeyHash)
	}

	// A change to a token or cost limit was also written to the other active
	// keys of the budget lineage: refresh them as well. One reload is
	// published for the whole request.
	if req.DailyTokenLimit != nil || req.MonthlyTokenLimit != nil || costLimits.Daily != nil || costLimits.Monthly != nil {
		siblings, sibErr := h.DB.ListBudgetLineageKeys(c.Context(), existing.ID)
		if sibErr != nil {
			h.Log.ErrorContext(c.Context(), "update api key: list lineage keys", slog.String("error", sibErr.Error()))
			reload = true
		}
		for i := range siblings {
			again, cached := h.refreshKeyCache(c.Context(), siblings[i].ID, siblings[i].KeyHash)
			if again {
				reload = true
			}
			if cached {
				written = append(written, siblings[i].KeyHash)
			}
		}
	}
	// An entry written above may come from a read that a change of the owner's
	// role has overtaken. A reload that starts now reads the current state; when
	// it fails, the entries are removed instead.
	if reload && !h.refreshKeyCaches(c.Context(), "update api key", auth.KeyInvalidationReload) {
		for _, keyHash := range written {
			h.KeyCache.Delete(keyHash)
		}
	}

	return c.JSON(apiKeyToResponse(apiKey))
}

// refreshKeyCache reloads the cache entry of key id (cached under keyHash)
// from a fresh DB read, or evicts it when the key is no longer active or
// cacheable. Evictions are published to the other instances right away. reload
// reports whether the caller still has to run and publish one key reload,
// cached whether an entry was written to the cache.
func (h *Handler) refreshKeyCache(ctx context.Context, id, keyHash string) (reload, cached bool) {
	rec, err := h.DB.LoadActiveKey(ctx, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			h.KeyCache.Delete(keyHash)
			if h.Redis != nil {
				if pubErr := h.Redis.PublishInvalidation(ctx, voidredis.ChannelKeys, keyHash); pubErr != nil {
					h.Log.LogAttrs(ctx, slog.LevelWarn, "redis: publish key invalidation failed",
						slog.String("error", pubErr.Error()),
					)
				}
			}
		} else {
			h.Log.ErrorContext(ctx, "update api key: load for cache", slog.String("error", err.Error()))
			// The update is committed; peers reload from the database even
			// though the local cache could not be refreshed.
			reload = true
		}
	} else if !auth.Cacheable(*rec) {
		h.Log.LogAttrs(ctx, slog.LevelWarn, "update api key: evicting non-cacheable key",
			slog.String("key_id", rec.ID),
			slog.String("key_type", rec.KeyType),
		)
		h.KeyCache.Delete(rec.KeyHash)
		if h.Redis != nil {
			if pubErr := h.Redis.PublishInvalidation(ctx, voidredis.ChannelKeys, rec.KeyHash); pubErr != nil {
				h.Log.LogAttrs(ctx, slog.LevelWarn, "redis: publish key invalidation failed",
					slog.String("error", pubErr.Error()),
				)
			}
		}
	} else {
		ki, ok := auth.KeyInfoFromRecord(*rec)
		if !ok {
			h.Log.LogAttrs(ctx, slog.LevelWarn, "update api key: could not resolve a definite role, defaulting to member",
				slog.String("key_type", rec.KeyType),
				slog.String("key_id", rec.ID),
			)
		}
		h.KeyCache.Set(rec.KeyHash, ki)
		reload, cached = true, true
	}
	return reload, cached
}

// rotateKeyGracePeriod is the duration an old key remains valid after rotation.
// During this window callers have time to propagate the new key before the old one stops working.
const rotateKeyGracePeriod = 24 * time.Hour

// rotateKeyResponse is returned by RotateAPIKey. It contains metadata for both
// the newly issued key and the old key that is now in its grace period.
type rotateKeyResponse struct {
	NewKey rotatedKeyInfo `json:"new_key"`
	OldKey rotatedKeyInfo `json:"old_key"`
}

// rotatedKeyInfo is a compact key descriptor used inside rotateKeyResponse.
// Key (plaintext) is only set on the new key; it is empty for the old key.
type rotatedKeyInfo struct {
	ID        string  `json:"id"`
	Key       string  `json:"key,omitempty"`
	Hint      string  `json:"hint"`
	ExpiresAt *string `json:"expires_at,omitempty"`
}

// RotateAPIKey handles POST /api/v1/orgs/:org_id/keys/:key_id/rotate.
// It generates a new API key with the same metadata as the existing key and
// sets the old key to expire after a 24-hour grace period. System admins may
// rotate any key. Org admins may rotate org-level keys (team and service-account
// keys), their own keys, and user keys of members whose org role is strictly
// lower than their own, who are not system admins and who belong to no other
// non-deleted org. Members may only rotate their own keys.
//
// @Summary      Rotate an API key
// @Description  Generates a new key with the same metadata as the existing one and shortens the old key's lifetime to a 24-hour grace period. Members may only rotate their own keys.
// @Tags         keys
// @Produce      json
// @Param        org_id  path      string  true  "Organization ID"
// @Param        key_id  path      string  true  "Key ID to rotate"
// @Success      200     {object}  rotateKeyResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/keys/{key_id}/rotate [post]
func (h *Handler) RotateAPIKey(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	keyID := c.Params("key_id")

	keyInfo, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}

	ctx := c.Context()

	existing, err := h.DB.GetAPIKey(ctx, keyID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "api key not found")
		}
		h.Log.ErrorContext(ctx, "rotate api key: get", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get api key")
	}

	if existing.OrgID != orgID {
		return apierror.NotFound(c, "api key not found")
	}

	// Below org_admin, a key outside the caller's visible scope does not exist
	// as far as the caller can tell.
	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		visible, ok := h.callerSeesKey(c, existing, keyInfo)
		if !ok {
			return nil
		}
		if !visible {
			return apierror.NotFound(c, "api key not found")
		}
	}

	// Only user, team, and service account keys can be rotated.
	// Session and invite keys are ephemeral and must not be rotated.
	switch existing.KeyType {
	case keygen.KeyTypeUser, keygen.KeyTypeTeam, keygen.KeyTypeSA:
		// allowed
	default:
		return apierror.BadRequest(c, "only user, team, and service account keys can be rotated")
	}

	// A sa_key can only be rotated while its owning service account still
	// exists and is not soft-deleted — GetServiceAccount filters both cases
	// to ErrNotFound. Without this check, rotating a key whose service
	// account was deleted after the key was minted would mint a brand-new,
	// fully active key for a service account that no longer exists.
	if existing.KeyType == keygen.KeyTypeSA {
		if existing.ServiceAccountID == nil || *existing.ServiceAccountID == "" {
			h.Log.ErrorContext(ctx, "rotate api key: sa_key has no service_account_id", slog.String("key_id", existing.ID))
			return apierror.InternalError(c, "failed to rotate key")
		}
		sa, err := h.DB.GetServiceAccount(ctx, *existing.ServiceAccountID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return apierror.BadRequest(c, "service account not found")
			}
			h.Log.ErrorContext(ctx, "rotate api key: get service account", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to validate service account")
		}
		if status, msg, err := h.checkServiceAccountTeam(ctx, sa); err != nil {
			h.Log.ErrorContext(ctx, "rotate api key: get service account team", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to validate service account")
		} else if status != 0 {
			return apierror.Send(c, status, "bad_request", msg)
		}
	}

	// Members and team admins may only rotate keys within their scope; org_admin may rotate
	// org-level keys and keys of strictly lower-ranked org members; system_admin may rotate any key.
	canRotate, err := h.canRotateKey(ctx, keyInfo, existing)
	if err != nil {
		h.Log.ErrorContext(ctx, "rotate api key: authorize owner", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to rotate key")
	}
	if !canRotate {
		return apierror.Send(c, fiber.StatusForbidden, "forbidden", "you can only rotate keys within your scope")
	}

	// The replacement copies team_id, so a team-bound user or session key may
	// only be rotated while its team exists and its owner is still a member.
	// Otherwise the loader would refuse the replacement and the rotation would
	// leave the caller with a dead key.
	if (existing.KeyType == keygen.KeyTypeUser || existing.KeyType == keygen.KeyTypeSession) &&
		existing.TeamID != nil && *existing.TeamID != "" {
		teamBoundOK := false
		if _, err := h.DB.GetTeam(ctx, *existing.TeamID); err == nil {
			teamBoundOK = existing.UserID != nil
			if teamBoundOK {
				teamBoundOK, err = h.DB.IsTeamMember(ctx, *existing.UserID, *existing.TeamID)
			}
			if err != nil {
				h.Log.ErrorContext(ctx, "rotate api key: check team membership", slog.String("error", err.Error()))
				return apierror.InternalError(c, "failed to rotate key")
			}
		} else if !errors.Is(err, db.ErrNotFound) {
			h.Log.ErrorContext(ctx, "rotate api key: get team", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to rotate key")
		}
		if !teamBoundOK {
			return apierror.Conflict(c, "the key's owner is no longer a member of its team; create a new key instead")
		}
	}

	plaintextKey, err := keygen.Generate(existing.KeyType)
	if err != nil {
		h.Log.ErrorContext(ctx, "rotate api key: generate", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to generate key")
	}

	keyHash := keygen.Hash(plaintextKey, h.HMACSecret)
	keyHint := keygen.Hint(plaintextKey)
	rotatedName := strings.TrimSuffix(existing.Name, " (rotated)") + " (rotated)"

	// Set the old key to expire after the grace period. If it already has an
	// expiry that is sooner than the grace period deadline, keep that shorter
	// expiry. existing.ExpiresAt may be stored in a non-canonical RFC3339
	// variant (e.g. a numeric UTC offset instead of Z); normalize it here so
	// both the retained old-key expiry and the new key's copied expiry below
	// are always written in canonical form.
	graceDeadline := time.Now().UTC().Add(rotateKeyGracePeriod)
	oldExpiresAt := db.FormatTimestamp(graceDeadline)
	if existing.ExpiresAt != nil {
		if t, parseErr := time.Parse(time.RFC3339, *existing.ExpiresAt); parseErr == nil {
			canonical := db.FormatTimestamp(t)
			existing.ExpiresAt = &canonical
			if t.Before(graceDeadline) {
				oldExpiresAt = canonical
			}
		}
	}

	// Machine callers (team_key, sa_key) have no user ID, and created_by is a
	// NOT NULL foreign key to users, so the rotated key keeps its original creator.
	rotatedCreatedBy := keyInfo.UserID
	if rotatedCreatedBy == "" {
		rotatedCreatedBy = existing.CreatedBy
	}

	owners := ownersForKeyType(existing)

	// INSERT the new key and UPDATE the old key's expiry atomically so that a
	// crash between the two writes cannot leave both keys permanently valid.
	rotated, err := h.DB.RotateKeyTx(ctx, existing.ID, oldExpiresAt, db.CreateAPIKeyParams{
		KeyHash:           keyHash,
		KeyHint:           keyHint,
		KeyType:           existing.KeyType,
		Name:              rotatedName,
		OrgID:             existing.OrgID,
		TeamID:            owners.teamID,
		UserID:            owners.userID,
		ServiceAccountID:  owners.serviceAccountID,
		DailyTokenLimit:   existing.DailyTokenLimit,
		MonthlyTokenLimit: existing.MonthlyTokenLimit,
		RequestsPerMinute: existing.RequestsPerMinute,
		RequestsPerDay:    existing.RequestsPerDay,
		TokensPerMinute:   existing.TokensPerMinute,
		DailyCostLimit:    existing.DailyCostLimit,
		MonthlyCostLimit:  existing.MonthlyCostLimit,
		ExpiresAt:         existing.ExpiresAt,
		CreatedBy:         rotatedCreatedBy,
	})
	if err != nil {
		h.Log.ErrorContext(ctx, "rotate api key: rotate tx", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to rotate key")
	}
	newKey := rotated.NewKey
	updatedOld := rotated.OldKey

	// RotateKeyTx copied the old key's key-level model and MCP allowlists to the
	// new key. Reload the access caches before the new key becomes cacheable so
	// it is never admitted without its allowlist (a missing key-level allowlist
	// means unrestricted). If either reload fails the new key is not written to
	// the key cache at all (fail closed); the next periodic reload caches it.
	// The Redis ChannelAccess message only makes peers reload model access; MCP
	// access on peers converges on their periodic refresh.
	accessErr := errors.Join(
		h.reloadAccessCache(ctx),
		h.reloadMCPAccessCache(ctx, MCPAccessRefreshScope{KeyID: newKey.ID}),
	)
	h.publishAccessInvalidation(ctx)

	// Populate the cache from a fresh read of the new key with its full org,
	// team, and per-user membership limits resolved via JOIN — the same
	// approach used by CreateAPIKey — so the rotated key is subject to its
	// complete limit hierarchy immediately. A lookup or mapping failure is
	// logged and the cache write is skipped rather than failing the request;
	// the next periodic reload (at most 30s later) will pick it up.
	if accessErr != nil {
		h.Log.LogAttrs(ctx, slog.LevelWarn, "rotate api key: access cache reload failed, not caching new key",
			slog.String("key_id", newKey.ID),
			slog.String("error", accessErr.Error()),
		)
	} else if newRec, err := h.DB.LoadActiveKey(ctx, newKey.ID); err != nil {
		h.Log.ErrorContext(ctx, "rotate api key: load for cache", slog.String("error", err.Error()))
	} else if !auth.Cacheable(*newRec) {
		h.Log.LogAttrs(ctx, slog.LevelWarn, "rotate api key: skipping non-cacheable key",
			slog.String("key_id", newRec.ID),
			slog.String("key_type", newRec.KeyType),
		)
	} else {
		ki, ok := auth.KeyInfoFromRecord(*newRec)
		if !ok {
			h.Log.LogAttrs(ctx, slog.LevelWarn, "rotate api key: could not resolve a definite role, defaulting to member",
				slog.String("key_type", newRec.KeyType),
				slog.String("key_id", newRec.ID),
			)
		}
		h.KeyCache.Set(newRec.KeyHash, ki)
	}

	// Update old key's expiry in cache so the proxy enforces the grace period.
	// Use oldExpiresAt (which is the min of the grace deadline and any existing
	// expiry) rather than graceDeadline directly, so the cache stays consistent
	// with what was written to the database.
	if cached, hit := h.KeyCache.Get(existing.KeyHash); hit {
		if t, parseErr := time.Parse(time.RFC3339, oldExpiresAt); parseErr == nil {
			cached.ExpiresAt = &t
			h.KeyCache.Set(existing.KeyHash, cached)
		}
	}

	// Publish invalidation for the old key so other nodes update its expiry.
	// NOTE: The new key is NOT published because the Redis invalidation channel
	// triggers cache eviction, not cache priming. Other nodes will discover the
	// new key on the next full cache refresh cycle. This is a known limitation
	// of the current architecture — acceptable for single-instance deployments.
	if h.Redis != nil {
		if err := h.Redis.PublishInvalidation(ctx, voidredis.ChannelKeys, existing.KeyHash); err != nil {
			h.Log.LogAttrs(ctx, slog.LevelWarn, "redis: publish key invalidation failed",
				slog.String("error", err.Error()),
			)
		}
	}

	// The rotated key carries copied key-level allowlists. A peer's key reload
	// refreshes its allowlist caches before it installs the key (see
	// auth.Reloader.SetBeforeCommit), so publishing the reload is safe.
	h.publishKeyReload("rotate api key")

	resp := rotateKeyResponse{
		NewKey: rotatedKeyInfo{
			ID:        newKey.ID,
			Key:       plaintextKey,
			Hint:      newKey.KeyHint,
			ExpiresAt: db.CanonicalTimestampPtr(newKey.ExpiresAt),
		},
		OldKey: rotatedKeyInfo{
			ID:        updatedOld.ID,
			Hint:      updatedOld.KeyHint,
			ExpiresAt: db.CanonicalTimestampPtr(updatedOld.ExpiresAt),
		},
	}
	return c.JSON(resp)
}

// DeleteAPIKey handles DELETE /api/v1/orgs/:org_id/keys/:key_id.
// Org admins may delete any org-level key and any key owned by themselves or by
// a lower-ranked non-system-admin member; keys of system admins and peer org
// admins are refused (403). Members may only delete their own keys.
// Deletion is a soft-delete. The key is also removed from the in-memory cache so it
// is immediately rejected by the proxy.
// Returns 404 if the key belongs to a different org or the caller lacks access.
//
// @Summary      Delete an API key
// @Description  Soft-deletes the API key and immediately evicts it from the auth cache. The key will be rejected by the proxy without delay.
// @Tags         keys
// @Produce      json
// @Param        org_id  path  string  true  "Organization ID"
// @Param        key_id  path  string  true  "API key ID"
// @Success      204     "No Content"
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/keys/{key_id} [delete]
func (h *Handler) DeleteAPIKey(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	keyID := c.Params("key_id")

	keyInfo, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}

	apiKey, err := h.DB.GetAPIKey(c.Context(), keyID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "api key not found")
		}
		h.Log.ErrorContext(c.Context(), "delete api key: get", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get api key")
	}
	if apiKey.OrgID != orgID {
		return apierror.NotFound(c, "api key not found")
	}

	// Below org_admin, a key outside the caller's visible scope does not exist
	// as far as the caller can tell.
	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		visible, ok := h.callerSeesKey(c, apiKey, keyInfo)
		if !ok {
			return nil
		}
		if !visible {
			return apierror.NotFound(c, "api key not found")
		}
	}

	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		if !callerOwnsKey(keyInfo, apiKey) {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "you can only delete your own keys")
		}
	}

	if status, msg, err := h.authorizeKeyOwner(c.Context(), keyInfo, apiKey); err != nil {
		h.Log.ErrorContext(c.Context(), "delete api key: authorize owner", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to verify key owner")
	} else if status != 0 {
		return apierror.Send(c, status, "forbidden", msg)
	}

	if err := h.DB.DeleteAPIKey(c.Context(), apiKey.ID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "api key not found")
		}
		h.Log.ErrorContext(c.Context(), "delete api key", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to delete api key")
	}

	h.KeyCache.Delete(apiKey.KeyHash)

	if h.Redis != nil {
		if err := h.Redis.PublishInvalidation(c.Context(), voidredis.ChannelKeys, apiKey.KeyHash); err != nil {
			h.Log.LogAttrs(c.Context(), slog.LevelWarn, "redis: publish key invalidation failed",
				slog.String("error", err.Error()),
			)
		}
	}

	return c.SendStatus(fiber.StatusNoContent)
}

// keyOwners holds the owner columns a key row may carry.
type keyOwners struct {
	teamID           *string
	userID           *string
	serviceAccountID *string
}

// ownersForKeyType returns the owner columns of key normalized to its key
// type, so a legacy row that carries owners of more than one kind does not
// pass them on to its replacement: a user or session key keeps team and user,
// a team key keeps only its team and a service-account key only its service
// account.
func ownersForKeyType(key *db.APIKey) keyOwners {
	switch key.KeyType {
	case keygen.KeyTypeTeam:
		return keyOwners{teamID: key.TeamID}
	case keygen.KeyTypeSA:
		return keyOwners{serviceAccountID: key.ServiceAccountID}
	default:
		return keyOwners{teamID: key.TeamID, userID: key.UserID}
	}
}

// checkServiceAccountTeam refuses a team-bound service account whose team is
// soft-deleted or gone. It returns a non-zero HTTP status and message when the
// service account may not receive a credential, and a non-nil err on a
// storage failure.
func (h *Handler) checkServiceAccountTeam(ctx context.Context, sa *db.ServiceAccount) (int, string, error) {
	if sa.TeamID == nil || *sa.TeamID == "" {
		return 0, "", nil
	}
	if _, err := h.DB.GetTeam(ctx, *sa.TeamID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return fiber.StatusBadRequest, "the service account's team no longer exists", nil
		}
		return 0, "", err
	}
	return 0, "", nil
}
