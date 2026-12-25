package admin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/internal/proxy"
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
	// Active reports whether this instance enforces exactly the stored state
	// shown, the organization policy and for a team also the team policy. It is
	// false while a change has not been loaded here or has been overtaken by
	// another write. The license plays no part.
	Active bool `json:"active"`
	// Unreadable is set when a stored policy that applies to this scope cannot
	// be read. An instance that has loaded it, which active then reports,
	// refuses the requests of the scope that need the PII filter until the
	// policy is replaced or removed.
	Unreadable bool `json:"unreadable,omitempty"`
	// Configured reports whether a policy is stored for this scope.
	Configured bool `json:"configured"`
	// Version is the policy's write counter, 0 when none is stored.
	Version int `json:"version"`
	// Revision is an opaque token for the stored state of this scope, to be
	// sent back in the If-Match header of a write. It has a fixed value when no
	// policy is stored.
	Revision string `json:"revision"`
	// ModelDetection reports whether model based name recognition is
	// configured on this instance, so the sensitivity settings have an effect.
	ModelDetection bool `json:"model_detection"`
	// UpdatedAt is the time of the last write (UTC).
	UpdatedAt string `json:"updated_at,omitempty"`
	// UpdatedBy is the user of the last write.
	UpdatedBy string `json:"updated_by,omitempty"`
	// Policy is the stored policy document of this scope.
	Policy piipolicy.Policy `json:"policy"`
	// Inherited is the effective policy of the level above: the global
	// configuration for an org, global merged with the org policy for a team.
	// While the org policy cannot be read it is the global configuration alone,
	// for inherited and locked_by of a team.
	Inherited piipolicy.View `json:"inherited"`
	// Effective is what the stored settings amount to for requests of this
	// scope. While active is false it is not what applies right now. It is left
	// out while unreadable is set: no policy applies then.
	Effective *piipolicy.View `json:"effective,omitempty"`
	// LockedBy maps a field path to the level that fixes it ("global" or
	// "org"), so a client can show which settings this scope cannot change.
	LockedBy map[string]string `json:"locked_by"`
}

// piiEffectiveResponse is the body of the effective policy endpoints.
type piiEffectiveResponse struct {
	// Active reports whether this instance enforces exactly the stored state of
	// the scope.
	Active bool `json:"active"`
	// Unreadable is set when a stored policy that applies to this scope cannot
	// be read. An instance that has loaded it, which active then reports,
	// refuses the requests of the scope that need the PII filter.
	Unreadable bool `json:"unreadable,omitempty"`
	// Effective is what the stored settings amount to for requests of the
	// scope. While active is false it is not what applies right now. Term lists
	// are shown as counts unless the caller may manage them. It is left out
	// while unreadable is set.
	Effective *piipolicy.View `json:"effective,omitempty"`
	// ModelDetection reports whether model based name recognition is
	// configured on this instance, so the sensitivity settings have an effect.
	ModelDetection bool `json:"model_detection"`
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
// feature. It is needed to create and change policies and for the statistics
// and the report. Stored policies are enforced, shown and can be removed
// without it.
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

// sendWrittenPIIPolicy answers a committed policy write. A write whose state
// this instance does not enforce is answered with 202 and active false. It
// stays a 2xx status because the change is stored and belongs in the audit log.
func sendWrittenPIIPolicy(c fiber.Ctx, resp piiPolicyResponse) error {
	if !resp.Active {
		c.Status(fiber.StatusAccepted)
	}
	return c.JSON(resp)
}

// piiStored is the row state of a stored policy, nil for none.
func piiStored(p *db.PIIPolicy) *proxy.PIIStored {
	if p == nil {
		return nil
	}
	return &proxy.PIIStored{ID: p.ID, Version: p.Version, Unreadable: p.Unreadable}
}

// piiInForce reports whether this instance enforces exactly the stored state:
// org for orgID and, when teamID is not empty, team for that team.
func (h *Handler) piiInForce(orgID, teamID string, org, team *db.PIIPolicy) bool {
	return h.PIIPolicies == nil || h.PIIPolicies.Enforces(orgID, teamID, piiStored(org), piiStored(team))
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

// piiRevisionNone is the revision of a scope without a stored policy.
const piiRevisionNone = "none"

// piiRevisionUnreadable is the revision the audit log records for a removed
// policy that could not be read.
const piiRevisionUnreadable = "unreadable"

// piiConflictMessage is the message of the 409 pii_policy_conflict.
const piiConflictMessage = "the PII policy was changed concurrently, reload and retry"

// revisionOf returns the revision of a stored policy, or of no policy. A policy
// that was deleted and created again has a new id and so a new revision.
func revisionOf(p *db.PIIPolicy) string {
	if p == nil {
		return piiRevisionNone
	}
	return p.ID + "." + strconv.Itoa(p.Version)
}

// piiIfMatch is the parsed If-Match header of a policy write. The zero value
// means the header is absent.
type piiIfMatch struct {
	present bool
	// anyPolicy is set for "*": some policy must be stored.
	anyPolicy bool
	revision  string
}

// matches reports whether the stored policy (nil for none) satisfies the
// precondition. An absent header is satisfied by every state.
func (m piiIfMatch) matches(stored *db.PIIPolicy) bool {
	switch {
	case !m.present:
		return true
	case m.anyPolicy:
		return stored != nil
	}
	return m.revision == revisionOf(stored)
}

// parsePIIIfMatch reads the If-Match header: "*", or one revision, quoted as an
// RFC 9110 entity tag or bare. Weak tags, lists, repeated headers and empty
// values are rejected, so a precondition is never silently dropped. On failure
// it writes the 400 and returns false.
func parsePIIIfMatch(c fiber.Ctx) (piiIfMatch, bool) {
	values := c.Request().Header.PeekAll(fiber.HeaderIfMatch)
	if len(values) == 0 {
		return piiIfMatch{}, true
	}
	if len(values) == 1 {
		v := string(values[0])
		if v == "*" {
			return piiIfMatch{present: true, anyPolicy: true}, true
		}
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		}
		if validPIIEntityTag(v) {
			return piiIfMatch{present: true, revision: v}, true
		}
	}
	_ = apierror.Send(c, fiber.StatusBadRequest, "invalid_if_match",
		"If-Match must be * or a single policy revision")
	return piiIfMatch{}, false
}

// validPIIEntityTag reports whether v is a non-empty run of visible ASCII
// characters without quotes, commas or the weak prefix.
func validPIIEntityTag(v string) bool {
	if v == "" || v == "*" || strings.HasPrefix(v, "W/") {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] <= ' ' || v[i] > '~' || v[i] == '"' || v[i] == ',' {
			return false
		}
	}
	return true
}

// policyOf returns the document of a stored policy, the zero Policy for none.
func policyOf(p *db.PIIPolicy) piipolicy.Policy {
	if p == nil {
		return piipolicy.Policy{}
	}
	return p.Policy
}

// layerOf returns the merge layer of a stored policy, or nil for none and for
// a policy that cannot be read.
func layerOf(p *db.PIIPolicy) *piipolicy.Layer {
	if p == nil || p.Unreadable {
		return nil
	}
	return &piipolicy.Layer{Policy: p.Policy, Version: p.Version}
}

// storedOrgPIIPolicy returns the stored policy of an org, or nil when there is
// none. A row that cannot be read is returned with Unreadable set. A storage
// failure is reported as an error.
func (h *Handler) storedOrgPIIPolicy(c fiber.Ctx, orgID string) (*db.PIIPolicy, error) {
	return storedPIIPolicy(h.DB.GetOrgPIIPolicy(c.Context(), h.EncryptionKey, orgID))
}

// storedTeamPIIPolicy returns the stored policy of a team, or nil when there
// is none.
func (h *Handler) storedTeamPIIPolicy(c fiber.Ctx, teamID string) (*db.PIIPolicy, error) {
	return storedPIIPolicy(h.DB.GetTeamPIIPolicy(c.Context(), h.EncryptionKey, teamID))
}

// storedPIIPolicy turns the result of reading one policy into nil for none and
// keeps an unreadable row, which callers can still replace or remove.
func storedPIIPolicy(p *db.PIIPolicy, err error) (*db.PIIPolicy, error) {
	switch {
	case errors.Is(err, db.ErrNotFound):
		return nil, nil
	case errors.Is(err, db.ErrPIIPolicyUnreadable) && p != nil:
		return p, nil
	}
	return p, err
}

// orgPIIResponse builds the response for an org policy. stored may be nil.
func (h *Handler) orgPIIResponse(orgID string, stored *db.PIIPolicy) piiPolicyResponse {
	g := h.piiGlobal()
	resp := piiPolicyResponse{
		Scope:      db.PIIScopeOrg,
		OrgID:      orgID,
		Active:     h.piiInForce(orgID, "", stored, nil),
		Unreadable: stored != nil && stored.Unreadable,
		Inherited:  piipolicy.GlobalEffective(g).View(true),
		LockedBy:   piipolicy.OrgLocks(g),

		ModelDetection: g.ModelDetection,
	}
	if !resp.Unreadable {
		eff := piipolicy.Merge(g, layerOf(stored), nil).View(true)
		resp.Effective = &eff
	}
	fillStoredPII(&resp, stored)
	return resp
}

// teamPIIResponse builds the response for a team policy. Term lists that the
// org owns (inherited and effective) are shown only when withOrgTerms is set.
func (h *Handler) teamPIIResponse(orgID, teamID string, orgStored, teamStored *db.PIIPolicy, withOrgTerms bool) piiPolicyResponse {
	g := h.piiGlobal()
	orgLayer, teamLayer := layerOf(orgStored), layerOf(teamStored)
	orgEff := piipolicy.Merge(g, orgLayer, nil)
	resp := piiPolicyResponse{
		Scope:      db.PIIScopeTeam,
		OrgID:      orgID,
		TeamID:     teamID,
		Active:     h.piiInForce(orgID, teamID, orgStored, teamStored),
		Unreadable: (orgStored != nil && orgStored.Unreadable) || (teamStored != nil && teamStored.Unreadable),
		Inherited:  orgEff.View(withOrgTerms),
		LockedBy:   piipolicy.TeamLocks(g, orgEff),

		ModelDetection: g.ModelDetection,
	}
	if !resp.Unreadable {
		eff := piipolicy.Merge(g, orgLayer, teamLayer).View(withOrgTerms)
		resp.Effective = &eff
	}
	fillStoredPII(&resp, teamStored)
	return resp
}

// fillStoredPII copies the stored policy fields into resp.
func fillStoredPII(resp *piiPolicyResponse, stored *db.PIIPolicy) {
	resp.Revision = revisionOf(stored)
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

// GetOrgPIIPolicy handles GET /api/v1/orgs/:org_id/pii-policy.
//
// @Summary      Get organization PII policy
// @Description  Returns the stored PII policy of the organization, the global settings it inherits, the effective result and which fields are locked by the global configuration. It needs no license. active is false while this instance does not enforce exactly the stored state; effective, which describes the stored settings, is then not what applies right now. unreadable is set when the stored policy cannot be read; effective is then left out, and an instance refuses the requests that need the PII filter once it has loaded that state, which active reports.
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
// @Description  Replaces the PII policy of the organization. Requires the pii_governance license feature. The global configuration is a floor: an organization cannot turn PII off, or a rule family off, when it is on globally. A switch that equals the stored value is accepted even if the global configuration has changed since it was stored; it has no effect while the floor applies. A stale If-Match is answered with 409 before the document is checked against the floor. Term lists are stored encrypted. A policy the PII filter cannot be built from is refused, also together with the terms of a team policy. 409 also answers a write that another write, of this policy or of a team policy, overtakes while it is processed. 202 with active false means the policy is saved but this instance does not enforce the stored state.
// @Tags         pii
// @Accept       json
// @Produce      json
// @Param        org_id  path      string            true  "Organization ID"
// @Param        body    body      piipolicy.Policy  true  "Policy document"
// @Param        If-Match  header  string  false  "Policy revision from a previous read, quoted or bare, or * (a policy must exist). The write is refused with 409 when the stored policy differs. Without the header the last write wins."
// @Success      200     {object}  piiPolicyResponse
// @Success      202     {object}  piiPolicyResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      409       {object}  swaggerErrorResponse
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
	ifMatch, ok := parsePIIIfMatch(c)
	if !ok {
		return nil
	}
	policy, ok := decodePIIPolicy(c)
	if !ok {
		return nil
	}
	current, curErr := h.storedOrgPIIPolicy(c, orgID)
	if curErr != nil {
		h.Log.ErrorContext(c.Context(), "put org pii policy: stored policy", slog.String("org_id", orgID), slog.String("error", curErr.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	// A stale caller gets the conflict before its document is compared with a
	// policy it has not seen.
	if !ifMatch.matches(current) {
		return apierror.Send(c, fiber.StatusConflict, "pii_policy_conflict", piiConflictMessage)
	}
	if err := piipolicy.ValidateOrg(h.piiGlobal(), policyOf(current), policy); err != nil {
		sendPIIPolicyError(c, err)
		return nil
	}
	builtWith, err := h.checkOrgPIIPolicyBuilds(c, orgID, current, policy)
	if err != nil {
		if errors.Is(err, errPIIPolicyUnbuildable) {
			sendPIIPolicyError(c, err)
			return nil
		}
		h.Log.ErrorContext(c.Context(), "put org pii policy: team policies", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	// The expected row is the one validated against, and the write compares it
	// again inside its transaction.
	stored, err := h.DB.PutPIIPolicy(c.Context(), h.EncryptionKey, db.PutPIIPolicyParams{
		Scope:           db.PIIScopeOrg,
		OrgID:           orgID,
		Policy:          policy,
		UpdatedBy:       keyInfo.UserID,
		ExpectedVersion: versionOf(current),
		ExpectedID:      idOf(current),
		BuiltWith:       builtWith,
	})
	if err != nil {
		status, code, msg := h.piiWriteFailure(c, "put org pii policy", orgID, err)
		return apierror.Send(c, status, code, msg)
	}
	h.auditPIIPolicy(c, orgID, "", db.PIIOrgRead{}, current, stored)
	h.refreshPIIPolicies(c)
	return sendWrittenPIIPolicy(c, h.orgPIIResponse(orgID, stored))
}

// DeleteOrgPIIPolicy handles DELETE /api/v1/orgs/:org_id/pii-policy.
//
// @Summary      Delete organization PII policy
// @Description  Removes the PII policy of the organization, its term lists and author included. It needs no license. Team policies stay and then apply on top of the global configuration. 202 means the policy is removed but this instance does not enforce the stored state yet.
// @Tags         pii
// @Param        org_id  path  string  true  "Organization ID"
// @Param        If-Match  header  string  false  "Policy revision from a previous read, quoted or bare, or * (a policy must exist). The write is refused with 409 when the stored policy differs. Without the header the last write wins."
// @Success      202     "Accepted"
// @Success      204     "No Content"
// @Failure      400       {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      409       {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/pii-policy [delete]
func (h *Handler) DeleteOrgPIIPolicy(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	if _, ok := requireOrgAdmin(c, orgID); !ok {
		return nil
	}
	if !h.requireOrgForPII(c, orgID) {
		return nil
	}
	ifMatch, ok := parsePIIIfMatch(c)
	if !ok {
		return nil
	}
	return h.deletePIIPolicy(c, ifMatch, "delete org pii policy", orgID,
		func() (*db.PIIPolicy, error) { return h.storedOrgPIIPolicy(c, orgID) },
		func() bool { return h.piiInForce(orgID, "", nil, nil) },
		func(expected *db.PIIPolicyRow) (db.PIIPolicyRemoval, error) {
			if h.AuditLogger == nil {
				return db.PIIPolicyRemoval{}, h.DB.DeleteOrgPIIPolicy(c.Context(), orgID, expected)
			}
			return h.DB.RemovePIIPolicy(c.Context(), h.EncryptionKey, db.PIIScopeOrg, orgID, "", expected)
		},
		func(removed db.PIIPolicyRemoval) {
			h.auditPIIPolicyDelete(c, orgID, "", removed.Org, removed.Previous)
		})
}

// deletePIIPolicy runs a policy delete under the caller's precondition and
// writes the response. For a specific revision the policy is loaded and the
// matched row is passed to remove, so a write in between makes the delete
// fail. Without the header and with "*" nothing is read before the delete, so
// the last write wins. deleted receives what remove reports as removed. The
// answer is 204, or 202 when inForce reports that this instance does not
// enforce the stored state after the removal.
func (h *Handler) deletePIIPolicy(c fiber.Ctx, ifMatch piiIfMatch, op, id string,
	load func() (*db.PIIPolicy, error),
	inForce func() bool,
	remove func(*db.PIIPolicyRow) (db.PIIPolicyRemoval, error),
	deleted func(db.PIIPolicyRemoval),
) error {
	var expected *db.PIIPolicyRow
	if ifMatch.present && !ifMatch.anyPolicy {
		current, err := load()
		if err != nil {
			h.Log.ErrorContext(c.Context(), op+": stored policy", slog.String("id", id), slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to load PII policy")
		}
		if !ifMatch.matches(current) {
			return apierror.Send(c, fiber.StatusConflict, "pii_policy_conflict", piiConflictMessage)
		}
		if current == nil {
			return apierror.NotFound(c, "PII policy not found")
		}
		expected = &db.PIIPolicyRow{ID: current.ID, Version: current.Version}
	}
	removed, err := remove(expected)
	switch {
	case err == nil:
		deleted(removed)
		h.refreshPIIPolicies(c)
		if !inForce() {
			return c.Status(fiber.StatusAccepted).Send(nil)
		}
		return c.SendStatus(fiber.StatusNoContent)
	case errors.Is(err, db.ErrConflict), errors.Is(err, db.ErrNotFound) && ifMatch.anyPolicy:
		return apierror.Send(c, fiber.StatusConflict, "pii_policy_conflict", piiConflictMessage)
	case errors.Is(err, db.ErrNotFound):
		return apierror.NotFound(c, "PII policy not found")
	}
	h.Log.ErrorContext(c.Context(), op, slog.String("id", id), slog.String("error", err.Error()))
	return apierror.InternalError(c, "failed to delete PII policy")
}

// GetOrgPIIEffective handles GET /api/v1/orgs/:org_id/pii-policy/effective.
//
// @Summary      Get effective organization PII policy
// @Description  Returns what the stored settings of the organization amount to: global settings merged with the organization policy. Term lists are shown as counts only, except to organization admins. It needs no license. active is false while this instance does not enforce exactly the stored state; effective is then not what applies right now. unreadable is set when the stored policy cannot be read; effective is then left out, and an instance refuses the requests that need the PII filter once it has loaded that state, which active reports.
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
	if resp.Effective != nil && !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		eff := hideTerms(*resp.Effective)
		resp.Effective = &eff
	}
	return c.JSON(effectivePIIResponse(resp))
}

// effectivePIIResponse is the effective policy part of a policy response.
func effectivePIIResponse(resp piiPolicyResponse) piiEffectiveResponse {
	return piiEffectiveResponse{
		Active:         resp.Active,
		Unreadable:     resp.Unreadable,
		Effective:      resp.Effective,
		ModelDetection: resp.ModelDetection,
	}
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
// @Description  Returns the stored PII policy of the team, what it inherits from the global configuration and the organization, the effective result and which fields are locked. Term lists owned by the organization are shown as counts unless the caller is an organization admin. It needs no license. active is false while this instance does not enforce exactly the stored state; effective, which describes the stored settings, is then not what applies right now. unreadable is set when a stored policy that applies cannot be read; effective is then left out, and an instance refuses the requests of the team that need the PII filter once it has loaded that state, which active reports. While the organization policy cannot be read, inherited and locked_by show the global configuration only.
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
	keyInfo, team, ok := h.requireTeamAdmin(c, c.Params("team_id"))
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
// @Description  Replaces the PII policy of the team. Requires the pii_governance license feature. A team policy adds to the organization policy and cannot switch anything off, and a rule family it turns on only adds to what is replaced: a team admin may replace the stored policy only with one that is at least as strict (organization admins may loosen it). It may turn PII and rules on, add always-mask terms and lower the NER thresholds to at most the organization value. A value that equals the stored team value is accepted even if a later organization change has overtaken it; the stricter organization value applies meanwhile. It cannot set never_mask or the context rule. A stale If-Match is answered with 409 before the document is checked against the organization or the stored policy. A policy the PII filter cannot be built from is refused. 409 also answers a write that another write, of this policy or of the organization policy, overtakes while it is processed. Only an organization admin can replace a stored policy that cannot be read. While the organization policy cannot be read, a team write is refused with 409 pii_policy_org_unreadable. 202 with active false means the policy is saved but this instance does not enforce the stored state.
// @Tags         pii
// @Accept       json
// @Produce      json
// @Param        team_id  path      string            true  "Team ID"
// @Param        body     body      piipolicy.Policy  true  "Policy document"
// @Param        If-Match  header  string  false  "Policy revision from a previous read, quoted or bare, or * (a policy must exist). The write is refused with 409 when the stored policy differs. Without the header the last write wins."
// @Success      200      {object}  piiPolicyResponse
// @Success      202      {object}  piiPolicyResponse
// @Failure      400      {object}  swaggerErrorResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      409       {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /teams/{team_id}/pii-policy [put]
func (h *Handler) PutTeamPIIPolicy(c fiber.Ctx) error {
	keyInfo, team, ok := h.requireTeamAdmin(c, c.Params("team_id"))
	if !ok {
		return nil
	}
	if !h.requirePIIGovernance(c) {
		return nil
	}
	ifMatch, ok := parsePIIIfMatch(c)
	if !ok {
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
	// Without the organization policy there is nothing to check a team policy
	// against.
	if orgStored != nil && orgStored.Unreadable {
		return apierror.Send(c, fiber.StatusConflict, "pii_policy_org_unreadable",
			"the organization PII policy cannot be read; an organization admin must replace or remove it first")
	}
	current, curErr := h.storedTeamPIIPolicy(c, team.ID)
	if curErr != nil {
		h.Log.ErrorContext(c.Context(), "put team pii policy: stored policy", slog.String("team_id", team.ID), slog.String("error", curErr.Error()))
		return apierror.InternalError(c, "failed to load PII policy")
	}
	// A stale caller gets the conflict before its document is compared with a
	// policy it has not seen.
	if !ifMatch.matches(current) {
		return apierror.Send(c, fiber.StatusConflict, "pii_policy_conflict", piiConflictMessage)
	}
	orgEff := piipolicy.Merge(h.piiGlobal(), layerOf(orgStored), nil)
	if err := piipolicy.ValidateTeam(orgEff, policyOf(current), policy); err != nil {
		sendPIIPolicyError(c, err)
		return nil
	}
	if current != nil && !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		if current.Unreadable {
			// Whether a replacement is as strict cannot be told.
			return apierror.Send(c, fiber.StatusBadRequest, piipolicy.CodeTightenOnly,
				"the stored policy cannot be read; only an organization admin can replace it")
		}
		// Only an org admin loosens: a team admin may replace the stored team
		// policy only with one that is at least as strict.
		if err := piipolicy.ValidateTeamNotLooser(current.Policy, policy); err != nil {
			sendPIIPolicyError(c, err)
			return nil
		}
	}
	if err := checkTeamPIIPolicyBuilds(h.piiGlobal(), layerOf(orgStored), policy); err != nil {
		sendPIIPolicyError(c, err)
		return nil
	}
	// The write applies only while the stored version is the one validated
	// against; a concurrent change makes it a 409 instead of a lost update.
	// The audit event judges the change against the organization policy the
	// write itself saw, not the one read for validation above.
	var orgRead *db.PIIOrgRead
	if h.AuditLogger != nil {
		orgRead = &db.PIIOrgRead{}
	}
	stored, err := h.DB.PutPIIPolicy(c.Context(), h.EncryptionKey, db.PutPIIPolicyParams{
		OrgRead:         orgRead,
		Scope:           db.PIIScopeTeam,
		OrgID:           team.OrgID,
		TeamID:          team.ID,
		Policy:          policy,
		UpdatedBy:       keyInfo.UserID,
		ExpectedVersion: versionOf(current),
		ExpectedID:      idOf(current),
		BuiltWith:       builtWithOrg(orgStored, policy),
	})
	if err != nil {
		status, code, msg := h.piiWriteFailure(c, "put team pii policy", team.ID, err)
		return apierror.Send(c, status, code, msg)
	}
	if orgRead != nil {
		h.auditPIIPolicy(c, team.OrgID, team.ID, *orgRead, current, stored)
	}
	h.refreshPIIPolicies(c)
	withOrgTerms := auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin)
	return sendWrittenPIIPolicy(c, h.teamPIIResponse(team.OrgID, team.ID, orgStored, stored, withOrgTerms))
}

// DeleteTeamPIIPolicy handles DELETE /api/v1/teams/:team_id/pii-policy.
//
// @Summary      Delete team PII policy
// @Description  Removes the PII policy of the team, its term lists and author included. It needs no license, but an organization admin, because removing a policy loosens it. The organization policy, or without one the global configuration, applies afterwards. 202 means the policy is removed but this instance does not enforce the stored state yet.
// @Tags         pii
// @Param        team_id  path  string  true  "Team ID"
// @Param        If-Match  header  string  false  "Policy revision from a previous read, quoted or bare, or * (a policy must exist). The write is refused with 409 when the stored policy differs. Without the header the last write wins."
// @Success      202      "Accepted"
// @Success      204      "No Content"
// @Failure      400       {object}  swaggerErrorResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      409       {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /teams/{team_id}/pii-policy [delete]
func (h *Handler) DeleteTeamPIIPolicy(c fiber.Ctx) error {
	keyInfo, team, ok := h.requireTeamAdmin(c, c.Params("team_id"))
	if !ok {
		return nil
	}
	if !auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		return apierror.Forbidden(c, "only an organization admin can remove a team PII policy")
	}
	ifMatch, ok := parsePIIIfMatch(c)
	if !ok {
		return nil
	}
	return h.deletePIIPolicy(c, ifMatch, "delete team pii policy", team.ID,
		func() (*db.PIIPolicy, error) { return h.storedTeamPIIPolicy(c, team.ID) },
		func() bool {
			org, err := h.storedOrgPIIPolicy(c, team.OrgID)
			if err != nil {
				h.Log.ErrorContext(c.Context(), "delete team pii policy: org policy", slog.String("team_id", team.ID), slog.String("error", err.Error()))
				return false
			}
			return h.piiInForce(team.OrgID, team.ID, org, nil)
		},
		func(expected *db.PIIPolicyRow) (db.PIIPolicyRemoval, error) {
			if h.AuditLogger == nil {
				return db.PIIPolicyRemoval{}, h.DB.DeleteTeamPIIPolicy(c.Context(), team.ID, expected)
			}
			return h.DB.RemovePIIPolicy(c.Context(), h.EncryptionKey, db.PIIScopeTeam, team.OrgID, team.ID, expected)
		},
		func(removed db.PIIPolicyRemoval) {
			h.auditPIIPolicyDelete(c, team.OrgID, team.ID, removed.Org, removed.Previous)
		})
}

// GetTeamPIIEffective handles GET /api/v1/teams/:team_id/pii-policy/effective.
//
// @Summary      Get effective team PII policy
// @Description  Returns what the stored settings amount to for requests of the team: global settings merged with the organization and team policies. Term lists are shown as counts only, except to organization admins. It needs no license. active is false while this instance does not enforce exactly the stored state; effective is then not what applies right now. unreadable is set when a stored policy that applies cannot be read; effective is then left out, and an instance refuses the requests of the team that need the PII filter once it has loaded that state, which active reports.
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
	keyInfo, team, _, ok := h.requireTeamMember(c, c.Params("team_id"))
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
	return c.JSON(effectivePIIResponse(resp))
}

// piiWriteFailure maps a failed policy write to the status, error code and
// message of the response and logs unexpected failures. A lost optimistic
// check (the policy changed after the caller read it) is a 409.
func (h *Handler) piiWriteFailure(c fiber.Ctx, op, id string, err error) (int, string, string) {
	switch {
	case errors.Is(err, db.ErrConflict):
		return fiber.StatusConflict, "pii_policy_conflict", piiConflictMessage
	case errors.Is(err, db.ErrForeignKey), errors.Is(err, db.ErrNotFound):
		return fiber.StatusNotFound, "not_found", "organization or team not found"
	}
	h.Log.ErrorContext(c.Context(), op, slog.String("id", id), slog.String("error", err.Error()))
	return fiber.StatusInternalServerError, "pii_policy_write_failed", "failed to save PII policy"
}
