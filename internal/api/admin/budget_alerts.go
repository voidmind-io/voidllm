// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/voidmind-io/voidllm/internal/alerts"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

const (
	// budgetAlertNameMax is the longest channel name in characters.
	budgetAlertNameMax = 100
	// budgetAlertURLMax is the longest destination URL in bytes.
	budgetAlertURLMax = 2048
	// budgetAlertMaxThresholds is the most thresholds one channel may have.
	budgetAlertMaxThresholds = 5
	// budgetAlertDefaultEventLimit and budgetAlertMaxEventLimit bound the
	// event history page size.
	budgetAlertDefaultEventLimit = 50
	budgetAlertMaxEventLimit     = 200
	// budgetAlertTestTimeout bounds the test delivery.
	budgetAlertTestTimeout = 15 * time.Second
	// budgetAlertTestCooldown is the minimum time between two tests of one
	// channel.
	budgetAlertTestCooldown = 10 * time.Second
	// budgetAlertTestConcurrency caps the tests running at once.
	budgetAlertTestConcurrency = 4
)

// defaultBudgetAlertThresholds are the thresholds of a channel created
// without any.
var defaultBudgetAlertThresholds = []int{80, 100}

// budgetAlertScopes are the scope kinds a channel may be restricted to.
var budgetAlertScopes = []string{"org", "team", "user", "key"}

// budgetAlertChannelResponse is the JSON representation of a channel. The
// destination URL and signing secret are never returned; signing_secret is
// only present once, on create and on rotation.
type budgetAlertChannelResponse struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Kind             string   `json:"kind"`
	URLHint          string   `json:"url_hint"`
	HasSigningSecret bool     `json:"has_signing_secret"`
	Thresholds       []int    `json:"thresholds"`
	Scopes           []string `json:"scopes"`
	Enabled          bool     `json:"enabled"`
	CreatedAt        string   `json:"created_at"`
	UpdatedAt        string   `json:"updated_at"`
	// SigningSecret is the HMAC key of a webhook channel, shown once.
	SigningSecret string `json:"signing_secret,omitempty"`
}

// budgetAlertListResponse is the envelope of the channel list.
type budgetAlertListResponse struct {
	Data []budgetAlertChannelResponse `json:"data"`
}

// createBudgetAlertRequest is the JSON body of CreateBudgetAlertChannel.
type createBudgetAlertRequest struct {
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	URL        string   `json:"url"`
	Thresholds *[]int   `json:"thresholds"`
	Scopes     []string `json:"scopes"`
	Enabled    *bool    `json:"enabled"`
}

// updateBudgetAlertRequest is the JSON body of UpdateBudgetAlertChannel. An
// omitted or empty URL keeps the stored one.
type updateBudgetAlertRequest struct {
	Name                *string   `json:"name"`
	URL                 string    `json:"url"`
	Thresholds          *[]int    `json:"thresholds"`
	Scopes              *[]string `json:"scopes"`
	Enabled             *bool     `json:"enabled"`
	RotateSigningSecret bool      `json:"rotate_signing_secret"`
}

// testBudgetAlertResponse is the result of TestBudgetAlertChannel.
type testBudgetAlertResponse struct {
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code"`
	Error      string `json:"error"`
}

// budgetAlertEventResponse is one entry of the alert history.
type budgetAlertEventResponse struct {
	ID            string  `json:"id"`
	ChannelID     string  `json:"channel_id"`
	ChannelName   string  `json:"channel_name"`
	Scope         string  `json:"scope"`
	ScopeID       string  `json:"scope_id"`
	ScopeName     string  `json:"scope_name"`
	Metric        string  `json:"metric"`
	Window        string  `json:"window"`
	Threshold     int     `json:"threshold"`
	Status        string  `json:"status"`
	Attempts      int     `json:"attempts"`
	LastErrorCode string  `json:"last_error_code"`
	CreatedAt     string  `json:"created_at"`
	SentAt        *string `json:"sent_at"`
}

// budgetAlertEventListResponse is the envelope of the event history.
type budgetAlertEventListResponse struct {
	Data []budgetAlertEventResponse `json:"data"`
}

// budgetAlertLicensed reports whether the license allows budget alerts.
func (h *Handler) budgetAlertLicensed() bool {
	return h.License != nil && license.CostBudgetsEnabled(h.License.Load())
}

// sendAlertsUnlicensed sends the 403 returned for licensed-only operations.
func sendAlertsUnlicensed(c fiber.Ctx) error {
	return apierror.Send(c, fiber.StatusForbidden, "feature_unavailable", "budget alerts require a Pro license")
}

// validateBudgetAlertName trims and checks a channel name.
func validateBudgetAlertName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := len([]rune(name)); n < 1 || n > budgetAlertNameMax {
		return "", fmt.Errorf("name must be 1-%d characters", budgetAlertNameMax)
	}
	return name, nil
}

// validateBudgetAlertThresholds checks the thresholds and returns them sorted.
func validateBudgetAlertThresholds(in []int) ([]int, error) {
	if len(in) < 1 || len(in) > budgetAlertMaxThresholds {
		return nil, fmt.Errorf("thresholds must contain 1-%d values", budgetAlertMaxThresholds)
	}
	out := slices.Clone(in)
	slices.Sort(out)
	for i, v := range out {
		if v < 1 || v > 100 {
			return nil, errors.New("thresholds must be between 1 and 100")
		}
		if i > 0 && out[i-1] == v {
			return nil, errors.New("thresholds must be unique")
		}
	}
	return out, nil
}

// validateBudgetAlertScopes checks the scope filter and returns it without
// duplicates, in canonical order. An empty filter means all scopes.
func validateBudgetAlertScopes(in []string) ([]string, error) {
	for _, s := range in {
		if !slices.Contains(budgetAlertScopes, s) {
			return nil, errors.New("scopes must be a subset of org, team, user, key")
		}
	}
	out := []string{}
	for _, s := range budgetAlertScopes {
		if slices.Contains(in, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

// validateBudgetAlertURL checks a destination URL: https (http only when
// private URLs are allowed), a host, no credentials and no internal address.
func validateBudgetAlertURL(ctx context.Context, resolver HostResolver, raw string, policy mcp.SSRFPolicy) error {
	if raw == "" || len(raw) > budgetAlertURLMax {
		return fmt.Errorf("url must be 1-%d characters", budgetAlertURLMax)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return errors.New("url is not valid")
	}
	if u.User != nil {
		return errors.New("url must not contain credentials")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && policy.AllowAll:
	default:
		return errors.New("url must use https")
	}
	if err := validateMCPServerURL(ctx, resolver, raw, policy); err != nil {
		return err
	}
	return nil
}

// budgetAlertURLHint returns the host of the channel's destination with an
// ellipsis for the path, e.g. "hooks.slack.com/…". It is empty when the URL
// cannot be decrypted.
func (h *Handler) budgetAlertURLHint(ch *db.BudgetAlertChannel) string {
	raw, err := crypto.DecryptString(ch.URLEnc, h.EncryptionKey, alerts.URLAAD(ch.OrgID, ch.ID))
	if err != nil {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host + "/…"
}

// toBudgetAlertResponse converts a stored channel to its API representation.
func (h *Handler) toBudgetAlertResponse(ch *db.BudgetAlertChannel) budgetAlertChannelResponse {
	resp := budgetAlertChannelResponse{
		ID:               ch.ID,
		Name:             ch.Name,
		Kind:             ch.Kind,
		URLHint:          h.budgetAlertURLHint(ch),
		HasSigningSecret: ch.SigningSecretEnc != "",
		Thresholds:       ch.Thresholds,
		Scopes:           ch.Scopes,
		Enabled:          ch.Enabled,
		CreatedAt:        db.CanonicalTimestamp(ch.CreatedAt),
		UpdatedAt:        db.CanonicalTimestamp(ch.UpdatedAt),
	}
	if resp.Thresholds == nil {
		resp.Thresholds = []int{}
	}
	if resp.Scopes == nil {
		resp.Scopes = []string{}
	}
	return resp
}

// encryptBudgetAlertURL encrypts a destination URL bound to its channel.
func (h *Handler) encryptBudgetAlertURL(orgID, id, rawURL string) (string, error) {
	enc, err := crypto.EncryptString(rawURL, h.EncryptionKey, alerts.URLAAD(orgID, id))
	if err != nil {
		return "", fmt.Errorf("encrypt url: %w", err)
	}
	return enc, nil
}

// newBudgetAlertSecret generates a signing secret and its ciphertext.
func (h *Handler) newBudgetAlertSecret(orgID, id string) (plain, enc string, err error) {
	plain, err = alerts.NewSigningSecret()
	if err != nil {
		return "", "", err
	}
	enc, err = crypto.EncryptString(plain, h.EncryptionKey, alerts.SecretAAD(orgID, id))
	if err != nil {
		return "", "", fmt.Errorf("encrypt signing secret: %w", err)
	}
	return plain, enc, nil
}

// ListBudgetAlertChannels handles GET /api/v1/orgs/:org_id/budget-alerts.
//
// @Summary      List budget alert channels
// @Description  Returns the budget alert channels of an organization. Destination URLs and signing secrets are never returned.
// @Tags         budget-alerts
// @Produce      json
// @Param        org_id  path      string  true  "Organization ID"
// @Success      200     {object}  budgetAlertListResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/budget-alerts [get]
func (h *Handler) ListBudgetAlertChannels(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	if _, ok := requireOrgAdmin(c, orgID); !ok {
		return nil
	}
	channels, err := h.DB.ListBudgetAlertChannels(c.Context(), orgID)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "list budget alert channels", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list budget alert channels")
	}
	resp := budgetAlertListResponse{Data: make([]budgetAlertChannelResponse, 0, len(channels))}
	for i := range channels {
		resp.Data = append(resp.Data, h.toBudgetAlertResponse(&channels[i]))
	}
	return c.JSON(resp)
}

// CreateBudgetAlertChannel handles POST /api/v1/orgs/:org_id/budget-alerts.
//
// @Summary      Create a budget alert channel
// @Description  Creates a webhook, Slack or Teams channel that receives budget threshold alerts. Webhook channels return a signing secret once. Requires a Pro license.
// @Tags         budget-alerts
// @Accept       json
// @Produce      json
// @Param        org_id  path      string                    true  "Organization ID"
// @Param        body    body      createBudgetAlertRequest  true  "Channel"
// @Success      201     {object}  budgetAlertChannelResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      409     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/budget-alerts [post]
func (h *Handler) CreateBudgetAlertChannel(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	if _, ok := requireOrgAdmin(c, orgID); !ok {
		return nil
	}
	if !h.budgetAlertLicensed() {
		return sendAlertsUnlicensed(c)
	}
	ctx := c.Context()

	var req createBudgetAlertRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	name, err := validateBudgetAlertName(req.Name)
	if err != nil {
		return apierror.BadRequest(c, err.Error())
	}
	if req.Kind != alerts.KindWebhook && req.Kind != alerts.KindSlack && req.Kind != alerts.KindTeams {
		return apierror.BadRequest(c, "kind must be webhook, slack or teams")
	}
	if err := validateBudgetAlertURL(c.Context(), h.hostResolver(), req.URL, h.alertSSRFPolicy()); err != nil {
		return apierror.BadRequest(c, err.Error())
	}
	thresholds := defaultBudgetAlertThresholds
	if req.Thresholds != nil {
		thresholds, err = validateBudgetAlertThresholds(*req.Thresholds)
		if err != nil {
			return apierror.BadRequest(c, err.Error())
		}
	}
	scopes, err := validateBudgetAlertScopes(req.Scopes)
	if err != nil {
		return apierror.BadRequest(c, err.Error())
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	id, err := uuid.NewV7()
	if err != nil {
		return apierror.InternalError(c, "failed to create budget alert channel")
	}
	urlEnc, err := h.encryptBudgetAlertURL(orgID, id.String(), req.URL)
	if err != nil {
		h.Log.ErrorContext(ctx, "create budget alert channel: encrypt", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to protect the destination url")
	}
	secret, secretEnc := "", ""
	if req.Kind == alerts.KindWebhook {
		secret, secretEnc, err = h.newBudgetAlertSecret(orgID, id.String())
		if err != nil {
			h.Log.ErrorContext(ctx, "create budget alert channel: secret", slog.String("org_id", orgID), slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to create a signing secret")
		}
	}

	ch, err := h.DB.CreateBudgetAlertChannel(ctx, orgID, db.BudgetAlertChannelParams{
		ID: id.String(), Name: name, Kind: req.Kind, URLEnc: urlEnc, SigningSecretEnc: secretEnc,
		Thresholds: thresholds, Scopes: scopes, Enabled: enabled,
	})
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "organization not found")
		}
		if errors.Is(err, db.ErrBudgetAlertChannelLimit) {
			return apierror.Conflict(c, fmt.Sprintf("an organization may have at most %d alert channels", db.MaxBudgetAlertChannelsPerOrg))
		}
		h.Log.ErrorContext(ctx, "create budget alert channel", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to create budget alert channel")
	}
	resp := h.toBudgetAlertResponse(ch)
	resp.SigningSecret = secret
	return c.Status(fiber.StatusCreated).JSON(resp)
}

// UpdateBudgetAlertChannel handles PATCH /api/v1/orgs/:org_id/budget-alerts/:id.
//
// @Summary      Update a budget alert channel
// @Description  Changes a channel. An omitted or empty url keeps the stored destination. Enabling a channel requires a Pro license. rotate_signing_secret returns a new signing secret once.
// @Tags         budget-alerts
// @Accept       json
// @Produce      json
// @Param        org_id  path      string                    true  "Organization ID"
// @Param        id      path      string                    true  "Channel ID"
// @Param        body    body      updateBudgetAlertRequest  true  "Changes"
// @Success      200     {object}  budgetAlertChannelResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/budget-alerts/{id} [patch]
func (h *Handler) UpdateBudgetAlertChannel(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	id := c.Params("id")
	if _, ok := requireOrgAdmin(c, orgID); !ok {
		return nil
	}
	ctx := c.Context()

	var req updateBudgetAlertRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	existing, err := h.DB.GetBudgetAlertChannel(ctx, orgID, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "alert channel not found")
		}
		h.Log.ErrorContext(ctx, "update budget alert channel: load", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update budget alert channel")
	}

	var u db.BudgetAlertChannelUpdate
	if req.Name != nil {
		name, err := validateBudgetAlertName(*req.Name)
		if err != nil {
			return apierror.BadRequest(c, err.Error())
		}
		u.Name = &name
	}
	if req.Thresholds != nil {
		thresholds, err := validateBudgetAlertThresholds(*req.Thresholds)
		if err != nil {
			return apierror.BadRequest(c, err.Error())
		}
		u.Thresholds = &thresholds
	}
	if req.Scopes != nil {
		scopes, err := validateBudgetAlertScopes(*req.Scopes)
		if err != nil {
			return apierror.BadRequest(c, err.Error())
		}
		u.Scopes = &scopes
	}
	if req.Enabled != nil {
		if *req.Enabled && !existing.Enabled && !h.budgetAlertLicensed() {
			return sendAlertsUnlicensed(c)
		}
		u.Enabled = req.Enabled
	}
	if req.URL != "" {
		if err := validateBudgetAlertURL(c.Context(), h.hostResolver(), req.URL, h.alertSSRFPolicy()); err != nil {
			return apierror.BadRequest(c, err.Error())
		}
		urlEnc, err := h.encryptBudgetAlertURL(orgID, id, req.URL)
		if err != nil {
			h.Log.ErrorContext(ctx, "update budget alert channel: encrypt", slog.String("org_id", orgID), slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to protect the destination url")
		}
		u.URLEnc = &urlEnc
	}
	secret := ""
	if req.RotateSigningSecret {
		if existing.Kind != alerts.KindWebhook {
			return apierror.BadRequest(c, "only webhook channels have a signing secret")
		}
		var secretEnc string
		var err error
		if secret, secretEnc, err = h.newBudgetAlertSecret(orgID, id); err != nil {
			h.Log.ErrorContext(ctx, "update budget alert channel: secret", slog.String("org_id", orgID), slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to create a signing secret")
		}
		u.SigningSecretEnc = &secretEnc
	}

	ch, err := h.DB.UpdateBudgetAlertChannel(ctx, orgID, id, u)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "alert channel not found")
		}
		h.Log.ErrorContext(ctx, "update budget alert channel", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update budget alert channel")
	}
	resp := h.toBudgetAlertResponse(ch)
	resp.SigningSecret = secret
	return c.JSON(resp)
}

// DeleteBudgetAlertChannel handles DELETE /api/v1/orgs/:org_id/budget-alerts/:id.
//
// @Summary      Delete a budget alert channel
// @Description  Soft-deletes a channel. Its alert history is kept until retention removes it.
// @Tags         budget-alerts
// @Param        org_id  path  string  true  "Organization ID"
// @Param        id      path  string  true  "Channel ID"
// @Success      204     "No Content"
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/budget-alerts/{id} [delete]
func (h *Handler) DeleteBudgetAlertChannel(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	if _, ok := requireOrgAdmin(c, orgID); !ok {
		return nil
	}
	if err := h.DB.DeleteBudgetAlertChannel(c.Context(), orgID, c.Params("id")); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "alert channel not found")
		}
		h.Log.ErrorContext(c.Context(), "delete budget alert channel", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to delete budget alert channel")
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// TestBudgetAlertChannel handles POST /api/v1/orgs/:org_id/budget-alerts/:id/test.
//
// @Summary      Send a test alert
// @Description  Delivers a clearly marked test alert ("test": true) to the channel once, without retries, and reports a coarse outcome: ok, http_error with the status code, or unreachable. Limited to one test per channel every 10 seconds (429 with Retry-After). Requires a Pro license.
// @Tags         budget-alerts
// @Produce      json
// @Param        org_id  path      string  true  "Organization ID"
// @Param        id      path      string  true  "Channel ID"
// @Success      200     {object}  testBudgetAlertResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      404     {object}  swaggerErrorResponse
// @Failure      429     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/budget-alerts/{id}/test [post]
func (h *Handler) TestBudgetAlertChannel(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	if _, ok := requireOrgAdmin(c, orgID); !ok {
		return nil
	}
	if !h.budgetAlertLicensed() {
		return sendAlertsUnlicensed(c)
	}
	if h.AlertSender == nil {
		return apierror.InternalError(c, "alert delivery is not available")
	}
	ctx := c.Context()

	ch, err := h.DB.GetBudgetAlertChannel(ctx, orgID, c.Params("id"))
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "alert channel not found")
		}
		h.Log.ErrorContext(ctx, "test budget alert channel: load", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to test budget alert channel")
	}
	retryAfter, release := h.acquireBudgetAlertTest(ch.ID)
	if release == nil {
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(int(retryAfter.Seconds())+1))
		return apierror.Send(c, fiber.StatusTooManyRequests, "rate_limited", "too many alert tests, try again shortly")
	}
	defer release()

	org, err := h.DB.GetOrg(ctx, orgID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "organization not found")
		}
		h.Log.ErrorContext(ctx, "test budget alert channel: load org", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to test budget alert channel")
	}

	rawURL, err := crypto.DecryptString(ch.URLEnc, h.EncryptionKey, alerts.URLAAD(ch.OrgID, ch.ID))
	if err != nil {
		h.Log.ErrorContext(ctx, "test budget alert channel: decrypt", slog.String("channel_id", ch.ID))
		return apierror.InternalError(c, "failed to read the destination url")
	}
	secret := ""
	if ch.SigningSecretEnc != "" {
		secret, err = crypto.DecryptString(ch.SigningSecretEnc, h.EncryptionKey, alerts.SecretAAD(ch.OrgID, ch.ID))
		if err != nil {
			h.Log.ErrorContext(ctx, "test budget alert channel: decrypt secret", slog.String("channel_id", ch.ID))
			return apierror.InternalError(c, "failed to read the signing secret")
		}
	}

	now := time.Now().UTC()
	eventID := uuid.NewString()
	body, err := alerts.BuildBody(ch.Kind, alerts.Payload{
		ID: eventID, Event: alerts.EventThresholdReached, Test: true,
		Org:   alerts.OrgRef{ID: org.ID, Name: org.Name},
		Scope: "org", ScopeID: org.ID, ScopeName: org.Name,
		Metric: "tokens", Window: "daily", Threshold: 80, Percent: 80,
		Used: "800", Limit: "1000",
		ResetsAt: time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339),
		SentAt:   now.Format(time.RFC3339),
	})
	if err != nil {
		return apierror.InternalError(c, "failed to build the test alert")
	}

	sendCtx, cancel := context.WithTimeout(ctx, budgetAlertTestTimeout)
	defer cancel()
	res := h.AlertSender.Send(sendCtx, alerts.Request{Kind: ch.Kind, URL: rawURL, Secret: secret, EventID: eventID, Body: body})
	return c.JSON(coarseBudgetAlertTestResult(res))
}

// coarseBudgetAlertTestResult reduces a delivery result to what the test
// endpoint may reveal. A caller who can set the destination URL must not be
// able to probe internal networks through detailed errors, so everything that
// is not an HTTP answer is just "unreachable"; the precise code stays in the
// alert history of real deliveries.
func coarseBudgetAlertTestResult(res alerts.Result) testBudgetAlertResponse {
	switch {
	case res.OK:
		return testBudgetAlertResponse{OK: true, StatusCode: res.StatusCode}
	case res.StatusCode > 0:
		return testBudgetAlertResponse{StatusCode: res.StatusCode, Error: "http_error"}
	default:
		return testBudgetAlertResponse{Error: "unreachable"}
	}
}

// acquireBudgetAlertTest reserves a test delivery for a channel. It enforces
// a per-channel cooldown and a small cap on concurrent tests. On success it
// returns a release function; otherwise release is nil and retryAfter says how
// long to wait.
func (h *Handler) acquireBudgetAlertTest(channelID string) (retryAfter time.Duration, release func()) {
	h.alertTestMu.Lock()
	defer h.alertTestMu.Unlock()
	if h.alertTestSem == nil {
		h.alertTestSem = make(chan struct{}, budgetAlertTestConcurrency)
		h.alertTestLast = make(map[string]time.Time)
	}
	now := time.Now()
	for id, at := range h.alertTestLast {
		if now.Sub(at) >= budgetAlertTestCooldown {
			delete(h.alertTestLast, id)
		}
	}
	if at, ok := h.alertTestLast[channelID]; ok {
		return budgetAlertTestCooldown - now.Sub(at), nil
	}
	select {
	case h.alertTestSem <- struct{}{}:
	default:
		return time.Second, nil
	}
	h.alertTestLast[channelID] = now
	return 0, func() { <-h.alertTestSem }
}

// ListBudgetAlertEvents handles GET /api/v1/orgs/:org_id/budget-alerts/events.
//
// @Summary      List budget alert history
// @Description  Returns the most recent alerts of an organization, newest first. Metadata only.
// @Tags         budget-alerts
// @Produce      json
// @Param        org_id  path      string  true   "Organization ID"
// @Param        limit   query     int     false  "Maximum number of events (default 50, max 200)"
// @Success      200     {object}  budgetAlertEventListResponse
// @Failure      400     {object}  swaggerErrorResponse
// @Failure      401     {object}  swaggerErrorResponse
// @Failure      403     {object}  swaggerErrorResponse
// @Failure      500     {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /orgs/{org_id}/budget-alerts/events [get]
func (h *Handler) ListBudgetAlertEvents(c fiber.Ctx) error {
	orgID := c.Params("org_id")
	if _, ok := requireOrgAdmin(c, orgID); !ok {
		return nil
	}
	limit := budgetAlertDefaultEventLimit
	if raw := c.Query("limit", ""); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > budgetAlertMaxEventLimit {
			return apierror.BadRequest(c, fmt.Sprintf("limit must be between 1 and %d", budgetAlertMaxEventLimit))
		}
		limit = n
	}
	events, err := h.DB.ListBudgetAlertEvents(c.Context(), orgID, limit)
	if err != nil {
		h.Log.ErrorContext(c.Context(), "list budget alert events", slog.String("org_id", orgID), slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list budget alert events")
	}
	resp := budgetAlertEventListResponse{Data: make([]budgetAlertEventResponse, 0, len(events))}
	for _, e := range events {
		item := budgetAlertEventResponse{
			ID: e.ID, ChannelID: e.ChannelID, ChannelName: e.ChannelName, Scope: e.Scope, ScopeID: e.ScopeID,
			ScopeName: e.ScopeName, Metric: e.Metric, Window: e.Window, Threshold: e.Threshold, Status: e.Status,
			Attempts: e.Attempts, LastErrorCode: e.LastErrorCode, CreatedAt: db.CanonicalTimestamp(e.CreatedAt),
		}
		if e.SentAt != "" {
			sentAt := db.CanonicalTimestamp(e.SentAt)
			item.SentAt = &sentAt
		}
		resp.Data = append(resp.Data, item)
	}
	return c.JSON(resp)
}
