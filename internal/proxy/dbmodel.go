package proxy

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/provider"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// ModelFromDB builds the registry entry for a database model row. It is the
// single place that maps db.Model to Model, shared by the startup load and the
// admin API so a live registry update never drops fields (strategy, retries,
// deployments) that the startup load would have set.
//
// apiKey is the already-decrypted model-level upstream key (empty when none),
// fallbackName is the resolved canonical name of the fallback model (empty
// when none). Active deployments are loaded from the database and their keys
// decrypted with encKey; a deployment whose key cannot be decrypted is
// registered without a key and the failure is logged.
func ModelFromDB(ctx context.Context, store *db.DB, encKey []byte, m *db.Model, apiKey, fallbackName string, log *slog.Logger) (Model, error) {
	var aliases []string
	if m.Aliases != "" {
		aliases = strings.Split(m.Aliases, ",")
	}

	var timeout time.Duration
	if m.Timeout != "" {
		if d, err := time.ParseDuration(m.Timeout); err == nil {
			timeout = d
		} else {
			log.LogAttrs(ctx, slog.LevelWarn, "model: invalid timeout string, ignoring",
				slog.String("model", m.Name),
				slog.String("timeout", m.Timeout),
				slog.String("error", err.Error()),
			)
		}
	}

	modelType := m.ModelType
	if modelType == "" {
		modelType = "chat"
	}

	dbDeps, err := store.ListActiveDeployments(ctx, m.ID)
	if err != nil {
		return Model{}, fmt.Errorf("list active deployments for model %s: %w", m.Name, err)
	}
	deployments := make([]Deployment, 0, len(dbDeps))
	for _, dep := range dbDeps {
		var depAPIKey string
		if dep.APIKeyEncrypted != nil && !(dep.Provider == provider.Bedrock && dep.BedrockAuth == provider.BedrockAuthIAM) {
			var decErr error
			depAPIKey, decErr = crypto.DecryptString(*dep.APIKeyEncrypted, encKey, []byte("deployment:"+dep.ID))
			if decErr != nil {
				log.LogAttrs(ctx, slog.LevelError, "failed to decrypt deployment api key",
					slog.String("model", m.Name),
					slog.String("deployment", dep.Name),
					slog.String("error", decErr.Error()),
				)
			}
		}
		deployments = append(deployments, Deployment{
			Name:            dep.Name,
			Provider:        dep.Provider,
			BaseURL:         dep.BaseURL,
			APIKey:          depAPIKey,
			AzureDeployment: dep.AzureDeployment,
			AzureAPIVersion: dep.AzureAPIVersion,
			GCPProject:      dep.GCPProject,
			GCPLocation:     dep.GCPLocation,
			Region:          dep.Region,
			BedrockModelID:  dep.BedrockModelID,
			BedrockAuth:     dep.BedrockAuth,
			BedrockRoleARN:  dep.BedrockRoleARN,
			Weight:          dep.Weight,
			Priority:        dep.Priority,
			PIIFilter:       dep.PIIFilter,
		})
	}

	return Model{
		Name:             m.Name,
		Provider:         m.Provider,
		Type:             modelType,
		BaseURL:          m.BaseURL,
		APIKey:           apiKey,
		Aliases:          aliases,
		MaxContextTokens: m.MaxContextTokens,
		Pricing: config.PricingConfig{
			InputPer1M:       m.InputPricePer1M,
			OutputPer1M:      m.OutputPricePer1M,
			CachedInputPer1M: db.Float64Value(m.CachedInputPricePer1M),
			CacheWritePer1M:  db.Float64Value(m.CacheWritePricePer1M),
		},
		AzureDeployment:   m.AzureDeployment,
		AzureAPIVersion:   m.AzureAPIVersion,
		GCPProject:        m.GCPProject,
		GCPLocation:       m.GCPLocation,
		Region:            m.Region,
		BedrockModelID:    m.BedrockModelID,
		BedrockAuth:       m.BedrockAuth,
		BedrockRoleARN:    m.BedrockRoleARN,
		Timeout:           timeout,
		DropParams:        m.DropParams,
		Strategy:          m.Strategy,
		MaxRetries:        m.MaxRetries,
		Deployments:       deployments,
		FallbackModelName: fallbackName,
		PIIFilter:         m.PIIFilter,
	}, nil
}
