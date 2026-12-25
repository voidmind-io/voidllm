package admin

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/proxy"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
)

// setLicenseRequest is the JSON body accepted by SetLicense.
type setLicenseRequest struct {
	// Key is the VoidLLM enterprise license JWT issued by voidllm.ai.
	Key string `json:"key"`
}

// setLicenseResponse is the JSON body returned by SetLicense on success.
type setLicenseResponse struct {
	// Status is always "saved" on a successful activation.
	Status string `json:"status"`
	// Message is a human-readable confirmation of the activation.
	Message string `json:"message"`
	// License contains the parsed details of the accepted license.
	License licenseDetail `json:"license"`
	// RestartRequiredFor lists the features that are configured and now
	// licensed but do not run until VoidLLM is restarted: audit_logs,
	// otel_tracing, sso_oidc and multi_instance. Empty when none.
	RestartRequiredFor []string `json:"restart_required_for"`
}

// licenseDetail carries the plan, features, and expiry extracted from a
// successfully validated license JWT.
type licenseDetail struct {
	// Plan is the human-readable tier label embedded in the JWT (e.g. "enterprise").
	Plan string `json:"plan"`
	// Features lists the feature names enabled by the license.
	Features []string `json:"features"`
	// ExpiresAt is the RFC 3339 expiry timestamp, or null for perpetual licenses.
	ExpiresAt *time.Time `json:"expires_at"`
}

// PIINERStatusSource reports the state of model detection. It is implemented
// by *ner.Service.
type PIINERStatusSource interface {
	State() ner.State
}

// licensePIINER is the state of model detection on the license page.
type licensePIINER struct {
	// Mode is managed, sidecar or remote.
	Mode string `json:"mode"`
	// State is ready, license_required (this license does not include a
	// sidecar or remote helper), helper_license_required (the helper has no
	// valid license) or unavailable.
	State string `json:"state"`
}

// licenseFeature is one feature of the catalog as the current license and
// configuration see it.
type licenseFeature struct {
	// ID identifies the feature and never changes.
	ID string `json:"id"`
	// Name is the short English name.
	Name string `json:"name"`
	// Plan is the lowest plan with the feature: community, pro or enterprise.
	Plan string `json:"plan"`
	// Included is true when the current license grants the feature.
	Included bool `json:"included"`
	// State is active, not_configured (included, but the configuration does
	// not switch it on), restart_required, not_included or stops_on_restart
	// (not included, but still running until VoidLLM is restarted; system
	// admins only). It is absent when it is not known, and for callers other
	// than system admins when it depends on configuration they do not see.
	State string `json:"state,omitempty"`
}

// States of a licenseFeature.
const (
	featureActive          = "active"
	featureNotConfigured   = "not_configured"
	featureRestartRequired = "restart_required"
	featureNotIncluded     = "not_included"
	featureStopsOnRestart  = "stops_on_restart"
)

// licenseResponse is the JSON body returned by GetLicense.
type licenseResponse struct {
	// Edition is the product tier: "community", "enterprise", or "dev".
	Edition string `json:"edition"`
	// Plan is the customer-facing tier: "community", "pro", "enterprise", or
	// "dev". Pro licenses report edition "enterprise", so clients should use
	// Plan to tell the tiers apart.
	Plan string `json:"plan"`
	// Valid reports whether the license is currently active.
	Valid bool `json:"valid"`
	// Features lists the enterprise feature names enabled by this license.
	Features []string `json:"features"`
	// ExpiresAt is the RFC 3339 expiry time, or null for perpetual licenses.
	ExpiresAt *time.Time `json:"expires_at"`
	// MaxOrgs is the maximum permitted organization count. -1 means unlimited.
	MaxOrgs int `json:"max_orgs"`
	// MaxTeams is the maximum permitted team count across all organizations.
	// -1 means unlimited.
	MaxTeams int `json:"max_teams"`
	// CustomerID is the opaque customer identifier embedded in an enterprise
	// license. Empty for community and dev licenses.
	CustomerID string `json:"customer_id"`
	// FallbackMaxDepth is the configured maximum fallback chain depth.
	// 0 means fallback chains are disabled even if models have fallback configured.
	FallbackMaxDepth int `json:"fallback_max_depth"`
	// ExpiredTrial is true when the license that expired was a trial, so the UI
	// can tell "trial ended" from a paid license that lapsed.
	ExpiredTrial bool `json:"expired_trial"`
	// TrialUsed is true when a trial has ended on this installation. Unlike
	// expired_trial it stays true after a restart and after another license
	// was activated.
	TrialUsed bool `json:"trial_used"`
	// Trial is true when the license is a time-limited trial.
	Trial bool `json:"trial"`
	// DaysLeft is the number of whole days until expiry, or null for perpetual
	// licenses. It is 0 once the license has expired.
	DaysLeft *int `json:"days_left"`
	// ExpiresInSeconds is the time until expiry by the server clock, rounded
	// up to whole seconds. It is 0 or less once the license has ended and
	// absent for a license without an expiry.
	ExpiresInSeconds *int64 `json:"expires_in_seconds,omitempty"`
	// Expired is true when the license expired while the process was running
	// and the instance reverted to community.
	Expired bool `json:"expired"`
	// RestartRequired is true when startup-gated features (audit logs, SSO,
	// OTel, Redis) were enabled at startup and a restart is needed to disable them
	// after the license expired. It is also true when a connected Redis is no
	// longer included for any other reason, such as a key without multi-instance
	// support replacing one that had it.
	RestartRequired bool `json:"restart_required"`
	// EntitledFeatures lists the features this license grants, including those
	// implied by the plan rather than carried as a claim (multi_instance,
	// pii_ner_service).
	// Clients should use it instead of Features to decide what is available.
	EntitledFeatures []string `json:"entitled_features"`
	// RedisConfigured is true when Redis is enabled in the configuration.
	RedisConfigured bool `json:"redis_configured"`
	// RedisActive is true when this instance is connected to Redis. It is
	// decided at startup.
	RedisActive bool `json:"redis_active"`
	// InstanceID is the stable identifier of this installation, used to prefill
	// the trial form on voidllm.ai. Only system admins receive it; it is empty
	// for other roles.
	InstanceID string `json:"instance_id"`
	// RedisStatus is one of disabled, active, unlicensed, unreachable or
	// config_error. unlicensed means the license did not include
	// multi-instance support at startup; unreachable means Redis did not
	// answer at startup; config_error means the Redis configuration is invalid.
	// With unreachable only the shared budget counter uses Redis once it
	// answers, and only while the license includes multi-instance support.
	RedisStatus string `json:"redis_status"`
	// RedisRestartRequired is true when a restart is needed to match Redis to
	// the license: Redis is active but the license no longer entitles it, or
	// Redis is configured but unused because
	// of the license at startup, and the current license now includes
	// multi-instance support, so a restart activates Redis.
	RedisRestartRequired bool `json:"redis_restart_required"`
	// RestartRequiredFor lists the features that are configured and now
	// licensed but do not run until VoidLLM is restarted: audit_logs,
	// otel_tracing, sso_oidc and multi_instance. Only system admins receive
	// it; the field is absent for other roles and an empty list when nothing
	// is waiting.
	RestartRequiredFor *[]string `json:"restart_required_for,omitempty"`
	// PIINER is the state of model detection. Only system admins receive it;
	// it is absent when model detection is not configured.
	PIINER *licensePIINER `json:"pii_ner,omitempty"`
	// FeatureCatalog lists every product feature, grouped by plan from
	// community to enterprise.
	FeatureCatalog []licenseFeature `json:"feature_catalog"`
}

// restartRequiredFor lists the features that are configured and licensed by
// lic but were not wired at startup for lack of a license.
func (h *Handler) restartRequiredFor(lic license.License) []string {
	out := []string{}
	for _, f := range h.SkippedAtStartup {
		if lic.HasFeature(f) {
			out = append(out, f)
		}
	}
	if h.RedisStatus == RedisStatusUnlicensed && license.MultiInstanceEnabled(lic) {
		out = append(out, license.FeatureMultiInstance)
	}
	return out
}

// featureCatalog returns the feature catalog for lic. pending is the result of
// restartRequiredFor for lic. systemAdmin adds the states that depend on
// configuration only system admins see.
func (h *Handler) featureCatalog(lic license.License, entitled, pending []string, systemAdmin bool) []licenseFeature {
	catalog := license.Catalog()
	out := make([]licenseFeature, len(catalog))
	for i, e := range catalog {
		f := licenseFeature{ID: e.ID, Name: e.Name, Plan: e.Plan, Included: e.IncludedIn(lic, entitled)}
		switch {
		case f.Included:
			f.State, _ = h.featureState(e.ID, entitled, pending, systemAdmin)
		case systemAdmin && h.runsUntilRestart(e.ID):
			f.State = featureStopsOnRestart
		default:
			f.State = featureNotIncluded
		}
		out[i] = f
	}
	return out
}

// runsUntilRestart reports whether the feature id was wired at startup and is
// still running. Nothing checks the license for these after startup, so they
// keep running when it no longer includes them.
func (h *Handler) runsUntilRestart(id string) bool {
	switch id {
	case license.FeatureAuditLogs:
		return h.AuditLogger != nil
	case license.FeatureSSOOIDC:
		return h.SSOProvider != nil
	case license.FeatureOTelTracing:
		return h.OTelActive
	case license.FeatureMultiInstance:
		// An unreachable Redis is not claimed: only the budget counter uses
		// it, and it stops doing so when the license no longer includes it.
		return h.RedisStatus == RedisStatusActive
	}
	return false
}

// featureState returns the state of the included feature id, or "" when it is
// not known or the caller may not see it. pending is the result of
// restartRequiredFor. decided is false for an id that has no case here; every
// catalog entry needs one.
func (h *Handler) featureState(id string, entitled, pending []string, systemAdmin bool) (state string, decided bool) {
	// adminOnly hides a state that follows from configuration which other
	// callers of GET /license do not receive.
	adminOnly := func(state string) (string, bool) {
		if !systemAdmin {
			return "", true
		}
		return state, true
	}

	switch id {
	case license.CatalogProxy, license.CatalogLoadBalancing, license.CatalogUsageTracking,
		license.CatalogUsageExport, license.CatalogModelAccess, license.CatalogRBAC,
		license.CatalogRateLimits, license.CatalogMCPGateway, license.CatalogPlayground,
		license.CatalogMetrics, license.FeatureMultiOrg, license.CatalogUsageAllOrgs,
		license.FeatureCostReports, license.CatalogCostBudgets, license.FeaturePIIGovernance:
		return featureActive, true
	case license.CatalogBudgetAlerts:
		// Alerts are sent only to enabled channels, which live in the
		// database and are not looked up here.
		return "", true
	// The states of multi_instance and fallback_chains follow from
	// redis_status and fallback_max_depth, which every caller receives.
	case license.FeatureMultiInstance:
		switch h.RedisStatus {
		case RedisStatusActive:
			return featureActive, true
		case RedisStatusDisabled, "":
			return featureNotConfigured, true
		case RedisStatusUnlicensed:
			return featureRestartRequired, true
		}
		// Unreachable or misconfigured: configured, but not working.
		return "", true
	case license.FeatureFallbackChains:
		if h.FallbackMaxDepth == 0 {
			return featureNotConfigured, true
		}
		// The role is checked first so that other callers cause no lookup.
		if !systemAdmin || h.Registry == nil {
			return "", true
		}
		return activeIf(h.hasFallbackTarget()), true
	case license.FeatureAuditLogs:
		return adminOnly(startupState(id, pending, h.AuditLogger != nil, h.StartupConfigured.Audit))
	case license.FeatureSSOOIDC:
		return adminOnly(startupState(id, pending, h.SSOProvider != nil, h.StartupConfigured.SSO))
	case license.FeatureOTelTracing:
		return adminOnly(startupState(id, pending, h.OTelActive, h.StartupConfigured.OTel))
	case license.CatalogCodeMode:
		return adminOnly(activeIf(h.CodeModeServer != nil))
	case license.CatalogMCPUserOAuth:
		return adminOnly(activeIf(h.OAuthUser != nil && h.OAuthUser.Enabled()))
	case license.FeaturePIINERService:
		switch {
		case h.PIINER == nil || (h.PIINERMode != config.NERModeSidecar && h.PIINERMode != config.NERModeRemote):
			return adminOnly(featureNotConfigured)
		case h.PIINER.State() == ner.StateReady:
			return adminOnly(featureActive)
		}
		return "", true
	case license.CatalogPIIMasking:
		switch {
		case h.PIIEnabled:
			return adminOnly(featureActive)
		// A stored PII policy can switch masking on for one organization or
		// team, with and without a license, and which ones do is not looked
		// up. With PII rules in the license one can also be stored any time.
		case slices.Contains(entitled, license.FeaturePIIGovernance),
			h.PIIPolicies != nil && h.PIIPolicies.Len() > 0:
			return "", true
		}
		return adminOnly(featureNotConfigured)
	}
	return "", false
}

// hasFallbackTarget reports whether the proxy can resolve a fallback for at
// least one active model. The registry holds only active models.
func (h *Handler) hasFallbackTarget() bool {
	return slices.ContainsFunc(h.Registry.List(), func(m proxy.Model) bool {
		_, ok := h.Registry.FallbackFor(m.Name, map[string]bool{m.Name: true})
		return ok
	})
}

// activeIf returns active when on is true and not_configured otherwise.
func activeIf(on bool) string {
	if on {
		return featureActive
	}
	return featureNotConfigured
}

// startupState is the state of a feature that is only wired at startup. A
// feature that is configured but neither running nor waiting for a restart
// failed to start, which none of the states describes.
func startupState(feature string, pending []string, running, configured bool) string {
	switch {
	case slices.Contains(pending, feature):
		return featureRestartRequired
	case running:
		return featureActive
	case !configured:
		return featureNotConfigured
	}
	return ""
}

// SetLicense handles PUT /api/v1/settings/license.
//
// It validates the provided license key, stores it and hot-swaps the in-memory
// license. The heartbeat is started if it is not running and sends the new key
// from then on. Other instances read the key from the database, at once when
// Redis reports the change and within a minute otherwise.
//
//	@Summary		Set license key
//	@Description	Validates and activates an enterprise license JWT in memory and starts the license heartbeat if it is not running.
//	@Tags			license
//	@Accept			json
//	@Produce		json
//	@Param			body	body		setLicenseRequest	true	"License key payload"
//	@Success		200		{object}	setLicenseResponse
//	@Failure		400		{object}	swaggerErrorResponse
//	@Failure		401		{object}	swaggerErrorResponse
//	@Failure		403		{object}	swaggerErrorResponse
//	@Router			/settings/license [put]
//	@Security		BearerAuth
func (h *Handler) SetLicense(c fiber.Ctx) error {
	var req setLicenseRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	if req.Key == "" {
		return apierror.BadRequest(c, "key is required")
	}

	instanceID, err := license.GetOrCreateInstanceID(c.Context(), h.DB)
	if err != nil {
		h.Log.LogAttrs(c.Context(), slog.LevelError, "set license: instance id unavailable",
			slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to resolve instance id")
	}

	lic, err := license.ValidateKeyForInstance(req.Key, instanceID)
	if err != nil {
		if errors.Is(err, license.ErrTrialWrongInstance) {
			return apierror.BadRequest(c, license.ErrTrialWrongInstance.Error())
		}
		if errors.Is(err, license.ErrInvalidKey) {
			return apierror.BadRequest(c, "invalid license key")
		}
		return apierror.InternalError(c, "license validation failed")
	}

	if endedErr := license.CheckTrialNotEnded(c.Context(), h.DB, lic); endedErr != nil {
		if errors.Is(endedErr, license.ErrTrialEnded) {
			return apierror.BadRequest(c, license.ErrTrialEnded.Error())
		}
		h.Log.LogAttrs(c.Context(), slog.LevelError, "set license: ended trial lookup failed",
			slog.String("error", endedErr.Error()))
		return apierror.InternalError(c, "license validation failed")
	}

	// Persist and swap under one lock so the in-memory license, the stored key
	// and the key the heartbeat sends always belong to the same request, even
	// when a heartbeat refresh or another activation runs concurrently.
	if err := h.License.Activate(lic, req.Key, func() error {
		// The new key overwrites the stored one, the only other trace of a
		// trial that just ran out. Failing to record it must not block the key.
		if recordErr := h.License.RecordReplacedTrial(c.Context(), h.DB, instanceID, lic); recordErr != nil {
			h.Log.LogAttrs(c.Context(), slog.LevelWarn, "set license: failed to persist ended trial",
				slog.String("error", recordErr.Error()))
		}
		return h.DB.SetSetting(c.Context(), "license_jwt", req.Key)
	}); err != nil {
		h.Log.LogAttrs(c.Context(), slog.LevelError, "set license: activation failed",
			slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to persist license")
	}

	// Rebuild the local registry from the database. License gates such as the
	// one on fallback chains read the holder and do not depend on it.
	if h.ReloadModels != nil {
		if err := h.ReloadModels(c.Context()); err != nil {
			h.Log.LogAttrs(c.Context(), slog.LevelError,
				"set license: in-process registry reload failed",
				slog.String("error", err.Error()))
			// Do not return an error to the client - the license is already
			// stored, only the registry is stale. Operators can trigger a
			// manual reload or restart.
		}
	}

	// On multi-instance deployments, have the peers rebuild theirs too.
	if h.Redis != nil {
		if pubErr := h.Redis.PublishInvalidation(c.Context(), voidredis.ChannelModels, "reload"); pubErr != nil {
			h.Log.LogAttrs(c.Context(), slog.LevelWarn, "set license: publish model reload failed",
				slog.String("error", pubErr.Error()),
			)
			// Non-fatal: the in-memory license is already updated above and the
			// local registry has been reloaded. Peers take over the license
			// when they poll the database.
		}
	}

	// Tell the other instances to read the stored key. The message never holds
	// the key, and an instance that misses it polls the database.
	if h.Redis != nil {
		if pubErr := h.Redis.PublishInvalidation(c.Context(), voidredis.ChannelLicense, "reload"); pubErr != nil {
			h.Log.LogAttrs(c.Context(), slog.LevelWarn, "set license: publish license change failed",
				slog.String("error", pubErr.Error()),
			)
		}
	}

	h.LicenseHeartbeat.Activated(c.Context(), req.Key)

	keyInfo := auth.KeyInfoFromCtx(c)
	actorID := ""
	orgID := ""
	if keyInfo != nil {
		actorID = keyInfo.UserID
		orgID = keyInfo.OrgID
	}
	h.Log.LogAttrs(c.Context(), slog.LevelInfo, "license activated via API",
		slog.String("edition", string(lic.Edition())),
		slog.String("actor_id", actorID),
		slog.String("org_id", orgID),
	)

	detail := licenseDetail{
		Plan:     lic.Plan(),
		Features: lic.Features(),
	}
	if !lic.ExpiresAt().IsZero() {
		t := lic.ExpiresAt().UTC()
		detail.ExpiresAt = &t
	}

	return c.JSON(setLicenseResponse{
		Status:  "saved",
		Message: "License activated.",
		License: detail,

		RestartRequiredFor: h.restartRequiredFor(lic),
	})
}

// trialUsed reports whether a trial ended on this installation: one this
// process saw end, or one recorded in the database, which other instances and
// earlier runs write too. A failed read is logged and counts as no record.
func (h *Handler) trialUsed(ctx context.Context) bool {
	if h.LicenseExpiry.WasTrial() {
		return true
	}
	if h.DB == nil {
		return false
	}
	used, err := license.HasEndedTrial(ctx, h.DB)
	if err != nil {
		h.Log.LogAttrs(ctx, slog.LevelWarn, "get license: ended trials unavailable",
			slog.String("error", err.Error()))
	}
	return used
}

// GetLicense godoc
//
//	@Summary		Get license information
//	@Description	Returns the current license edition, status, enabled features, resource limits and the catalog of product features.
//	@Tags			license
//	@Produce		json
//	@Success		200	{object}	licenseResponse
//	@Failure		401	{object}	swaggerErrorResponse
//	@Router			/license [get]
//	@Security		BearerAuth
func (h *Handler) GetLicense(c fiber.Ctx) error {
	lic := h.License.Load()
	// A license can end before the expiry watcher has replaced it. The answer
	// then reports the ended state from the license itself.
	valid := lic.Valid()
	ended := !valid

	resp := licenseResponse{
		Edition:          string(lic.Edition()),
		Plan:             lic.Plan(),
		Valid:            valid,
		Features:         lic.Features(),
		MaxOrgs:          lic.MaxOrgs(),
		MaxTeams:         lic.MaxTeams(),
		FallbackMaxDepth: h.FallbackMaxDepth,
		Trial:            license.IsTrial(lic) && !ended,
	}
	resp.EntitledFeatures = license.EntitledFeatures(lic)
	resp.RedisStatus = h.RedisStatus
	if resp.RedisStatus == "" {
		resp.RedisStatus = RedisStatusDisabled
	}
	resp.RedisConfigured = resp.RedisStatus != RedisStatusDisabled
	resp.RedisActive = resp.RedisStatus == RedisStatusActive
	entitled := license.MultiInstanceEnabled(lic)
	resp.RedisRestartRequired = (resp.RedisStatus == RedisStatusUnlicensed && entitled) ||
		(resp.RedisStatus == RedisStatusActive && !entitled)
	switch {
	case ended:
		resp.Expired = true
		resp.RestartRequired = h.LicenseExpiry.StartupGated()
		resp.ExpiredTrial = license.IsTrial(lic)
	case lic.Edition() == license.EditionCommunity && h.LicenseExpiry.Expired():
		resp.Expired = true
		resp.RestartRequired = h.LicenseExpiry.RestartRequired()
		resp.ExpiredTrial = h.LicenseExpiry.WasTrial()
		if t := h.LicenseExpiry.ExpiredAt().UTC(); !t.IsZero() {
			resp.ExpiresAt = &t
			zero := 0
			resp.DaysLeft = &zero
		}
	}

	resp.TrialUsed = resp.ExpiredTrial || h.trialUsed(c.Context())

	// Whatever ended or replaced the license, a connected Redis it no longer
	// includes stays in use until a restart.
	if resp.RedisStatus == RedisStatusActive && !entitled {
		resp.RestartRequired = true
	}

	// CustomerID is sensitive — only org_admin and above may see it.
	keyInfo := auth.KeyInfoFromCtx(c)
	systemAdmin := keyInfo != nil && auth.HasRole(keyInfo.Role, auth.RoleSystemAdmin)
	pending := h.restartRequiredFor(lic)
	resp.FeatureCatalog = h.featureCatalog(lic, resp.EntitledFeatures, pending, systemAdmin)

	if keyInfo != nil && auth.HasRole(keyInfo.Role, auth.RoleOrgAdmin) {
		resp.CustomerID = lic.CustomerID()
	}

	if systemAdmin {
		instanceID, err := license.GetOrCreateInstanceID(c.Context(), h.DB)
		if err != nil {
			h.Log.LogAttrs(c.Context(), slog.LevelWarn, "get license: instance id unavailable",
				slog.String("error", err.Error()))
		} else {
			resp.InstanceID = instanceID
		}
		resp.RestartRequiredFor = &pending
		if h.PIINER != nil {
			resp.PIINER = &licensePIINER{Mode: h.PIINERMode, State: string(h.PIINER.State())}
		}
	}

	if !lic.ExpiresAt().IsZero() {
		t := lic.ExpiresAt().UTC()
		resp.ExpiresAt = &t
		days := int(time.Until(t) / (24 * time.Hour))
		if days < 0 {
			days = 0
		}
		resp.DaysLeft = &days
	}

	if resp.ExpiresAt != nil {
		left := time.Until(*resp.ExpiresAt)
		seconds := int64(left / time.Second)
		if left%time.Second > 0 {
			seconds++
		}
		resp.ExpiresInSeconds = &seconds
	}

	// The license ran out while the answer was built, so parts of it may
	// disagree. Build it again: an ended license does not become valid.
	if valid && !lic.Valid() {
		return h.GetLicense(c)
	}

	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(resp)
}
