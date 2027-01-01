package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/modelpattern"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
)

// modelAccessRequest is the JSON body accepted by the Set*ModelAccess handlers.
type modelAccessRequest struct {
	Models []string `json:"models"`
}

// modelAccessResponse is the JSON body returned by all model access handlers.
type modelAccessResponse struct {
	Models []string `json:"models"`
}

// modelOptionResponse describes one model that may be put on an allowlist.
type modelOptionResponse struct {
	Name      string `json:"name"`
	Provider  string `json:"provider"`
	IsPattern bool   `json:"is_pattern"`
}

// modelOptionsResponse is the JSON body returned by the model access options
// handlers.
type modelOptionsResponse struct {
	Models []modelOptionResponse `json:"models"`
}

// GetOrgModelAccess handles GET /api/v1/orgs/:org_id/model-access.
// Returns the list of model names allowed for the org.
// An empty list means "not configured" — all models are allowed.
//
// @Summary      Get org model access
// @Description  Returns the list of model names in the org's allowlist. An empty list means all models are permitted.
// @Tags         model-access
// @Produce      json
// @Param        org_id  path      string  true  "Organization ID"
// @Success      200     {object}  modelAccessResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/model-access [get]
func (h *Handler) GetOrgModelAccess(c fiber.Ctx) error {
	orgID := c.Params("org_id")

	if _, ok := requireOrgAccess(c, orgID); !ok {
		return nil
	}

	models, err := h.DB.GetOrgModelAccess(c.Context(), orgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get org model access", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get org model access")
	}

	if models == nil {
		models = []string{}
	}
	return c.JSON(modelAccessResponse{Models: models})
}

// GetOrgModelAccessOptions handles GET /api/v1/orgs/:org_id/model-access/options.
// Returns the active models an org allowlist can be built from, including the
// concrete ids on the org's list that a pattern entry serves.
//
// @Summary      List org model access options
// @Description  Returns the active models that can be put on the org's allowlist, sorted by name: all model entries, and the concrete ids on the org's allowlist that a pattern entry serves.
// @Tags         model-access
// @Produce      json
// @Param        org_id  path      string  true  "Organization ID"
// @Success      200     {object}  modelOptionsResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/model-access/options [get]
func (h *Handler) GetOrgModelAccessOptions(c fiber.Ctx) error {
	orgID := c.Params("org_id")

	if _, ok := requireOrgAccess(c, orgID); !ok {
		return nil
	}

	orgModels, err := h.DB.GetOrgModelAccess(c.Context(), orgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get org model access options", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get org model access options")
	}

	return c.JSON(h.modelOptions(orgModels, func(string) bool { return true }))
}

// SetOrgModelAccess handles PUT /api/v1/orgs/:org_id/model-access.
// Replaces the org's model allowlist atomically.
// An empty models array clears the list (all models allowed).
//
// @Summary      Set org model access
// @Description  Atomically replaces the org's model allowlist. Pass an empty array to allow all models.
// @Tags         model-access
// @Accept       json
// @Produce      json
// @Param        org_id  path      string               true  "Organization ID"
// @Param        body    body      modelAccessRequest   true  "Model allowlist"
// @Success      200     {object}  modelAccessResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/model-access [put]
func (h *Handler) SetOrgModelAccess(c fiber.Ctx) error {
	orgID := c.Params("org_id")

	if _, ok := requireOrgAccess(c, orgID); !ok {
		return nil
	}

	var req modelAccessRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	req.Models = h.canonicalModelNames(req.Models)
	if err := h.validateModelNames(c, req.Models); err != nil {
		return handled(err)
	}

	if err := h.DB.SetOrgModelAccess(c.Context(), orgID, req.Models); err != nil {
		h.Log.ErrorContext(c.Context(), "set org model access", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to set org model access")
	}

	h.refreshAccessCache(c.Context())
	h.publishAccessInvalidation(c.Context())

	//nolint:gosimple // S1016: fields are intentionally mapped explicitly for clarity
	return c.JSON(modelAccessResponse{Models: req.Models})
}

// GetTeamModelAccess handles GET /api/v1/orgs/:org_id/teams/:team_id/model-access.
// Returns the list of model names allowed for the team.
// An empty list means "not configured" — all org-allowed models are allowed.
// Only an administrator of the team (or an org admin) may access it.
//
// @Summary      Get team model access
// @Description  Returns the list of model names in the team's allowlist. An empty list means all org-allowed models are permitted.
// @Tags         model-access
// @Produce      json
// @Param        org_id   path      string  true  "Organization ID"
// @Param        team_id  path      string  true  "Team ID"
// @Success      200      {object}  modelAccessResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/teams/{team_id}/model-access [get]
func (h *Handler) GetTeamModelAccess(c fiber.Ctx) error {
	teamID := c.Params("team_id")

	if _, _, ok := h.requireTeamAdmin(c, teamID); !ok {
		return nil
	}

	models, err := h.DB.GetTeamModelAccess(c.Context(), teamID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get team model access", slog.String("team_id", teamID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get team model access")
	}

	if models == nil {
		models = []string{}
	}
	return c.JSON(modelAccessResponse{Models: models})
}

// GetTeamModelAccessOptions handles GET /api/v1/orgs/:org_id/teams/:team_id/model-access/options.
// Returns the active models a team allowlist can be built from: those the org
// allowlist covers, or all of them when it is empty, including the concrete ids
// on the org's and the team's list that a pattern entry serves.
// Only an administrator of the team (or an org admin) may access it.
//
// @Summary      List team model access options
// @Description  Returns the active models that can be put on the team's allowlist, sorted by name: model entries, and the concrete ids on the org's or team's allowlist that a pattern entry serves. Limited to what the org allows.
// @Tags         model-access
// @Produce      json
// @Param        org_id   path      string  true  "Organization ID"
// @Param        team_id  path      string  true  "Team ID"
// @Success      200      {object}  modelOptionsResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/teams/{team_id}/model-access/options [get]
func (h *Handler) GetTeamModelAccessOptions(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	teamID := c.Params("team_id")

	if _, _, ok := h.requireTeamAdmin(c, teamID); !ok {
		return nil
	}

	orgModels, allowed, err := h.orgModelFilter(c.Context(), orgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get team model access options", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get team model access options")
	}
	teamModels, err := h.DB.GetTeamModelAccess(c.Context(), teamID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get team model access options", slog.String("team_id", teamID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get team model access options")
	}

	return c.JSON(h.modelOptions(slices.Concat(orgModels, teamModels), allowed))
}

// SetTeamModelAccess handles PUT /api/v1/orgs/:org_id/teams/:team_id/model-access.
// Replaces the team's model allowlist atomically.
// All requested models must be present in the org's allowlist (if the org has one configured).
// An empty models array clears the list (all org-allowed models are allowed).
// Only an administrator of the team (or an org admin) may manage it.
//
// @Summary      Set team model access
// @Description  Atomically replaces the team's model allowlist. All models must be allowed at the org level. Pass an empty array to clear.
// @Tags         model-access
// @Accept       json
// @Produce      json
// @Param        org_id   path      string               true  "Organization ID"
// @Param        team_id  path      string               true  "Team ID"
// @Param        body     body      modelAccessRequest   true  "Model allowlist"
// @Success      200      {object}  modelAccessResponse
// @Failure      400      {object}  swaggerErrorResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/teams/{team_id}/model-access [put]
func (h *Handler) SetTeamModelAccess(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	teamID := c.Params("team_id")

	if _, _, ok := h.requireTeamAdmin(c, teamID); !ok {
		return nil
	}

	var req modelAccessRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	req.Models = h.canonicalModelNames(req.Models)
	if err := h.validateModelNames(c, req.Models); err != nil {
		return handled(err)
	}

	if len(req.Models) > 0 {
		if err := h.requireSubsetOfOrgModels(c, orgID, req.Models); err != nil {
			return handled(err)
		}
	}

	if err := h.DB.SetTeamModelAccess(c.Context(), teamID, req.Models); err != nil {
		h.Log.ErrorContext(c.Context(), "set team model access", slog.String("team_id", teamID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to set team model access")
	}

	h.refreshAccessCache(c.Context())
	h.publishAccessInvalidation(c.Context())

	//nolint:gosimple // S1016: fields are intentionally mapped explicitly for clarity
	return c.JSON(modelAccessResponse{Models: req.Models})
}

// GetKeyModelAccess handles GET /api/v1/orgs/:org_id/keys/:key_id/model-access.
// Returns the list of model names allowed for the API key.
// An empty list means "not configured" — all team-allowed models are allowed.
//
// @Summary      Get key model access
// @Description  Returns the list of model names in the API key's allowlist. An empty list means all team-allowed models are permitted.
// @Tags         model-access
// @Produce      json
// @Param        org_id  path      string  true  "Organization ID"
// @Param        key_id  path      string  true  "API key ID"
// @Success      200     {object}  modelAccessResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/keys/{key_id}/model-access [get]
func (h *Handler) GetKeyModelAccess(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	keyID := c.Params("key_id")

	if _, ok := requireOrgAccess(c, orgID); !ok {
		return nil
	}

	if err := h.requireKeyBelongsToOrg(c, keyID, orgID); err != nil {
		return handled(err)
	}

	models, err := h.DB.GetKeyModelAccess(c.Context(), keyID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get key model access", slog.String("key_id", keyID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get key model access")
	}

	if models == nil {
		models = []string{}
	}
	return c.JSON(modelAccessResponse{Models: models})
}

// SetKeyModelAccess handles PUT /api/v1/orgs/:org_id/keys/:key_id/model-access.
// Replaces the API key's model allowlist atomically.
// An empty models array clears the list (all team-allowed models are allowed).
//
// @Summary      Set key model access
// @Description  Atomically replaces the API key's model allowlist. All models must be allowed at the team and org level. Pass an empty array to clear.
// @Tags         model-access
// @Accept       json
// @Produce      json
// @Param        org_id  path      string               true  "Organization ID"
// @Param        key_id  path      string               true  "API key ID"
// @Param        body    body      modelAccessRequest   true  "Model allowlist"
// @Success      200     {object}  modelAccessResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/keys/{key_id}/model-access [put]
func (h *Handler) SetKeyModelAccess(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	keyID := c.Params("key_id")

	keyInfo, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}

	if err := h.requireKeyBelongsToOrg(c, keyID, orgID); err != nil {
		return handled(err)
	}
	if err := h.requireKeyOwnerAuthority(c, keyInfo, keyID); err != nil {
		return handled(err)
	}

	var req modelAccessRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	req.Models = h.canonicalModelNames(req.Models)
	if err := h.validateModelNames(c, req.Models); err != nil {
		return handled(err)
	}

	if len(req.Models) > 0 {
		if err := h.requireSubsetOfKeyEffectiveModels(c, orgID, keyID, req.Models); err != nil {
			return handled(err)
		}
	}

	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		current, err := h.DB.GetKeyModelAccess(c.Context(), keyID)
		if err != nil {
			h.Log.ErrorContext(c.Context(), "set key model access: get current allowlist", slog.String("key_id", keyID), slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to validate key model access")
		}
		if !narrowsAllowlist(current, req.Models, func(list []string, name string) bool {
			return modelpattern.Covered(list, name, h.Registry.IsPatternEntry)
		}) {
			return apierror.Send(c, fiber.StatusForbidden, "forbidden", "only administrators can widen a key's allowlist")
		}
	}

	if err := h.DB.SetKeyModelAccess(c.Context(), keyID, req.Models); err != nil {
		h.Log.ErrorContext(c.Context(), "set key model access", slog.String("key_id", keyID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to set key model access")
	}

	h.refreshAccessCache(c.Context())
	h.publishAccessInvalidation(c.Context())

	//nolint:gosimple // S1016: fields are intentionally mapped explicitly for clarity
	return c.JSON(modelAccessResponse{Models: req.Models})
}

// validateModelNames checks that each name in models references a known model
// in the registry (an entry name including a pattern entry, an alias, or a
// concrete id that a pattern entry serves) and that there are no duplicates. It writes a 400 response
// and returns a non-nil error on the first violation found.
func (h *Handler) validateModelNames(c fiber.Ctx, models []string) error {
	seen := make(map[string]struct{}, len(models))
	for _, name := range models {
		if _, dup := seen[name]; dup {
			return responseWritten(apierror.BadRequest(c, "duplicate model: "+name))
		}
		seen[name] = struct{}{}
		if _, isEntry := h.Registry.Entry(name); isEntry {
			continue
		}
		if _, err := h.Registry.Resolve(name); err != nil {
			return responseWritten(apierror.BadRequest(c, "unknown model: "+name))
		}
	}
	return nil
}

// modelOptions lists what validateModelNames accepts and allowed permits,
// sorted by name: every registry entry, which are the active models, and those
// names in stored that are concrete ids served by a pattern entry. Such ids
// are too many to list otherwise.
func (h *Handler) modelOptions(stored []string, allowed func(name string) bool) modelOptionsResponse {
	options := []modelOptionResponse{}
	for _, m := range h.Registry.ListInfo() {
		if allowed(m.Name) {
			options = append(options, modelOptionResponse{Name: m.Name, Provider: m.Provider, IsPattern: m.Pattern})
		}
	}

	seen := make(map[string]struct{}, len(stored))
	for _, name := range stored {
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		// Entry names are listed above; an alias is saved as its entry name.
		if _, configured := h.Registry.ResolveConfigured(name); configured || !allowed(name) {
			continue
		}
		if m, err := h.Registry.Resolve(name); err == nil {
			options = append(options, modelOptionResponse{Name: name, Provider: m.Provider})
		}
	}

	slices.SortFunc(options, func(a, b modelOptionResponse) int { return strings.Compare(a.Name, b.Name) })
	return modelOptionsResponse{Models: options}
}

// orgModelFilter returns the org's model list and a predicate reporting whether
// the org permits a model: the list names it or contains a pattern that matches
// it. An org without a configured list permits every model.
func (h *Handler) orgModelFilter(ctx context.Context, orgID string) ([]string, func(name string) bool, error) {
	orgModels, err := h.DB.GetOrgModelAccess(ctx, orgID)
	if err != nil {
		return nil, nil, fmt.Errorf("get org model access: %w", err)
	}
	return orgModels, func(name string) bool {
		return len(orgModels) == 0 || modelpattern.Covered(orgModels, name, h.Registry.IsPatternEntry)
	}, nil
}

// requireSubsetOfOrgModels checks that all requested models are permitted at the
// org level (see orgModelFilter). It writes a 400 response and returns a non-nil
// error on violation.
func (h *Handler) requireSubsetOfOrgModels(c fiber.Ctx, orgID string, models []string) error {
	_, allowed, err := h.orgModelFilter(c.Context(), orgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "set team model access: get org allowlist", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return responseWritten(apierror.InternalError(c, "failed to validate org model access"))
	}

	for _, name := range models {
		if !allowed(name) {
			return responseWritten(apierror.BadRequest(c, "model not allowed by org: "+name))
		}
	}
	return nil
}

// requireSubsetOfKeyEffectiveModels validates that all models requested for a
// key-level allowlist are permitted by the key's effective scope: the team
// allowlist (if the key belongs to a team) and the org allowlist. If the
// relevant parent allowlist is empty (unconfigured), the check is skipped.
// It writes a 400 response and returns a non-nil error on violation.
func (h *Handler) requireSubsetOfKeyEffectiveModels(c fiber.Ctx, orgID, keyID string, models []string) error {
	key, err := h.DB.GetAPIKey(c.Context(), keyID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return responseWritten(apierror.NotFound(c, "api key not found"))
		}
		h.Log.ErrorContext(c.Context(), "set key model access: get key", slog.String("key_id", keyID), slog.String("error", err.Error()))
		return responseWritten(apierror.InternalError(c, "failed to validate key model access"))
	}

	effectiveTeam, err := h.effectiveKeyTeamID(c.Context(), key)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "set key model access: resolve key team", slog.String("key_id", keyID), slog.String("error", err.Error()))
		return responseWritten(apierror.InternalError(c, "failed to validate key model access"))
	}
	if effectiveTeam != "" {
		teamModels, err := h.DB.GetTeamModelAccess(c.Context(), effectiveTeam)
		if err != nil {
			h.Log.ErrorContext(c.Context(), "set key model access: get team allowlist", slog.String("team_id", effectiveTeam), slog.String("error", err.Error()))
			return responseWritten(apierror.InternalError(c, "failed to validate team model access"))
		}
		if len(teamModels) > 0 {
			for _, name := range models {
				if !modelpattern.Covered(teamModels, name, h.Registry.IsPatternEntry) {
					return responseWritten(apierror.BadRequest(c, "model not allowed by team: "+name))
				}
			}
		}
	}

	return h.requireSubsetOfOrgModels(c, orgID, models)
}

// requireTeamBelongsToOrg fetches the team and confirms it belongs to orgID.
// It writes a 404 response and returns a non-nil error if the team does not exist
// or belongs to a different org.
func (h *Handler) requireTeamBelongsToOrg(c fiber.Ctx, teamID, orgID string) error {
	team, err := h.DB.GetTeam(c.Context(), teamID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return responseWritten(apierror.NotFound(c, "team not found"))
		}
		h.Log.ErrorContext(c.Context(), "validate team ownership", slog.String("team_id", teamID), slog.String("error", err.Error()))
		return responseWritten(apierror.InternalError(c, "failed to validate team"))
	}
	if team.OrgID != orgID {
		return responseWritten(apierror.NotFound(c, "team not found"))
	}
	return nil
}

// requireKeyBelongsToOrg fetches the API key and confirms it belongs to orgID.
// It writes a 404 response and returns a non-nil error if the key does not exist
// or belongs to a different org.
func (h *Handler) requireKeyBelongsToOrg(c fiber.Ctx, keyID, orgID string) error {
	key, err := h.DB.GetAPIKey(c.Context(), keyID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return responseWritten(apierror.NotFound(c, "api key not found"))
		}
		h.Log.ErrorContext(c.Context(), "validate api key ownership", slog.String("key_id", keyID), slog.String("error", err.Error()))
		return responseWritten(apierror.InternalError(c, "failed to validate api key"))
	}
	if key.OrgID != orgID {
		return responseWritten(apierror.NotFound(c, "api key not found"))
	}
	return nil
}

// publishAccessInvalidation sends a cache invalidation message on the access
// channel so that other instances can reload their model access cache from the
// database. It is a no-op when Redis is not configured. Errors are logged as
// warnings and do not affect the response.
func (h *Handler) publishAccessInvalidation(ctx context.Context) {
	if h.Redis == nil {
		return
	}
	if err := h.Redis.PublishInvalidation(ctx, voidredis.ChannelAccess, "reload"); err != nil {
		h.Log.LogAttrs(ctx, slog.LevelWarn, "redis: publish access invalidation failed",
			slog.String("error", err.Error()),
		)
	}
}

// canonicalModelNames replaces configured aliases in an allowlist by the name
// of the entry they stand for, because proxy requests are checked against the
// entry name, never the alias. Other names are returned unchanged.
func (h *Handler) canonicalModelNames(models []string) []string {
	out := make([]string, len(models))
	for i, name := range models {
		out[i] = name
		if m, ok := h.Registry.ResolveConfigured(name); ok && m.Name != name {
			out[i] = m.Name
		}
	}
	return out
}

// requireKeyOwnerAuthority applies to an allowlist change on keyID the rules
// that key updates use: the key must be visible to a caller below org_admin,
// machine callers may not change the allowlists of a person's key, and the
// owner-standing rule of authorizeKeyOwner applies. It writes a
// 403 or 500 response and returns a non-nil error when the caller may not act
// on the key's owner.
func (h *Handler) requireKeyOwnerAuthority(c fiber.Ctx, caller *auth.KeyInfo, keyID string) error {
	key, err := h.DB.GetAPIKey(c.Context(), keyID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return responseWritten(apierror.NotFound(c, "api key not found"))
		}
		h.Log.ErrorContext(c.Context(), "validate api key owner", slog.String("key_id", keyID), slog.String("error", err.Error()))
		return responseWritten(apierror.InternalError(c, "failed to validate api key"))
	}
	// Below org_admin the key must be in the caller's visible scope.
	if !auth.HasRole(caller.Role, auth.RoleOrgAdmin) {
		visible, ok := h.callerSeesKey(c, key, caller)
		if !ok {
			return errResponseWritten
		}
		if !visible {
			return responseWritten(apierror.NotFound(c, "api key not found"))
		}
	}
	// A machine caller never changes what a person's key may reach.
	if isMachineKey(caller) && key.UserID != nil {
		return responseWritten(apierror.Send(c, fiber.StatusForbidden, "forbidden", "insufficient permissions"))
	}
	status, msg, err := h.authorizeKeyOwner(c.Context(), caller, key)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "authorize key owner", slog.String("key_id", keyID), slog.String("error", err.Error()))
		return responseWritten(apierror.InternalError(c, "failed to verify key owner"))
	}
	if status != 0 {
		return responseWritten(apierror.Send(c, status, "forbidden", msg))
	}
	return nil
}

// effectiveKeyTeamID returns the team key authenticates for, resolved with
// auth.EffectiveTeamID from the key row and, for a service-account key, its
// owning service account, so allowlist validation sees the same team as
// authentication. An empty result means the key is not team-scoped.
func (h *Handler) effectiveKeyTeamID(ctx context.Context, key *db.APIKey) (string, error) {
	var saTeamID *string
	saActive := false
	if key.ServiceAccountID != nil && *key.ServiceAccountID != "" {
		sa, err := h.DB.GetServiceAccount(ctx, *key.ServiceAccountID)
		if err != nil && !errors.Is(err, db.ErrNotFound) {
			return "", fmt.Errorf("get service account: %w", err)
		}
		if err == nil {
			saTeamID, saActive = sa.TeamID, true
		}
	}
	return auth.EffectiveTeamID(key.KeyType, key.TeamID, saTeamID, saActive), nil
}

// narrowsAllowlist reports whether requested is no wider than the key-level
// allowlist current. An empty allowlist means unrestricted, so any request is
// a narrowing of an empty current list, while clearing a non-empty list is a
// widening.
func narrowsAllowlist(current, requested []string, covered func(list []string, name string) bool) bool {
	if len(current) == 0 {
		return true
	}
	if len(requested) == 0 {
		return false
	}
	for _, name := range requested {
		if !covered(current, name) {
			return false
		}
	}
	return true
}
