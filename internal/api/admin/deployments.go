package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/modelpattern"
	"github.com/voidmind-io/voidllm/internal/provider"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// createDeploymentRequest is the JSON body accepted by createDeployment.
type createDeploymentRequest struct {
	Name            string `json:"name"`
	Provider        string `json:"provider"`
	BaseURL         string `json:"base_url"`
	APIKey          string `json:"api_key"`
	AzureDeployment string `json:"azure_deployment"`
	AzureAPIVersion string `json:"azure_api_version"`
	// GCPProject is the Google Cloud project ID. Required when provider is "vertex".
	GCPProject string `json:"gcp_project"`
	// GCPLocation is the Google Cloud region (e.g. "us-central1"). Required when provider is "vertex".
	GCPLocation string `json:"gcp_location"`
	// Region is the AWS region (e.g. "eu-central-1"). Required when provider is "bedrock".
	Region string `json:"region"`
	// BedrockModelID is the Bedrock model ID, inference profile ID or ARN. Required when provider is "bedrock".
	BedrockModelID string `json:"bedrock_model_id"`
	// BedrockAuth selects the Bedrock auth mode: "api_key" (default) or "iam".
	BedrockAuth string `json:"bedrock_auth"`
	// BedrockRoleARN is an optional IAM role to assume. Only valid with bedrock_auth "iam".
	BedrockRoleARN string `json:"bedrock_role_arn"`
	Weight         int    `json:"weight"`
	Priority       int    `json:"priority"`
	// PIIFilter explicitly enables or disables the PII filter for requests
	// routed to this deployment. Omit to inherit from the model or network default.
	PIIFilter *bool `json:"pii_filter,omitempty"`
	// FunctionalProbe overrides the model-level functional health probe flag.
	// Omit to inherit from the model; true probes (real, billable requests),
	// false never probes.
	FunctionalProbe *bool `json:"functional_probe,omitempty"`
}

// updateDeploymentRequest is the JSON body accepted by updateDeployment.
// All fields are optional; a nil pointer means the field is left unchanged.
type updateDeploymentRequest struct {
	Name            *string `json:"name"`
	Provider        *string `json:"provider"`
	BaseURL         *string `json:"base_url"`
	APIKey          *string `json:"api_key"`
	AzureDeployment *string `json:"azure_deployment"`
	AzureAPIVersion *string `json:"azure_api_version"`
	// GCPProject, when non-nil, replaces the stored Google Cloud project ID.
	GCPProject *string `json:"gcp_project"`
	// GCPLocation, when non-nil, replaces the stored Google Cloud region.
	GCPLocation *string `json:"gcp_location"`
	// Region, when non-nil, replaces the stored AWS region.
	Region *string `json:"region"`
	// BedrockModelID, when non-nil, replaces the stored Bedrock model ID.
	BedrockModelID *string `json:"bedrock_model_id"`
	// BedrockAuth, when non-nil, replaces the Bedrock auth mode.
	BedrockAuth *string `json:"bedrock_auth"`
	// BedrockRoleARN, when non-nil, replaces the Bedrock role ARN. An empty
	// string unsets it.
	BedrockRoleARN *string `json:"bedrock_role_arn"`
	Weight         *int    `json:"weight"`
	Priority       *int    `json:"priority"`
	// PIIFilter, when non-nil, replaces the PII filter override for
	// this deployment. Pass true to force the filter on, false to force it off.
	// Omit the field entirely to leave the existing setting unchanged.
	PIIFilter *bool `json:"pii_filter"`
	// FunctionalProbe, when non-nil, replaces the functional health probe
	// override. Omit the field to leave it unchanged; send null to clear it and
	// inherit from the model.
	FunctionalProbe *bool `json:"functional_probe" extensions:"x-nullable"`
}

// deploymentResponse is the JSON representation of a deployment returned by the API.
// The API key is write-only and is never included in responses; HasAPIKey only
// says whether one is stored.
type deploymentResponse struct {
	ID              string `json:"id"`
	ModelID         string `json:"model_id"`
	Name            string `json:"name"`
	Provider        string `json:"provider"`
	BaseURL         string `json:"base_url"`
	AzureDeployment string `json:"azure_deployment,omitempty"`
	AzureAPIVersion string `json:"azure_api_version,omitempty"`
	// GCPProject is the Google Cloud project ID. Non-empty only for provider "vertex".
	GCPProject string `json:"gcp_project,omitempty"`
	// GCPLocation is the Google Cloud region. Non-empty only for provider "vertex".
	GCPLocation string `json:"gcp_location,omitempty"`
	// Region is the AWS region. Non-empty only for provider "bedrock".
	Region string `json:"region,omitempty"`
	// BedrockModelID is the Bedrock model ID. Non-empty only for provider "bedrock".
	BedrockModelID string `json:"bedrock_model_id,omitempty"`
	// BedrockAuth is the Bedrock auth mode. Non-empty only for provider "bedrock".
	BedrockAuth string `json:"bedrock_auth,omitempty"`
	// BedrockRoleARN is the optional IAM role. Non-empty only for provider "bedrock" with iam auth.
	BedrockRoleARN string `json:"bedrock_role_arn,omitempty"`
	Weight         int    `json:"weight"`
	Priority       int    `json:"priority"`
	IsActive       bool   `json:"is_active"`
	// PIIFilter is the per-deployment PII filter override. Nil means
	// inherit from the model-level or network-level default; true forces
	// the filter on; false forces it off.
	PIIFilter *bool `json:"pii_filter,omitempty"`
	// FunctionalProbe is the per-deployment functional health probe override.
	// Nil inherits from the model; true probes; false never probes.
	FunctionalProbe *bool `json:"functional_probe,omitempty"`
	// HasAPIKey is true when an upstream API key is stored for the deployment.
	HasAPIKey bool   `json:"has_api_key"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// deploymentAAD returns the additional authenticated data used when encrypting
// or decrypting a deployment's upstream API key. The deployment ID is used as
// AAD because it is immutable — the key does not need re-encryption on rename.
func deploymentAAD(id string) []byte {
	return []byte("deployment:" + id)
}

// deploymentToResponse converts a db.Deployment to its API wire representation.
func deploymentToResponse(d *db.Deployment) deploymentResponse {
	return deploymentResponse{
		ID:              d.ID,
		ModelID:         d.ModelID,
		Name:            d.Name,
		Provider:        d.Provider,
		BaseURL:         d.BaseURL,
		AzureDeployment: d.AzureDeployment,
		AzureAPIVersion: d.AzureAPIVersion,
		GCPProject:      d.GCPProject,
		GCPLocation:     d.GCPLocation,
		Region:          d.Region,
		BedrockModelID:  d.BedrockModelID,
		BedrockAuth:     bedrockAuthForProvider(d.Provider, d.BedrockAuth),
		BedrockRoleARN:  d.BedrockRoleARN,
		Weight:          d.Weight,
		Priority:        d.Priority,
		IsActive:        d.IsActive,
		PIIFilter:       d.PIIFilter,
		FunctionalProbe: d.FunctionalProbe,
		HasAPIKey:       d.APIKeyEncrypted != nil,
		CreatedAt:       db.CanonicalTimestamp(d.CreatedAt),
		UpdatedAt:       db.CanonicalTimestamp(d.UpdatedAt),
	}
}

// validateDeploymentBaseURL returns a non-empty error message if baseURL does
// not start with http:// or https://. An empty baseURL is rejected except for
// the bedrock provider, where it selects the regional endpoint.
func validateDeploymentBaseURL(baseURL, providerName string) string {
	if baseURL == "" {
		if providerName == provider.Bedrock {
			return ""
		}
		return "base_url is required"
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "base_url must begin with http:// or https://"
	}
	return ""
}

// createDeployment handles POST /api/v1/models/:model_id/deployments.
//
// @Summary      Create a deployment
// @Description  Creates a new upstream deployment for the specified model. The API key is encrypted at rest. Requires system admin. azure_deployment, gcp_project and gcp_location must not contain / \ ? # % .. or control characters, and must not be a single dot (400).
// @Tags         deployments
// @Accept       json
// @Produce      json
// @Param        model_id  path      string                   true  "Model ID"
// @Param        body     body      createDeploymentRequest  true  "Deployment parameters"
// @Success      201      {object}  deploymentResponse
// @Failure      400      {object}  swaggerErrorResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      409      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models/{model_id}/deployments [post]
//
// The API key is encrypted using the deployment ID as AES-GCM additional
// authenticated data (AAD). The deployment and its key are stored by one insert:
// a failure leaves no deployment behind.
func (h *Handler) createDeployment(c fiber.Ctx) error {
	ctx := c.Context()
	modelID := c.Params("model_id")

	parent, err := h.DB.GetModel(ctx, modelID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		h.Log.ErrorContext(ctx, "create deployment: get model", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get model")
	}

	var req createDeploymentRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}

	if strings.TrimSpace(req.Name) == "" {
		return apierror.BadRequest(c, "name is required")
	}
	if db.ContainsTombstoneMarker(req.Name) {
		return apierror.BadRequest(c, `name must not contain ":deleted:"`)
	}
	if req.Provider == "" {
		return apierror.BadRequest(c, "provider is required")
	}
	if !provider.ValidProviders[req.Provider] {
		return apierror.BadRequest(c, "provider must be one of: "+strings.Join(provider.Names(), ", "))
	}
	if msg := validateDeploymentBaseURL(req.BaseURL, req.Provider); msg != "" {
		return apierror.BadRequest(c, msg)
	}
	if msg := validateUpstreamPathFields(&req.AzureDeployment, &req.GCPProject, &req.GCPLocation); msg != "" {
		return apierror.BadRequest(c, msg)
	}
	if parent.MatchPrefix && modelpattern.IsValidPattern(parent.Name) {
		if msg, perr := h.patternDeploymentMessage(ctx, parent.ID, "", req.Provider); perr != nil {
			h.Log.ErrorContext(ctx, "create deployment: list deployments", slog.String("error", perr.Error()))
			return apierror.InternalError(c, "failed to get model deployments")
		} else if msg != "" {
			return apierror.BadRequest(c, msg)
		}
	}
	if req.Provider == provider.Bedrock {
		if msg := validateBedrockFields(req.Region, req.BedrockModelID, parent.ModelType); msg != "" {
			return apierror.BadRequest(c, msg)
		}
		if msg := provider.ValidateBedrockAuth(req.BedrockAuth, req.BedrockRoleARN, req.APIKey != ""); msg != "" {
			return apierror.BadRequest(c, msg)
		}
		if !provider.ValidBedrockBaseURLShape(req.BaseURL) {
			return apierror.BadRequest(c, "base_url must not contain a query string or fragment")
		}
		if msg := bedrockIAMEndpointMessage(req.BedrockAuth, req.BaseURL, req.Region); msg != "" {
			return apierror.BadRequest(c, msg)
		}
	} else if req.BedrockAuth != "" || req.BedrockRoleARN != "" {
		return apierror.BadRequest(c, "bedrock_auth and bedrock_role_arn are only valid for the bedrock provider")
	}

	var sealKey db.KeySealer
	if req.APIKey != "" {
		sealKey = func(id string) (string, error) {
			return crypto.EncryptString(req.APIKey, h.EncryptionKey, deploymentAAD(id))
		}
	}
	dep, err := h.DB.CreateDeployment(ctx, db.CreateDeploymentParams{
		ModelID:         modelID,
		Name:            req.Name,
		Provider:        req.Provider,
		BaseURL:         req.BaseURL,
		SealAPIKey:      sealKey,
		AzureDeployment: req.AzureDeployment,
		AzureAPIVersion: req.AzureAPIVersion,
		GCPProject:      req.GCPProject,
		GCPLocation:     req.GCPLocation,
		Region:          req.Region,
		BedrockModelID:  req.BedrockModelID,
		BedrockAuth:     req.BedrockAuth,
		BedrockRoleARN:  req.BedrockRoleARN,
		Weight:          req.Weight,
		Priority:        req.Priority,
		PIIFilter:       req.PIIFilter,
		FunctionalProbe: req.FunctionalProbe,
	})
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "a deployment with this name already exists for this model")
		}
		if errors.Is(err, db.ErrReservedValue) {
			return apierror.BadRequest(c, `name must not contain ":deleted:"`)
		}
		h.Log.ErrorContext(ctx, "create deployment: store", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to create deployment")
	}

	// Reload the local registry immediately so deployment changes (including
	// pii_filter, functional_probe) take effect on this instance without waiting
	// for a restart.
	// Redis publish below covers other instances in a multi-node setup.
	if h.ReloadModels != nil {
		if reloadErr := h.ReloadModels(ctx); reloadErr != nil {
			h.Log.ErrorContext(ctx, "create deployment: reload models", slog.String("error", reloadErr.Error()))
		}
	}
	if h.Redis != nil {
		if pubErr := h.Redis.PublishInvalidation(ctx, voidredis.ChannelModels, "reload"); pubErr != nil {
			h.Log.ErrorContext(ctx, "create deployment: publish invalidation", slog.String("error", pubErr.Error()))
		}
	}

	return c.Status(fiber.StatusCreated).JSON(deploymentToResponse(dep))
}

// listDeployments handles GET /api/v1/models/:model_id/deployments.
//
// @Summary      List deployments
// @Description  Returns all non-deleted deployments for the specified model, ordered by priority. Requires system admin.
// @Tags         deployments
// @Produce      json
// @Param        model_id  path      string  true  "Model ID"
// @Success      200      {array}   deploymentResponse
// @Failure      401      {object}  swaggerErrorResponse
// @Failure      403      {object}  swaggerErrorResponse
// @Failure      404      {object}  swaggerErrorResponse
// @Failure      500      {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models/{model_id}/deployments [get]
func (h *Handler) listDeployments(c fiber.Ctx) error {
	ctx := c.Context()
	modelID := c.Params("model_id")

	if _, err := h.DB.GetModel(ctx, modelID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		h.Log.ErrorContext(ctx, "list deployments: get model", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get model")
	}

	deps, err := h.DB.ListDeployments(ctx, modelID)
	if err != nil {
		h.Log.ErrorContext(ctx, "list deployments", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to list deployments")
	}

	resp := make([]deploymentResponse, len(deps))
	for i := range deps {
		resp[i] = deploymentToResponse(&deps[i])
	}

	return c.JSON(resp)
}

// updateDeployment handles PATCH /api/v1/models/:model_id/deployments/:deployment_id.
// Only non-nil fields are updated. When the API key is changed the new value
// is encrypted using the stable deployment ID as AAD.
//
// @Summary      Update a deployment
// @Description  Partially updates a deployment and publishes a registry reload. Requires system admin. The API key has to be entered again when the provider or the address changes: a change of provider, scheme, host, port or path of base_url, including its query or fragment (for Bedrock without base_url also of region), on a deployment with a stored key is refused with 400 api_key_required unless the request carries api_key, where an empty string removes the stored key. azure_deployment, gcp_project and gcp_location must not contain / \ ? # % .. or control characters, and must not be a single dot (400). 409 is returned when the destination was changed concurrently.
// @Tags         deployments
// @Accept       json
// @Produce      json
// @Param        modelId       path      string                   true  "Model ID"
// @Param        deployment_id  path      string                   true  "Deployment ID"
// @Param        body          body      updateDeploymentRequest  true  "Fields to update"
// @Success      200           {object}  deploymentResponse
// @Failure      400           {object}  swaggerErrorResponse
// @Failure      401           {object}  swaggerErrorResponse
// @Failure      403           {object}  swaggerErrorResponse
// @Failure      404           {object}  swaggerErrorResponse
// @Failure      409           {object}  swaggerErrorResponse
// @Failure      500           {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models/{model_id}/deployments/{deployment_id} [patch]
func (h *Handler) updateDeployment(c fiber.Ctx) error {
	ctx := c.Context()
	modelID := c.Params("model_id")
	deploymentID := c.Params("deployment_id")

	parent, err := h.DB.GetModel(ctx, modelID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		h.Log.ErrorContext(ctx, "update deployment: get model", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get model")
	}

	dep, err := h.DB.GetDeployment(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "deployment not found")
		}
		h.Log.ErrorContext(ctx, "update deployment: get deployment", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get deployment")
	}
	if dep.ModelID != modelID {
		return apierror.Send(c, fiber.StatusNotFound, "not_found", "deployment not found")
	}

	var req updateDeploymentRequest
	if err := c.Bind().JSON(&req); err != nil {
		return apierror.BadRequest(c, "invalid request body")
	}
	// Capture body bytes for field-presence detection before any further
	// processing. c.Body() is safe to call after Bind().JSON() in Fiber v3.
	rawBody := append([]byte(nil), c.Body()...)
	piiPresent, piiIsNull := parsePIIFilterField(rawBody)
	fpPresent, fpIsNull := parseTriStateField(rawBody, "functional_probe")

	if req.Name != nil && strings.TrimSpace(*req.Name) == "" {
		return apierror.BadRequest(c, "name is required")
	}
	if req.Name != nil && db.ContainsTombstoneMarker(*req.Name) {
		return apierror.BadRequest(c, `name must not contain ":deleted:"`)
	}
	if req.Provider != nil && !provider.ValidProviders[*req.Provider] {
		return apierror.BadRequest(c, "provider must be one of: "+strings.Join(provider.Names(), ", "))
	}
	if msg := validateUpstreamPathFields(req.AzureDeployment, req.GCPProject, req.GCPLocation); msg != "" {
		return apierror.BadRequest(c, msg)
	}

	// Validate the merged (existing + request) values so a partial update
	// cannot leave the deployment in an invalid state.
	mergedProvider := dep.Provider
	if req.Provider != nil {
		mergedProvider = *req.Provider
	}
	mergedBaseURL := dep.BaseURL
	if req.BaseURL != nil {
		mergedBaseURL = *req.BaseURL
	}
	if msg := validateDeploymentBaseURL(mergedBaseURL, mergedProvider); msg != "" {
		return apierror.BadRequest(c, msg)
	}
	if parent.MatchPrefix && modelpattern.IsValidPattern(parent.Name) {
		if msg, perr := h.patternDeploymentMessage(ctx, parent.ID, deploymentID, mergedProvider); perr != nil {
			h.Log.ErrorContext(ctx, "update deployment: list deployments", slog.String("error", perr.Error()))
			return apierror.InternalError(c, "failed to get model deployments")
		} else if msg != "" {
			return apierror.BadRequest(c, msg)
		}
	}
	if mergedProvider == provider.Bedrock {
		mergedRegion := dep.Region
		if req.Region != nil {
			mergedRegion = *req.Region
		}
		mergedModelID := dep.BedrockModelID
		if req.BedrockModelID != nil {
			mergedModelID = *req.BedrockModelID
		}
		if msg := validateBedrockFields(mergedRegion, mergedModelID, parent.ModelType); msg != "" {
			return apierror.BadRequest(c, msg)
		}
		if msg := validateBedrockAuthUpdate(
			dep.BedrockAuth, dep.BedrockRoleARN, dep.APIKeyEncrypted != nil,
			req.Provider != nil && dep.Provider != provider.Bedrock,
			req.BedrockAuth, req.BedrockRoleARN, req.APIKey,
		); msg != "" {
			return apierror.BadRequest(c, msg)
		}
		if !provider.ValidBedrockBaseURLShape(mergedBaseURL) {
			return apierror.BadRequest(c, "base_url must not contain a query string or fragment")
		}
		mergedAuth := dep.BedrockAuth
		if req.BedrockAuth != nil {
			mergedAuth = *req.BedrockAuth
		}
		if msg := bedrockIAMEndpointMessage(mergedAuth, mergedBaseURL, mergedRegion); msg != "" {
			return apierror.BadRequest(c, msg)
		}
	} else if (req.BedrockAuth != nil && *req.BedrockAuth != "") || (req.BedrockRoleARN != nil && *req.BedrockRoleARN != "") {
		return apierror.BadRequest(c, "bedrock_auth and bedrock_role_arn are only valid for the bedrock provider")
	}

	// Resolve the tri-state pii_filter semantics:
	//   - key absent in JSON  → do not touch the column (piiPresent=false)
	//   - key present, null   → clear column to NULL    (piiIsNull=true)
	//   - key present, bool   → write the bool value
	var piiFilter *bool
	var clearPIIFilter bool
	if piiPresent {
		if piiIsNull {
			clearPIIFilter = true
		} else {
			piiFilter = req.PIIFilter
		}
	}

	// Resolve the tri-state functional_probe semantics exactly like pii_filter.
	var functionalProbe *bool
	var clearFunctionalProbe bool
	if fpPresent {
		if fpIsNull {
			clearFunctionalProbe = true
		} else {
			functionalProbe = req.FunctionalProbe
		}
	}

	stored := upstreamTarget{provider: dep.Provider, baseURL: dep.BaseURL, region: dep.Region}
	guard, refused := guardKeyDestination(stored, dep.APIKeyEncrypted != nil,
		req.Provider, req.BaseURL, req.Region, req.APIKey)
	if refused {
		return apierror.Send(c, fiber.StatusBadRequest, "api_key_required", apiKeyRequiredMessage)
	}

	params := db.UpdateDeploymentParams{
		Guard:                guard,
		Name:                 req.Name,
		Provider:             req.Provider,
		BaseURL:              req.BaseURL,
		AzureDeployment:      req.AzureDeployment,
		AzureAPIVersion:      req.AzureAPIVersion,
		GCPProject:           req.GCPProject,
		GCPLocation:          req.GCPLocation,
		Region:               req.Region,
		BedrockModelID:       req.BedrockModelID,
		BedrockAuth:          req.BedrockAuth,
		BedrockRoleARN:       req.BedrockRoleARN,
		Weight:               req.Weight,
		Priority:             req.Priority,
		PIIFilter:            piiFilter,
		ClearPIIFilter:       clearPIIFilter,
		FunctionalProbe:      functionalProbe,
		ClearFunctionalProbe: clearFunctionalProbe,
	}

	if params.BedrockAuth != nil && *params.BedrockAuth == "" {
		apiKeyMode := provider.BedrockAuthAPIKey
		params.BedrockAuth = &apiKeyMode
	}
	if req.Provider != nil && *req.Provider != provider.Bedrock && dep.Provider == provider.Bedrock {
		// Leaving bedrock: reset the bedrock-only auth settings.
		apiKeyMode, noRole := provider.BedrockAuthAPIKey, ""
		params.BedrockAuth = &apiKeyMode
		params.BedrockRoleARN = &noRole
	}

	if req.APIKey != nil && *req.APIKey == "" {
		// An explicitly empty api_key clears the stored key.
		params.ClearAPIKey = true
	} else if req.APIKey != nil {
		enc, encErr := crypto.EncryptString(*req.APIKey, h.EncryptionKey, deploymentAAD(deploymentID))
		if encErr != nil {
			h.Log.ErrorContext(ctx, "update deployment: encrypt api key", slog.String("error", encErr.Error()))
			return apierror.InternalError(c, "failed to encrypt api key")
		}
		params.APIKeyEncrypted = &enc
	}

	dep, err = h.DB.UpdateDeployment(ctx, deploymentID, params)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "deployment not found")
		}
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "a deployment with this name already exists for this model")
		}
		if errors.Is(err, db.ErrReservedValue) {
			return apierror.BadRequest(c, `name must not contain ":deleted:"`)
		}
		if errors.Is(err, db.ErrDestinationChanged) {
			return apierror.Conflict(c, "server destination changed, retry")
		}
		h.Log.ErrorContext(ctx, "update deployment", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to update deployment")
	}

	// Reload the local registry immediately so deployment changes (including
	// pii_filter, functional_probe) take effect on this instance without waiting
	// for a restart.
	// Redis publish below covers other instances in a multi-node setup.
	if h.ReloadModels != nil {
		if reloadErr := h.ReloadModels(ctx); reloadErr != nil {
			h.Log.ErrorContext(ctx, "update deployment: reload models", slog.String("error", reloadErr.Error()))
		}
	}
	if h.Redis != nil {
		if pubErr := h.Redis.PublishInvalidation(ctx, voidredis.ChannelModels, "reload"); pubErr != nil {
			h.Log.ErrorContext(ctx, "update deployment: publish invalidation", slog.String("error", pubErr.Error()))
		}
	}

	return c.JSON(deploymentToResponse(dep))
}

// deleteDeployment handles DELETE /api/v1/models/:model_id/deployments/:deployment_id.
// The deployment is soft-deleted; it is no longer returned by list or proxy calls.
//
// @Summary      Delete a deployment
// @Description  Soft-deletes a deployment and publishes a registry reload. Requires system admin.
// @Tags         deployments
// @Param        modelId       path  string  true  "Model ID"
// @Param        deployment_id  path  string  true  "Deployment ID"
// @Success      204           "No Content"
// @Failure      401           {object}  swaggerErrorResponse
// @Failure      403           {object}  swaggerErrorResponse
// @Failure      404           {object}  swaggerErrorResponse
// @Failure      500           {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /models/{model_id}/deployments/{deployment_id} [delete]
func (h *Handler) deleteDeployment(c fiber.Ctx) error {
	ctx := c.Context()
	modelID := c.Params("model_id")
	deploymentID := c.Params("deployment_id")

	if _, err := h.DB.GetModel(ctx, modelID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "model not found")
		}
		h.Log.ErrorContext(ctx, "delete deployment: get model", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get model")
	}

	dep, err := h.DB.GetDeployment(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "deployment not found")
		}
		h.Log.ErrorContext(ctx, "delete deployment: get deployment", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to get deployment")
	}
	if dep.ModelID != modelID {
		return apierror.Send(c, fiber.StatusNotFound, "not_found", "deployment not found")
	}

	if err := h.DB.DeleteDeployment(ctx, deploymentID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return apierror.NotFound(c, "deployment not found")
		}
		if errors.Is(err, db.ErrConflict) {
			return apierror.Conflict(c, "delete blocked: another row occupies the reserved deleted-name for this record; rename it and retry")
		}
		h.Log.ErrorContext(ctx, "delete deployment", slog.String("error", err.Error()))
		return apierror.InternalError(c, "failed to delete deployment")
	}

	// Reload the local registry immediately so the deleted deployment is no
	// longer used for routing on this instance without waiting for a restart.
	// Redis publish below covers other instances in a multi-node setup.
	if h.ReloadModels != nil {
		if reloadErr := h.ReloadModels(ctx); reloadErr != nil {
			h.Log.ErrorContext(ctx, "delete deployment: reload models", slog.String("error", reloadErr.Error()))
		}
	}
	if h.Redis != nil {
		if pubErr := h.Redis.PublishInvalidation(ctx, voidredis.ChannelModels, "reload"); pubErr != nil {
			h.Log.ErrorContext(ctx, "delete deployment: publish invalidation", slog.String("error", pubErr.Error()))
		}
	}

	return c.SendStatus(fiber.StatusNoContent)
}

// patternDeploymentMessage checks a deployment provider against the rules of a
// pattern entry: it must take the requested model id as the upstream id and
// match the provider of every other deployment of the entry (exceptID is the
// deployment being updated, empty on create). It returns a 400 message, or an
// empty string when the provider is fine.
func (h *Handler) patternDeploymentMessage(ctx context.Context, modelID, exceptID, providerName string) (string, error) {
	if !modelpattern.AllowedProvider(providerName) {
		return "deployment provider " + providerName + " cannot back a pattern entry; its upstream model id is not the requested id", nil
	}
	deps, err := h.DB.ListDeployments(ctx, modelID)
	if err != nil {
		return "", fmt.Errorf("list deployments: %w", err)
	}
	for i := range deps {
		if deps[i].ID != exceptID && deps[i].Provider != providerName {
			return "all deployments of a pattern entry must use the same provider", nil
		}
	}
	return "", nil
}
