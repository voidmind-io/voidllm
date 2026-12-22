package admin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
)

// piiPublishTimeout bounds the Redis publish of a policy invalidation.
const piiPublishTimeout = 2 * time.Second

// piiPolicyUnlicensedMessage is the message of the 403 that PII policy writes
// get without the pii_governance feature.
const piiPolicyUnlicensedMessage = "PII governance requires a Pro license"

// piiPolicyResponse is the body of the PII policy endpoints.
type piiPolicyResponse struct {
	// Scope is "org" or "team".
	Scope string `json:"scope"`
	// OrgID is the organization the policy belongs to.
	OrgID string `json:"org_id"`
	// TeamID is set for a team policy.
	TeamID string `json:"team_id,omitempty"`
	// Active reports whether the proxy enforces stored policies. It is false
	// without the pii_governance license feature: the stored policy is kept
	// and shown read-only, but the global configuration applies.
	Active bool `json:"active"`
	// Configured reports whether a policy is stored for this scope.
	Configured bool `json:"configured"`
	// Version is the policy's write counter, 0 when none is stored.
	Version int `json:"version"`
	// UpdatedAt is the time of the last write (UTC).
	UpdatedAt string `json:"updated_at,omitempty"`
	// UpdatedBy is the user of the last write.
	UpdatedBy string `json:"updated_by,omitempty"`
	// Policy is the stored policy document of this scope.
	Policy piipolicy.Policy `json:"policy"`
	// Inherited is the effective policy of the level above: the global
	// configuration for an org, global merged with the org policy for a team.
	Inherited piipolicy.View `json:"inherited"`
	// Effective is the policy that applies to requests of this scope.
	Effective piipolicy.View `json:"effective"`
	// LockedBy maps a field path to the level that fixes it ("global" or
	// "org"), so a client can show which settings this scope cannot change.
	LockedBy map[string]string `json:"locked_by"`
}

// piiEffectiveResponse is the body of the effective policy endpoints.
type piiEffectiveResponse struct {
	// Active reports whether the proxy enforces stored policies.
	Active bool `json:"active"`
	// Effective is the policy that applies to requests of the scope. Term
	// lists are shown as counts unless the caller may manage them.
	Effective piipolicy.View `json:"effective"`
}

// piiGlobal returns the global PII configuration, the floor of every policy.
// Without a policy cache it is the zero configuration (PII off).
func (h *Handler) piiGlobal() piipolicy.Global {
	if h.PIIPolicies == nil {
		return piipolicy.Global{}
	}
	return h.PIIPolicies.Global()
}

// piiGovernanceLicensed reports whether the license grants the pii_governance
// feature. Stored policies are enforced only while it does.
func (h *Handler) piiGovernanceLicensed() bool {
	return h.License != nil && h.License.Load().HasFeature(license.FeaturePIIGovernance)
}

// requirePIIGovernance writes a 403 feature_unavailable and returns false when
// the license lacks pii_governance.
func (h *Handler) requirePIIGovernance(c fiber.Ctx) bool {
	if h.piiGovernanceLicensed() {
		return true
	}
	_ = apierror.Send(c, fiber.StatusForbidden, "feature_unavailable", piiPolicyUnlicensedMessage)
	return false
}

// decodePIIPolicy reads and validates the request body as a policy document.
// Unknown fields are rejected so a misspelled key cannot silently replace a
// policy with a weaker one. On failure it writes the 400 and returns false.
func decodePIIPolicy(c fiber.Ctx) (piipolicy.Policy, bool) {
	dec := jsonx.NewDecoder(bytes.NewReader(c.Body()))
	dec.DisallowUnknownFields()
	var doc *piipolicy.Policy
	if err := dec.Decode(&doc); err != nil || doc == nil {
		_ = apierror.Send(c, fiber.StatusBadRequest, piipolicy.CodeInvalid, "invalid policy document")
		return piipolicy.Policy{}, false
	}
	p := *doc
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		_ = apierror.Send(c, fiber.StatusBadRequest, piipolicy.CodeInvalid, "invalid policy document")
		return piipolicy.Policy{}, false
	}
	norm, err := piipolicy.Normalize(p)
	if err != nil {
		sendPIIPolicyError(c, err)
		return piipolicy.Policy{}, false
	}
	return norm, true
}

// sendPIIPolicyError writes a policy rejection as a 400 with its stable code.
// The message names the field and the rule, never a term.
func sendPIIPolicyError(c fiber.Ctx, err error) {
	var pe *piipolicy.Error
	if errors.As(err, &pe) {
		_ = apierror.Send(c, fiber.StatusBadRequest, pe.Code, pe.Error())
		return
	}
	_ = apierror.Send(c, fiber.StatusBadRequest, piipolicy.CodeInvalid, "invalid policy document")
}

// refreshPIIPolicies reloads every stored policy into the proxy's policy
// cache and tells the other instances to do the same. A nil cache is a no-op.
// A failed local reload is logged and does not stop the invalidation: the write
// is committed, so peers must hear about it, and the periodic reload retries
// the local cache.
func (h *Handler) refreshPIIPolicies(c fiber.Ctx) {
	if h.PIIPolicies == nil {
		return
	}
	if h.OnPIIPolicyRefresh != nil {
		h.OnPIIPolicyRefresh()
	}
	err := h.PIIPolicies.Reload(c.Context(), func(ctx context.Context) (piipolicy.Snapshot, error) {
		return h.DB.LoadPIIPolicySnapshot(ctx, h.EncryptionKey)
	})
	if err != nil {
		h.Log.ErrorContext(c.Context(), "refresh pii policy cache", slog.String("error", err.Error()))
	}
	if h.Redis == nil {
		return
	}
	// The publish gets its own context: the write is committed, so peers must
	// hear about it even when the client has gone away.
	pubCtx, cancel := context.WithTimeout(context.Background(), piiPublishTimeout)
	defer cancel()
	if err := h.Redis.PublishInvalidation(pubCtx, voidredis.ChannelPII, "reload"); err != nil {
		h.Log.LogAttrs(pubCtx, slog.LevelWarn, "redis: publish pii invalidation failed",
			slog.String("error", err.Error()),
		)
	}
}

// versionOf returns the version of a stored policy, 0 for none.
func versionOf(p *db.PIIPolicy) int {
	if p == nil {
		return 0
	}
	return p.Version
}

// idOf returns the id of a stored policy, empty for none.
func idOf(p *db.PIIPolicy) string {
	if p == nil {
		return ""
	}
	return p.ID
}

// layerOf returns the merge layer of a stored policy, or nil for none.
func layerOf(p *db.PIIPolicy) *piipolicy.Layer {
	if p == nil {
		return nil
	}
	return &piipolicy.Layer{Policy: p.Policy, Version: p.Version}
}

// storedOrgPIIPolicy returns the stored policy of an org, or nil when there is
// none. A storage failure is reported as an error.
func (h *Handler) storedOrgPIIPolicy(c fiber.Ctx, orgID string) (*db.PIIPolicy, error) {
	p, err := h.DB.GetOrgPIIPolicy(c.Context(), h.EncryptionKey, orgID)
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	return p, err
}

// storedTeamPIIPolicy returns the stored policy of a team, or nil when there
// is none.
func (h *Handler) storedTeamPIIPolicy(c fiber.Ctx, teamID string) (*db.PIIPolicy, error) {
	p, err := h.DB.GetTeamPIIPolicy(c.Context(), h.EncryptionKey, teamID)
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	return p, err
}

// orgPIIResponse builds the response for an org policy. stored may be nil.
func (h *Handler) orgPIIResponse(orgID string, stored *db.PIIPolicy) piiPolicyResponse {
	g := h.piiGlobal()
	active := h.piiGovernanceLicensed()
	var layer *piipolicy.Layer
	if active {
		layer = layerOf(stored)
	}
	resp := piiPolicyResponse{
		Scope:     db.PIIScopeOrg,
		OrgID:     orgID,
		Active:    active,
		Inherited: piipolicy.GlobalEffective(g).View(true),
		Effective: piipolicy.Merge(g, layer, nil).View(true),
		LockedBy:  piipolicy.OrgLocks(g),
	}
	fillStoredPII(&resp, stored)
	return resp
}

// teamPIIResponse builds the response for a team policy. Term lists that the
// org owns (inherited and effective) are shown only when withOrgTerms is set.
func (h *Handler) teamPIIResponse(orgID, teamID string, orgStored, teamStored *db.PIIPolicy, withOrgTerms bool) piiPolicyResponse {
	g := h.piiGlobal()
	active := h.piiGovernanceLicensed()
	var orgLayer, teamLayer *piipolicy.Layer
	if active {
		orgLayer, teamLayer = layerOf(orgStored), layerOf(teamStored)
	}
	orgEff := piipolicy.Merge(g, orgLayer, nil)
	resp := piiPolicyResponse{
		Scope:     db.PIIScopeTeam,
		OrgID:     orgID,
		TeamID:    teamID,
		Active:    active,
		Inherited: orgEff.View(withOrgTerms),
		Effective: piipolicy.Merge(g, orgLayer, teamLayer).View(withOrgTerms),
		LockedBy:  piipolicy.TeamLocks(g, orgEff),
	}
	fillStoredPII(&resp, teamStored)
	return resp
}

// fillStoredPII copies the stored policy fields into resp.
func fillStoredPII(resp *piiPolicyResponse, stored *db.PIIPolicy) {
	if stored == nil {
		return
	}
	resp.Configured = true
	resp.Version = stored.Version
	resp.UpdatedAt = stored.UpdatedAt
	resp.UpdatedBy = stored.UpdatedBy
	resp.Policy = stored.Policy
}

// requireOrgForPII checks that the org exists and writes a 404 otherwise. A
// system admin may name any org id, so existence is not implied by the role.
func (h *Handler) requireOrgForPII(c fiber.Ctx, orgID string) bool {
	if _, err := h.DB.GetOrg(c.Context(), orgID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			_ = apierror.NotFound(c, "organization not found")
			return false
		}
		h.Log.ErrorContext(c.Context(), "pii policy: get org", slog.String("org_id", orgID), slog.String("error", err.Error()))
		_ = apierror.InternalError(c, "failed to load organization")
		return false
	}
	return true
}

// requirePIITeam resolves the team of the request and checks the caller may
// reach it: a member of its org (or a system admin), and for callers below
// org_admin a member of the team. Anything else is a 404, so the existence of
// a team of another org is not revealed. When admin is true the caller must be
// at least team_admin. On failure the response has been written.
func (h *Handler) requirePIITeam(c fiber.Ctx, admin bool) (*auth.KeyInfo, *db.Team, bool) {
	keyInfo := auth.KeyInfoFromCtx(c)
	if keyInfo == nil {
		_ = apierror.Unauthorized(c, "missing authentication")
		return nil, nil, false
	}
	teamID := c.Params("team_id")
	team, err := h.DB.GetTeam(c.Context(), teamID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			_ = apierror.NotFound(c, "team not found")
			return nil, nil, false
		}
		h.Log.ErrorContext(c.Context(), "pii policy: get team", slog.String("team_id", teamID), slog.String("error", err.Error()))
		_ = apierror.InternalError(c, "failed to load team")
		return nil, nil, false
	}
	isSystemAdmin := auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin)
	if !isSystemAdmin && keyInfo.OrgID != team.OrgID {
		_ = apierror.NotFound(c, "team not found")
		return nil, nil, false
	}
	if admin && !auth.HasRole(keyInfo.Role, auth.RoleTeamAdmin) {
		_ = apierror.Forbidden(c, "insufficient permissions")
		return nil, nil, false
	}
	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		isMember, memberErr := h.DB.IsTeamMember(c.Context(), keyInfo.UserID, teamID)
		if memberErr != nil {
			h.Log.ErrorContext(c.Context(), "pii policy: check team membership", slog.String("error", memberErr.Error()))
			_ = apierror.InternalError(c, "failed to verify team membership")
			return nil, nil, false
		}
		if !isMember {
			_ = apierror.NotFound(c, "team not found")
			return nil, nil, false
		}
	}
	return keyInfo, team, true
}

// GetOrgPIIPolicy handles GET /api/v1/orgs/:org_id/pii-policy.
//
// @Summary      Get organization PII policy
// @Description  Returns the stored PII policy of the organization, the global settings it inherits, the effective result and which fields are locked by the global configuration. Without the pii_governance license feature the policy is shown read-only and active is false.
// @Tags         pii
// @Produce      json
// @Param        org_id  path      string  true  "Organization ID"
// @Success      200     {object}  piiPolicyResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/pii-policy [get]
func (h *Handler) GetOrgPIIPolicy(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	if _, ok := requireOrgAdmin(c, orgID); !ok {
		return nil
	}
	if !h.requireOrgForPII(c, orgID) {
		return nil
	}
	stored, err := h.storedOrgPIIPolicy(c, orgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get org pii policy", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	return c.JSON(h.orgPIIResponse(orgID, stored))
}

// PutOrgPIIPolicy handles PUT /api/v1/orgs/:org_id/pii-policy.
//
// @Summary      Set organization PII policy
// @Description  Replaces the PII policy of the organization. Requires the pii_governance license feature. The global configuration is a floor: an organization cannot turn PII off, or a rule family off, when it is on globally. Term lists are stored encrypted.
// @Tags         pii
// @Accept       json
// @Produce      json
// @Param        org_id  path      string            true  "Organization ID"
// @Param        body    body      piipolicy.Policy  true  "Policy document"
// @Success      200     {object}  piiPolicyResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/pii-policy [put]
func (h *Handler) PutOrgPIIPolicy(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	keyInfo, ok := requireOrgAdmin(c, orgID)
	if !ok {
		return nil
	}
	if !h.requirePIIGovernance(c) {
		return nil
	}
	if !h.requireOrgForPII(c, orgID) {
		return nil
	}
	policy, ok := decodePIIPolicy(c)
	if !ok {
		return nil
	}
	if err := piipolicy.ValidateOrg(h.piiGlobal(), policy); err != nil {
		sendPIIPolicyError(c, err)
		return nil
	}
	current, curErr := h.storedOrgPIIPolicy(c, orgID)
	if curErr != nil {
		h.Log.ErrorContext(c.Context(), "put org pii policy: stored policy", slog.String("org_id", orgID), slog.String("error", curErr.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	stored, err := h.DB.PutPIIPolicy(c.Context(), h.EncryptionKey, db.PutPIIPolicyParams{
		Scope:           db.PIIScopeOrg,
		OrgID:           orgID,
		Policy:          policy,
		UpdatedBy:       keyInfo.UserID,
		ExpectedVersion: versionOf(current),
		ExpectedID:      idOf(current),
	})
	if err != nil {
		status, code, msg := h.piiWriteFailure(c, "put org pii policy", orgID, err)
		return apierror.Send(c, status, code, msg)
	}
	h.refreshPIIPolicies(c)
	return c.JSON(h.orgPIIResponse(orgID, stored))
}

// DeleteOrgPIIPolicy handles DELETE /api/v1/orgs/:org_id/pii-policy.
//
// @Summary      Delete organization PII policy
// @Description  Removes the PII policy of the organization. Requires the pii_governance license feature. The global configuration applies afterwards.
// @Tags         pii
// @Param        org_id  path  string  true  "Organization ID"
// @Success      204     "No Content"
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/pii-policy [delete]
func (h *Handler) DeleteOrgPIIPolicy(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	if _, ok := requireOrgAdmin(c, orgID); !ok {
		return nil
	}
	if !h.requirePIIGovernance(c) {
		return nil
	}
	if !h.requireOrgForPII(c, orgID) {
		return nil
	}
	if err := h.DB.DeleteOrgPIIPolicy(c.Context(), orgID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "PII policy not found")
		}
		h.Log.ErrorContext(c.Context(), "delete org pii policy", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to delete PII policy")
	}
	h.refreshPIIPolicies(c)
	return c.SendStatus(fiber.StatusNoContent)
}

// GetOrgPIIEffective handles GET /api/v1/orgs/:org_id/pii-policy/effective.
//
// @Summary      Get effective organization PII policy
// @Description  Returns the PII policy that applies to the organization: global settings merged with the organization policy. Members see term lists as counts only.
// @Tags         pii
// @Produce      json
// @Param        org_id  path      string  true  "Organization ID"
// @Success      200     {object}  piiEffectiveResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/pii-policy/effective [get]
func (h *Handler) GetOrgPIIEffective(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	keyInfo, ok := requireOrgAccess(c, orgID)
	if !ok {
		return nil
	}
	if !h.requireOrgForPII(c, orgID) {
		return nil
	}
	stored, err := h.storedOrgPIIPolicy(c, orgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get org effective pii policy", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	resp := h.orgPIIResponse(orgID, stored)
	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		resp.Effective = hideTerms(resp.Effective)
	}
	return c.JSON(piiEffectiveResponse{Active: resp.Active, Effective: resp.Effective})
}

// hideTerms returns v without its term lists; the counts stay.
func hideTerms(v piipolicy.View) piipolicy.View {
	v.AlwaysMask = nil
	v.NeverMask = nil
	return v
}

// GetTeamPIIPolicy handles GET /api/v1/teams/:team_id/pii-policy.
//
// @Summary      Get team PII policy
// @Description  Returns the stored PII policy of the team, what it inherits from the global configuration and the organization, the effective result and which fields are locked. Term lists owned by the organization are shown as counts unless the caller is an organization admin. Without the pii_governance license feature the policy is shown read-only and active is false.
// @Tags         pii
// @Produce      json
// @Param        team_id  path      string  true  "Team ID"
// @Success      200      {object}  piiPolicyResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /teams/{team_id}/pii-policy [get]
func (h *Handler) GetTeamPIIPolicy(c fiber.Ctx) error {
	keyInfo, team, ok := h.requirePIITeam(c, true)
	if !ok {
		return nil
	}
	orgStored, err := h.storedOrgPIIPolicy(c, team.OrgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get team pii policy: org policy", slog.String("team_id", team.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	teamStored, err := h.storedTeamPIIPolicy(c, team.ID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get team pii policy", slog.String("team_id", team.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	withOrgTerms := auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin)
	return c.JSON(h.teamPIIResponse(team.OrgID, team.ID, orgStored, teamStored, withOrgTerms))
}

// PutTeamPIIPolicy handles PUT /api/v1/teams/:team_id/pii-policy.
//
// @Summary      Set team PII policy
// @Description  Replaces the PII policy of the team. Requires the pii_governance license feature. A team policy can only tighten: a team admin may replace the stored policy only with one that is at least as strict (organization admins may loosen it). it may turn PII and rules on, add always-mask terms and lower the NER thresholds to at most the organization value. It cannot set never_mask or the context rule.
// @Tags         pii
// @Accept       json
// @Produce      json
// @Param        team_id  path      string            true  "Team ID"
// @Param        body     body      piipolicy.Policy  true  "Policy document"
// @Success      200      {object}  piiPolicyResponse
// @Failure      400      {object}  swaggerErrorResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /teams/{team_id}/pii-policy [put]
func (h *Handler) PutTeamPIIPolicy(c fiber.Ctx) error {
	keyInfo, team, ok := h.requirePIITeam(c, true)
	if !ok {
		return nil
	}
	if !h.requirePIIGovernance(c) {
		return nil
	}
	policy, ok := decodePIIPolicy(c)
	if !ok {
		return nil
	}
	orgStored, err := h.storedOrgPIIPolicy(c, team.OrgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "put team pii policy: org policy", slog.String("team_id", team.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	orgEff := piipolicy.Merge(h.piiGlobal(), layerOf(orgStored), nil)
	if err := piipolicy.ValidateTeam(orgEff, policy); err != nil {
		sendPIIPolicyError(c, err)
		return nil
	}
	current, curErr := h.storedTeamPIIPolicy(c, team.ID)
	if curErr != nil {
		h.Log.ErrorContext(c.Context(), "put team pii policy: stored policy", slog.String("team_id", team.ID), slog.String("error", curErr.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	if current != nil && !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		// Only an org admin loosens: a team admin may replace the stored team
		// policy only with one that is at least as strict.
		if err := piipolicy.ValidateTeamNotLooser(current.Policy, policy); err != nil {
			sendPIIPolicyError(c, err)
			return nil
		}
	}
	// The write applies only while the stored version is the one validated
	// against; a concurrent change makes it a 409 instead of a lost update.
	stored, err := h.DB.PutPIIPolicy(c.Context(), h.EncryptionKey, db.PutPIIPolicyParams{
		Scope:           db.PIIScopeTeam,
		OrgID:           team.OrgID,
		TeamID:          team.ID,
		Policy:          policy,
		UpdatedBy:       keyInfo.UserID,
		ExpectedVersion: versionOf(current),
		ExpectedID:      idOf(current),
	})
	if err != nil {
		status, code, msg := h.piiWriteFailure(c, "put team pii policy", team.ID, err)
		return apierror.Send(c, status, code, msg)
	}
	h.refreshPIIPolicies(c)
	withOrgTerms := auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin)
	return c.JSON(h.teamPIIResponse(team.OrgID, team.ID, orgStored, stored, withOrgTerms))
}

// DeleteTeamPIIPolicy handles DELETE /api/v1/teams/:team_id/pii-policy.
//
// @Summary      Delete team PII policy
// @Description  Removes the PII policy of the team. Requires the pii_governance license feature and an organization admin, because removing a policy loosens it. The organization policy applies afterwards.
// @Tags         pii
// @Param        team_id  path  string  true  "Team ID"
// @Success      204      "No Content"
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /teams/{team_id}/pii-policy [delete]
func (h *Handler) DeleteTeamPIIPolicy(c fiber.Ctx) error {
	keyInfo, team, ok := h.requirePIITeam(c, true)
	if !ok {
		return nil
	}
	if !h.requirePIIGovernance(c) {
		return nil
	}
	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		return apierror.Forbidden(c, "only an organization admin can remove a team PII policy")
	}
	if err := h.DB.DeleteTeamPIIPolicy(c.Context(), team.ID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "PII policy not found")
		}
		h.Log.ErrorContext(c.Context(), "delete team pii policy", slog.String("team_id", team.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to delete PII policy")
	}
	h.refreshPIIPolicies(c)
	return c.SendStatus(fiber.StatusNoContent)
}

// GetTeamPIIEffective handles GET /api/v1/teams/:team_id/pii-policy/effective.
//
// @Summary      Get effective team PII policy
// @Description  Returns the PII policy that applies to requests of the team: global settings merged with the organization and team policies. Term lists are shown as counts only, except to organization admins.
// @Tags         pii
// @Produce      json
// @Param        team_id  path      string  true  "Team ID"
// @Success      200      {object}  piiEffectiveResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /teams/{team_id}/pii-policy/effective [get]
func (h *Handler) GetTeamPIIEffective(c fiber.Ctx) error {
	keyInfo, team, ok := h.requirePIITeam(c, false)
	if !ok {
		return nil
	}
	orgStored, err := h.storedOrgPIIPolicy(c, team.OrgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get team effective pii policy: org policy", slog.String("team_id", team.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	teamStored, err := h.storedTeamPIIPolicy(c, team.ID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "get team effective pii policy", slog.String("team_id", team.ID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	withTerms := auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin)
	resp := h.teamPIIResponse(team.OrgID, team.ID, orgStored, teamStored, withTerms)
	return c.JSON(piiEffectiveResponse{Active: resp.Active, Effective: resp.Effective})
}

// piiWriteFailure maps a failed policy write to the status, error code and
// message of the response and logs unexpected failures. A lost optimistic
// check (the policy changed after the caller read it) is a 409.
func (h *Handler) piiWriteFailure(c fiber.Ctx, op, id string, err error) (int, string, string) {
	switch {
	case errors.Is(err, db.ErrConflict):
		return fiber.StatusConflict, "pii_policy_conflict", "the PII policy was changed concurrently, reload and retry"
	case errors.Is(err, db.ErrForeignKey):
		return fiber.StatusNotFound, "not_found", "organization or team not found"
	}
	h.Log.ErrorContext(c.Context(), op, slog.String("id", id), slog.String("error", err.Error()))
	return fiber.StatusInternalServerError, "pii_policy_write_failed", "failed to save PII policy"
}
