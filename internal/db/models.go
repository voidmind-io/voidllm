package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/dropparams"
	"github.com/voidmind-io/voidllm/internal/provider"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// modelSelectColumns is the ordered column list used in all models SELECT queries.
// It must match the scan order in scanModel exactly.
const modelSelectColumns = "id, name, provider, model_type, base_url, api_key_encrypted, " +
	"max_context_tokens, input_price_per_1m, output_price_per_1m, " +
	"cached_input_price_per_1m, cache_write_price_per_1m, " +
	"azure_deployment, azure_api_version, gcp_project, gcp_location, region, bedrock_model_id, bedrock_auth, bedrock_role_arn, " +
	"is_active, source, created_by, created_at, updated_at, deleted_at, aliases, timeout, " +
	"strategy, max_retries, fallback_model_id, pii_filter, drop_params, probe_model, match_prefix, functional_probe"

// Model represents a model record in the database.
// This is the storage layer representation; see proxy.Model for the in-memory registry type.
type Model struct {
	ID       string
	Name     string
	Provider string
	// "completion", "image", "audio_transcription", or "tts". Defaults to "chat".
	ModelType        string
	BaseURL          string
	APIKeyEncrypted  *string
	MaxContextTokens int
	InputPricePer1M  float64
	OutputPricePer1M float64
	// CachedInputPricePer1M is the price per million cached-read prompt
	// tokens. Nil means not configured (NULL in the DB) — this is genuinely
	// nullable, unlike InputPricePer1M/OutputPricePer1M, because migration
	// 0016 added this column without backfilling existing rows.
	CachedInputPricePer1M *float64
	// CacheWritePricePer1M is the price per million cache-write prompt
	// tokens (Anthropic only). Nil means not configured (NULL in the DB);
	// see CachedInputPricePer1M's doc for why this field is a pointer.
	CacheWritePricePer1M *float64
	AzureDeployment      string
	AzureAPIVersion      string
	// GCPProject is the Google Cloud project ID. Non-empty only for provider "vertex".
	GCPProject string
	// GCPLocation is the Google Cloud region. Non-empty only for provider "vertex".
	GCPLocation string
	// Region is the AWS region. Non-empty only for provider "bedrock".
	Region string
	// BedrockModelID is the Bedrock model ID, inference profile ID or ARN.
	// Non-empty only for provider "bedrock".
	BedrockModelID string
	// BedrockAuth is the Bedrock auth mode ("api_key" or "iam").
	BedrockAuth string
	// BedrockRoleARN is the optional IAM role to assume in "iam" mode.
	BedrockRoleARN string
	IsActive       bool
	Source         string
	CreatedBy      *string
	CreatedAt      string
	UpdatedAt      string
	DeletedAt      *string
	// Aliases is a comma-separated list of alias names, e.g. "default,gpt4".
	// An empty string means no aliases are configured.
	Aliases string
	// Timeout is the per-model upstream timeout as a duration string (e.g. "30s", "2m").
	// An empty string means use the global default.
	Timeout string
	// Strategy is the load balancing strategy used when multiple deployments are
	// configured. Valid values: "round-robin", "weighted", "priority". An empty
	// string means single-deployment (legacy) mode.
	Strategy string
	// MaxRetries is the maximum number of deployments to attempt before returning
	// an error to the caller. 0 means try all available deployments.
	MaxRetries int
	// FallbackModelID is the ID of the model to try when all deployments of
	// this model are unavailable. Nil when no fallback is configured.
	FallbackModelID *string
	// PIIFilter explicitly enables or disables PII anonymization for requests
	// routed to this model. Nil means not set — inherit the network-level default.
	// true enables anonymization; false disables it.
	PIIFilter *bool
	// FunctionalProbe controls functional health probes (real, billable
	// requests) for this model. Nil means follow the global setting; true
	// probes; false never probes.
	FunctionalProbe *bool
	// DropParams lists the request parameters removed from the request body
	// before it is forwarded upstream. Stored comma-joined; nil or empty means none.
	DropParams []string
	// ProbeModel is the concrete model id used for functional health probes of a
	// pattern entry. Empty means no functional probe.
	ProbeModel string
	// MatchPrefix marks the model as a pattern entry: its name ends with a
	// single "*" and it serves every requested id with that prefix. False is an
	// exact name, whatever characters the name contains.
	MatchPrefix bool
}

// KeySealer returns the encrypted upstream API key of a row that is about to be
// inserted. It receives the ID the row is going to get, which the ciphertext is
// bound to, so that the row and its key can be stored by one statement. An
// error aborts the insert.
type KeySealer func(id string) (string, error)

// seal returns the value of the api_key_encrypted column of the new row with
// the given ID: nil when s is nil.
func (s KeySealer) seal(id string) (*string, error) {
	if s == nil {
		return nil, nil
	}
	enc, err := s(id)
	if err != nil {
		return nil, fmt.Errorf("seal api key: %w", err)
	}
	return &enc, nil
}

// CreateModelParams holds the input for creating a model.
type CreateModelParams struct {
	Name      string
	Provider  string
	ModelType *string
	BaseURL   string
	// SealAPIKey, when non-nil, encrypts the upstream API key of the new model.
	SealAPIKey       KeySealer
	MaxContextTokens int
	InputPricePer1M  float64
	OutputPricePer1M float64
	// CachedInputPricePer1M is the price per million cached-read prompt
	// tokens. Zero means "not configured"; new rows always store an explicit
	// value here (never SQL NULL), matching InputPricePer1M/OutputPricePer1M.
	CachedInputPricePer1M float64
	// CacheWritePricePer1M is the price per million cache-write prompt
	// tokens (Anthropic only). Zero means "not configured".
	CacheWritePricePer1M float64
	AzureDeployment      string
	AzureAPIVersion      string
	// GCPProject is the Google Cloud project ID. Required when Provider is "vertex".
	GCPProject string
	// GCPLocation is the Google Cloud region. Required when Provider is "vertex".
	GCPLocation string
	// Region is the AWS region. Required when Provider is "bedrock".
	Region string
	// BedrockModelID is the Bedrock model ID, inference profile ID or ARN.
	// Required when Provider is "bedrock".
	BedrockModelID string
	// BedrockAuth is the Bedrock auth mode ("api_key" or "iam"). Empty is stored as "api_key".
	BedrockAuth string
	// BedrockRoleARN is the optional IAM role to assume in "iam" mode.
	BedrockRoleARN string
	// Source is "yaml" for config-file-sourced models or "api" for Admin API-created models.
	Source    string
	CreatedBy *string
	// Aliases is a comma-separated list of alias names, e.g. "default,gpt4".
	// Pass an empty string when no aliases are required.
	Aliases string
	// Timeout is the per-model upstream timeout as a duration string (e.g. "30s", "2m").
	// Pass an empty string to use the global default.
	Timeout string
	// Strategy is the load balancing strategy. Pass an empty string for
	// single-deployment (legacy) mode.
	Strategy *string
	// MaxRetries is the maximum number of deployments to attempt. 0 means try all.
	MaxRetries *int
	// FallbackModelID is the ID of the fallback model. Nil means no fallback.
	FallbackModelID *string
	// PIIFilter, when non-nil, stores the PII anonymization override for this
	// model. true enables anonymization; false disables it. Nil stores NULL
	// (inherit network-level default).
	PIIFilter *bool
	// FunctionalProbe, when non-nil, stores the functional health probe
	// override for this model. Nil stores NULL (follow the global setting).
	FunctionalProbe *bool
	// DropParams is the list of request parameters to strip before forwarding.
	// Pass an empty or nil slice to store none. Names must already be normalized
	// (see dropparams.Normalize).
	DropParams []string
	// ProbeModel is the concrete model id for functional health probes of a
	// pattern entry. Empty stores none.
	ProbeModel string
	// MatchPrefix stores the model as a pattern entry.
	MatchPrefix bool
}

// UpdateModelParams holds optional fields for updating a model.
// A nil pointer means the field is not changed.
type UpdateModelParams struct {
	Name            *string
	Provider        *string
	ModelType       *string
	BaseURL         *string
	APIKeyEncrypted *string
	// ClearAPIKey, when true, sets the stored API key to NULL regardless of
	// APIKeyEncrypted.
	ClearAPIKey      bool
	MaxContextTokens *int
	InputPricePer1M  *float64
	OutputPricePer1M *float64
	// CachedInputPricePer1M, when non-nil, replaces the stored cached-read
	// price. Set to a pointer to 0 to explicitly configure "no cache
	// discount"; there is no separate clear-to-NULL mechanism, matching
	// InputPricePer1M/OutputPricePer1M.
	CachedInputPricePer1M *float64
	// CacheWritePricePer1M, when non-nil, replaces the stored cache-write price.
	CacheWritePricePer1M *float64
	AzureDeployment      *string
	AzureAPIVersion      *string
	// GCPProject, when non-nil, replaces the stored Google Cloud project ID.
	GCPProject *string
	// GCPLocation, when non-nil, replaces the stored Google Cloud region.
	GCPLocation *string
	// Region, when non-nil, replaces the stored AWS region.
	Region *string
	// BedrockModelID, when non-nil, replaces the stored Bedrock model ID.
	BedrockModelID *string
	// BedrockAuth, when non-nil, replaces the stored Bedrock auth mode.
	BedrockAuth *string
	// BedrockRoleARN, when non-nil, replaces the stored Bedrock role ARN.
	BedrockRoleARN *string
	// Aliases, when non-nil, replaces the stored comma-separated alias list.
	// Set to a pointer to an empty string to clear all aliases.
	Aliases *string
	// Timeout, when non-nil, replaces the stored timeout duration string.
	// Set to a pointer to an empty string to clear the per-model timeout.
	Timeout *string
	// Strategy, when non-nil, replaces the stored load balancing strategy.
	// Set to a pointer to an empty string to revert to single-deployment mode.
	Strategy *string
	// MaxRetries, when non-nil, replaces the stored retry count.
	MaxRetries *int
	// FallbackModelID, when non-nil, replaces the stored fallback model ID.
	// Set to a pointer to an empty string to clear the fallback.
	FallbackModelID *string
	// PIIFilter, when non-nil, replaces the stored PII anonymization override.
	// To clear the override and revert to the network-level default, set this
	// to a special sentinel — use UpdateModelClearPIIFilter instead, or set a
	// non-nil pointer containing the desired bool.
	// Note: to express "clear to NULL", callers should use ClearPIIFilter bool
	// (see below). This *bool field sets the column to 0 or 1 only.
	PIIFilter *bool
	// ClearPIIFilter, when true, sets the pii_filter column to NULL regardless
	// of the PIIFilter pointer value. Allows callers to explicitly revert to the
	// inherit-from-network-default state.
	ClearPIIFilter bool
	// FunctionalProbe, when non-nil, replaces the stored functional probe
	// override with 0 or 1.
	FunctionalProbe *bool
	// ClearFunctionalProbe, when true, sets functional_probe to NULL regardless
	// of FunctionalProbe, reverting to the global setting.
	ClearFunctionalProbe bool
	// DropParams, when non-nil, replaces the stored drop_params list. Set to a
	// pointer to an empty slice to clear it.
	DropParams *[]string
	// ProbeModel, when non-nil, replaces the stored probe model. Set to a
	// pointer to an empty string to clear it.
	ProbeModel *string
	// MatchPrefix, when non-nil, replaces the stored pattern flag.
	MatchPrefix *bool
	// Guard, when non-nil, applies the update only while the row still has the
	// destination the caller read; otherwise ErrDestinationChanged is returned.
	Guard *DestinationGuard
}

// CreateModel inserts a new model and returns the persisted record.
// It returns ErrConflict if a model with the same name already exists.
// It returns ErrReservedValue if the name contains the reserved soft-delete
// tombstone marker (see tombstone.go).
func (d *DB) CreateModel(ctx context.Context, params CreateModelParams) (*Model, error) {
	if ContainsTombstoneMarker(params.Name) {
		return nil, fmt.Errorf("create model: %w", ErrReservedValue)
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("create model: generate id: %w", err)
	}

	modelType := "chat"
	if params.ModelType != nil && *params.ModelType != "" {
		modelType = *params.ModelType
	}

	strategy := ""
	if params.Strategy != nil {
		strategy = *params.Strategy
	}
	maxRetries := 0
	if params.MaxRetries != nil {
		maxRetries = *params.MaxRetries
	}

	bedrockAuth := normalizeBedrockAuth(params.BedrockAuth)

	apiKeyEncrypted, err := params.SealAPIKey.seal(id.String())
	if err != nil {
		return nil, fmt.Errorf("create model: %w", err)
	}

	p := d.dialect.Placeholder
	insertQuery := "INSERT INTO models " +
		"(id, name, provider, model_type, base_url, api_key_encrypted, " +
		"max_context_tokens, input_price_per_1m, output_price_per_1m, " +
		"cached_input_price_per_1m, cache_write_price_per_1m, " +
		"azure_deployment, azure_api_version, gcp_project, gcp_location, region, bedrock_model_id, bedrock_auth, bedrock_role_arn, " +
		"is_active, source, created_by, aliases, timeout, strategy, max_retries, " +
		"fallback_model_id, pii_filter, drop_params, probe_model, match_prefix, functional_probe, created_at, updated_at) " +
		"VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " + p(5) + ", " + p(6) + ", " +
		p(7) + ", " + p(8) + ", " + p(9) + ", " +
		p(10) + ", " + p(11) + ", " +
		p(12) + ", " + p(13) + ", " + p(14) + ", " + p(15) + ", " + p(16) + ", " + p(17) + ", " +
		p(18) + ", " + p(19) + ", " +
		"1, " + p(20) + ", " + p(21) + ", " + p(22) + ", " + p(23) + ", " + p(24) + ", " + p(25) + ", " +
		p(26) + ", " + p(27) + ", " + p(28) + ", " + p(29) + ", " + p(30) + ", " + p(31) + ", " +
		"CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)"

	selectQuery := "SELECT " + modelSelectColumns +
		" FROM models WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var model *Model
	err = d.WithTx(ctx, func(q Querier) error {
		_, execErr := q.ExecContext(ctx, insertQuery,
			id.String(),
			params.Name,
			params.Provider,
			modelType,
			params.BaseURL,
			apiKeyEncrypted,
			params.MaxContextTokens,
			params.InputPricePer1M,
			params.OutputPricePer1M,
			params.CachedInputPricePer1M,
			params.CacheWritePricePer1M,
			params.AzureDeployment,
			params.AzureAPIVersion,
			params.GCPProject,
			params.GCPLocation,
			params.Region,
			params.BedrockModelID,
			bedrockAuth,
			params.BedrockRoleARN,
			params.Source,
			params.CreatedBy,
			params.Aliases,
			params.Timeout,
			strategy,
			maxRetries,
			params.FallbackModelID,
			boolPtrToNullableInt(params.PIIFilter),
			dropparams.Join(params.DropParams),
			params.ProbeModel,
			boolToInt(params.MatchPrefix),
			boolPtrToNullableInt(params.FunctionalProbe),
		)
		if execErr != nil {
			return translateError(execErr)
		}

		row := q.QueryRowContext(ctx, selectQuery, id.String())
		var scanErr error
		model, scanErr = scanModel(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("create model: %w", err)
	}
	return model, nil
}

// GetModel retrieves an active model by its ID.
// It returns ErrNotFound if the model does not exist or has been soft-deleted.
func (d *DB) GetModel(ctx context.Context, id string) (*Model, error) {
	query := "SELECT " + modelSelectColumns +
		" FROM models WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, id)
	model, err := scanModel(row)
	if err != nil {
		return nil, fmt.Errorf("get model %s: %w", id, translateError(err))
	}
	return model, nil
}

// GetModelByName retrieves an active model by its canonical name.
// It returns ErrNotFound if the model does not exist or has been soft-deleted.
func (d *DB) GetModelByName(ctx context.Context, name string) (*Model, error) {
	query := "SELECT " + modelSelectColumns +
		" FROM models WHERE name = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, name)
	model, err := scanModel(row)
	if err != nil {
		return nil, fmt.Errorf("get model by name %q: %w", name, translateError(err))
	}
	return model, nil
}

// ListModels returns a page of models ordered by ID ascending.
// cursor is an exclusive lower bound on ID for keyset pagination; pass "" to start from the beginning.
// limit controls the maximum number of records returned.
// includeInactive controls whether models with is_active=0 are included.
// Soft-deleted models are never returned.
func (d *DB) ListModels(ctx context.Context, cursor string, limit int, includeInactive bool) ([]Model, error) {
	p := d.dialect.Placeholder
	argN := 1
	var conditions []string
	var args []any

	conditions = append(conditions, "deleted_at IS NULL")

	if !includeInactive {
		conditions = append(conditions, "is_active = 1")
	}
	if cursor != "" {
		conditions = append(conditions, "id > "+p(argN))
		args = append(args, cursor)
		argN++
	}

	query := "SELECT " + modelSelectColumns + " FROM models" +
		" WHERE " + strings.Join(conditions, " AND ") +
		" ORDER BY id ASC LIMIT " + p(argN)
	args = append(args, limit)

	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list models query: %w", err)
	}
	defer rows.Close()

	var models []Model
	for rows.Next() {
		m, scanErr := scanModel(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("list models scan: %w", scanErr)
		}
		models = append(models, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list models rows: %w", err)
	}

	return models, nil
}

// modelUpdateQuery returns the UPDATE that applies params to the live model id and
// its arguments. The query is empty when params changes nothing.
func (d *DB) modelUpdateQuery(id string, params UpdateModelParams) (string, []any) {
	p := d.dialect.Placeholder
	argN := 1
	var setClauses []string
	var args []any

	if params.Name != nil {
		setClauses = append(setClauses, "name = "+p(argN))
		args = append(args, *params.Name)
		argN++
	}
	if params.Provider != nil {
		setClauses = append(setClauses, "provider = "+p(argN))
		args = append(args, *params.Provider)
		argN++
	}
	if params.ModelType != nil {
		setClauses = append(setClauses, "model_type = "+p(argN))
		args = append(args, *params.ModelType)
		argN++
	}
	if params.BaseURL != nil {
		setClauses = append(setClauses, "base_url = "+p(argN))
		args = append(args, *params.BaseURL)
		argN++
	}
	if params.ClearAPIKey {
		setClauses = append(setClauses, "api_key_encrypted = NULL")
	} else if params.APIKeyEncrypted != nil {
		setClauses = append(setClauses, "api_key_encrypted = "+p(argN))
		args = append(args, *params.APIKeyEncrypted)
		argN++
	}
	if params.MaxContextTokens != nil {
		setClauses = append(setClauses, "max_context_tokens = "+p(argN))
		args = append(args, *params.MaxContextTokens)
		argN++
	}
	if params.InputPricePer1M != nil {
		setClauses = append(setClauses, "input_price_per_1m = "+p(argN))
		args = append(args, *params.InputPricePer1M)
		argN++
	}
	if params.OutputPricePer1M != nil {
		setClauses = append(setClauses, "output_price_per_1m = "+p(argN))
		args = append(args, *params.OutputPricePer1M)
		argN++
	}
	if params.CachedInputPricePer1M != nil {
		setClauses = append(setClauses, "cached_input_price_per_1m = "+p(argN))
		args = append(args, *params.CachedInputPricePer1M)
		argN++
	}
	if params.CacheWritePricePer1M != nil {
		setClauses = append(setClauses, "cache_write_price_per_1m = "+p(argN))
		args = append(args, *params.CacheWritePricePer1M)
		argN++
	}
	if params.AzureDeployment != nil {
		setClauses = append(setClauses, "azure_deployment = "+p(argN))
		args = append(args, *params.AzureDeployment)
		argN++
	}
	if params.AzureAPIVersion != nil {
		setClauses = append(setClauses, "azure_api_version = "+p(argN))
		args = append(args, *params.AzureAPIVersion)
		argN++
	}
	if params.GCPProject != nil {
		setClauses = append(setClauses, "gcp_project = "+p(argN))
		args = append(args, *params.GCPProject)
		argN++
	}
	if params.GCPLocation != nil {
		setClauses = append(setClauses, "gcp_location = "+p(argN))
		args = append(args, *params.GCPLocation)
		argN++
	}
	if params.Region != nil {
		setClauses = append(setClauses, "region = "+p(argN))
		args = append(args, *params.Region)
		argN++
	}
	if params.BedrockModelID != nil {
		setClauses = append(setClauses, "bedrock_model_id = "+p(argN))
		args = append(args, *params.BedrockModelID)
		argN++
	}
	if params.BedrockAuth != nil {
		setClauses = append(setClauses, "bedrock_auth = "+p(argN))
		args = append(args, *params.BedrockAuth)
		argN++
	}
	if params.BedrockRoleARN != nil {
		setClauses = append(setClauses, "bedrock_role_arn = "+p(argN))
		args = append(args, *params.BedrockRoleARN)
		argN++
	}
	if params.Aliases != nil {
		setClauses = append(setClauses, "aliases = "+p(argN))
		args = append(args, *params.Aliases)
		argN++
	}
	if params.Timeout != nil {
		setClauses = append(setClauses, "timeout = "+p(argN))
		args = append(args, *params.Timeout)
		argN++
	}
	if params.Strategy != nil {
		setClauses = append(setClauses, "strategy = "+p(argN))
		args = append(args, *params.Strategy)
		argN++
	}
	if params.MaxRetries != nil {
		setClauses = append(setClauses, "max_retries = "+p(argN))
		args = append(args, *params.MaxRetries)
		argN++
	}
	if params.FallbackModelID != nil {
		if *params.FallbackModelID == "" {
			setClauses = append(setClauses, "fallback_model_id = NULL")
		} else {
			setClauses = append(setClauses, "fallback_model_id = "+p(argN))
			args = append(args, *params.FallbackModelID)
			argN++
		}
	}
	if params.ClearPIIFilter {
		setClauses = append(setClauses, "pii_filter = NULL")
	} else if params.PIIFilter != nil {
		setClauses = append(setClauses, "pii_filter = "+p(argN))
		args = append(args, boolPtrToNullableInt(params.PIIFilter))
		argN++
	}
	if params.ClearFunctionalProbe {
		setClauses = append(setClauses, "functional_probe = NULL")
	} else if params.FunctionalProbe != nil {
		setClauses = append(setClauses, "functional_probe = "+p(argN))
		args = append(args, boolPtrToNullableInt(params.FunctionalProbe))
		argN++
	}

	if params.DropParams != nil {
		setClauses = append(setClauses, "drop_params = "+p(argN))
		args = append(args, dropparams.Join(*params.DropParams))
		argN++
	}

	if params.ProbeModel != nil {
		setClauses = append(setClauses, "probe_model = "+p(argN))
		args = append(args, *params.ProbeModel)
		argN++
	}

	if params.MatchPrefix != nil {
		setClauses = append(setClauses, "match_prefix = "+p(argN))
		args = append(args, boolToInt(*params.MatchPrefix))
		argN++
	}

	if len(setClauses) == 0 {
		return "", nil
	}

	setClauses = append(setClauses, "updated_at = CURRENT_TIMESTAMP")

	updateQuery := "UPDATE models SET " + strings.Join(setClauses, ", ") +
		" WHERE id = " + p(argN) + " AND deleted_at IS NULL"
	args = append(args, id)
	if params.Guard != nil {
		cond, condArgs := params.Guard.condition(p, argN+1)
		updateQuery += cond
		args = append(args, condArgs...)
	}

	return updateQuery, args
}

// UpdateModel applies a partial update to an active model.
// Only non-nil fields in params are written. If all fields are nil the record
// is returned unchanged without issuing an UPDATE.
// It returns ErrNotFound if the model does not exist or has been soft-deleted,
// ErrConflict if the new name collides with an existing model name, and
// ErrReservedValue if the new name contains the reserved soft-delete
// tombstone marker (see tombstone.go).
func (d *DB) UpdateModel(ctx context.Context, id string, params UpdateModelParams) (*Model, error) {
	if params.Name != nil && ContainsTombstoneMarker(*params.Name) {
		return nil, fmt.Errorf("update model %s: %w", id, ErrReservedValue)
	}

	p := d.dialect.Placeholder
	updateQuery, args := d.modelUpdateQuery(id, params)
	if updateQuery == "" {
		return d.GetModel(ctx, id)
	}

	selectQuery := "SELECT " + modelSelectColumns +
		" FROM models WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var model *Model
	err := d.WithTx(ctx, func(q Querier) error {
		result, execErr := q.ExecContext(ctx, updateQuery, args...)
		if execErr != nil {
			return translateError(execErr)
		}

		n, rowsErr := result.RowsAffected()
		if rowsErr != nil {
			return fmt.Errorf("rows affected: %w", rowsErr)
		}
		if n == 0 {
			if params.Guard == nil {
				return ErrNotFound
			}
			return guardMissError(ctx, q,
				"SELECT id FROM models WHERE id = "+p(1)+" AND deleted_at IS NULL", id)
		}

		row := q.QueryRowContext(ctx, selectQuery, id)
		var scanErr error
		model, scanErr = scanModel(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("update model %s: %w", id, err)
	}
	return model, nil
}

// DeleteModel soft-deletes an active model by setting deleted_at. The name
// column is mangled with a tombstone suffix so its value is freed for reuse
// immediately; see StripTombstone and #172.
// It returns ErrNotFound if the model does not exist or is already deleted.
// It returns ErrConflict when a legacy row occupies the tombstone value; rename that row to resolve.
func (d *DB) DeleteModel(ctx context.Context, id string) error {
	p := d.dialect.Placeholder
	query := "UPDATE models SET name = name || ':deleted:' || id, " +
		"deleted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP " +
		"WHERE id = " + p(1) + " AND deleted_at IS NULL"

	result, err := d.sql.ExecContext(ctx, query, id)
	if err != nil {
		translated := translateError(err)
		if errors.Is(translated, ErrConflict) {
			return fmt.Errorf("delete model %s: legacy row occupies tombstone value: %w", id, ErrConflict)
		}
		return fmt.Errorf("delete model %s: %w", id, translated)
	}

	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete model %s rows affected: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("delete model %s: %w", id, ErrNotFound)
	}

	return nil
}

// ActivateModel sets is_active = 1 for the given model.
// It returns ErrNotFound if the model does not exist or has been soft-deleted.
func (d *DB) ActivateModel(ctx context.Context, id string) error {
	p := d.dialect.Placeholder
	query := "UPDATE models SET is_active = 1, updated_at = CURRENT_TIMESTAMP " +
		"WHERE id = " + p(1) + " AND deleted_at IS NULL"

	result, err := d.sql.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("activate model %s: %w", id, translateError(err))
	}

	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("activate model %s rows affected: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("activate model %s: %w", id, ErrNotFound)
	}

	return nil
}

// DeactivateModel sets is_active = 0 for the given model.
// It returns ErrNotFound if the model does not exist or has been soft-deleted.
func (d *DB) DeactivateModel(ctx context.Context, id string) error {
	p := d.dialect.Placeholder
	query := "UPDATE models SET is_active = 0, updated_at = CURRENT_TIMESTAMP " +
		"WHERE id = " + p(1) + " AND deleted_at IS NULL"

	result, err := d.sql.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("deactivate model %s: %w", id, translateError(err))
	}

	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("deactivate model %s rows affected: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("deactivate model %s: %w", id, ErrNotFound)
	}

	return nil
}

// ListActiveModels returns all active, non-deleted models with no pagination.
// This is intended for the registry reload path only; it should not be called
// on the hot proxy path.
func (d *DB) ListActiveModels(ctx context.Context) ([]Model, error) {
	query := "SELECT " + modelSelectColumns +
		" FROM models WHERE is_active = 1 AND deleted_at IS NULL ORDER BY id ASC"

	rows, err := d.sql.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list active models query: %w", err)
	}
	defer rows.Close()

	var models []Model
	for rows.Next() {
		m, scanErr := scanModel(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("list active models scan: %w", scanErr)
		}
		models = append(models, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list active models rows: %w", err)
	}

	return models, nil
}

// boolPtrToNullableInt converts a *bool to a nullable integer value suitable
// for storing in a SQLite/PostgreSQL INTEGER column that represents a
// three-state boolean (NULL=inherit, 1=true, 0=false). A nil pointer returns
// nil (stores NULL); true returns 1; false returns 0.
func boolPtrToNullableInt(v *bool) any {
	if v == nil {
		return nil
	}
	if *v {
		return 1
	}
	return 0
}

// Float64Value dereferences a nullable price pointer, returning 0 when v is
// nil. It bridges a DB-nullable price column (NULL = not configured) into a
// plain float64 consumer such as config.PricingConfig, which uses 0 as its
// own "not configured" sentinel.
func Float64Value(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

// nullableIntToBoolPtr converts a nullable integer column value (scanned as
// *int64) back to a *bool. A nil pointer (NULL column) returns nil; 1 returns
// a pointer to true; any other value returns a pointer to false.
func nullableIntToBoolPtr(v *int64) *bool {
	if v == nil {
		return nil
	}
	b := *v == 1
	return &b
}

// normalizeBedrockAuth maps an empty Bedrock auth mode to the "api_key" default.
func normalizeBedrockAuth(auth string) string {
	if auth == "" {
		return "api_key"
	}
	return auth
}

// scanModel scans a single model row. The scanner may be a *sql.Row (from
// QueryRowContext) or *sql.Rows (from QueryContext); both satisfy the interface.
func scanModel(scanner interface{ Scan(...any) error }) (*Model, error) {
	var m Model
	var isActiveInt int
	var piiFilterInt *int64
	var functionalProbeInt *int64
	var dropParams string
	var matchPrefixInt int
	err := scanner.Scan(
		&m.ID, &m.Name, &m.Provider, &m.ModelType, &m.BaseURL, &m.APIKeyEncrypted,
		&m.MaxContextTokens, &m.InputPricePer1M, &m.OutputPricePer1M,
		&m.CachedInputPricePer1M, &m.CacheWritePricePer1M,
		&m.AzureDeployment, &m.AzureAPIVersion, &m.GCPProject, &m.GCPLocation,
		&m.Region, &m.BedrockModelID, &m.BedrockAuth, &m.BedrockRoleARN,
		&isActiveInt, &m.Source, &m.CreatedBy,
		&m.CreatedAt, &m.UpdatedAt, &m.DeletedAt, &m.Aliases, &m.Timeout,
		&m.Strategy, &m.MaxRetries, &m.FallbackModelID,
		&piiFilterInt, &dropParams, &m.ProbeModel, &matchPrefixInt, &functionalProbeInt,
	)
	if err != nil {
		return nil, err
	}
	m.IsActive = isActiveInt == 1
	m.MatchPrefix = matchPrefixInt == 1
	m.PIIFilter = nullableIntToBoolPtr(piiFilterInt)
	m.FunctionalProbe = nullableIntToBoolPtr(functionalProbeInt)
	m.DropParams = dropparams.Split(dropParams)
	return &m, nil
}

// GetModelIDByName returns the UUID for a given active model name (case-sensitive).
// It returns ErrNotFound if the model does not exist or has been soft-deleted.
func (d *DB) GetModelIDByName(ctx context.Context, name string) (string, error) {
	query := "SELECT id FROM models WHERE name = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"
	var id string
	err := d.sql.QueryRowContext(ctx, query, name).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("get model id by name %q: %w", name, translateError(err))
	}
	return id, nil
}

// SyncYAMLModels upserts YAML-configured models into the database.
//
// For each model in the provided slice:
//   - If the model is not present in the DB it is created with source="yaml".
//   - If the model exists with source="yaml" it is updated to reflect the
//     current YAML values.
//   - If the model exists with source="api" it is left untouched; API-created
//     models take precedence over YAML configuration.
//
// When a model entry carries an API key it is encrypted with AES-256-GCM
// before being written to the database. The model's database ID is used as
// additional authenticated data (AAD) so the ciphertext is bound to that
// specific row; a new model is stored together with its key.
//
// A stored API key belongs to the provider and address it was entered for (see
// provider.Destination). When an entry without an api_key moves a model or
// deployment elsewhere, the stored key is removed in the same update and a
// warning is written to log.
//
// encKey must be a 32-byte AES-256 key (see crypto.ParseKey).
func (d *DB) SyncYAMLModels(ctx context.Context, models []config.ModelConfig, encKey []byte, log *slog.Logger) error {
	aliasOwner := make(map[string]string)
	for _, m := range models {
		for _, a := range m.Aliases {
			if owner, exists := aliasOwner[a]; exists {
				return fmt.Errorf("sync yaml models: duplicate alias %q in models %q and %q", a, owner, m.Name)
			}
			aliasOwner[a] = m.Name
		}
	}

	for _, m := range models {
		existing, err := d.GetModelByName(ctx, m.Name)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("sync yaml models: check %s: %w", m.Name, err)
		}

		if errors.Is(err, ErrNotFound) {
			// Model is not in the DB — create it with source="yaml".
			aliases := strings.Join(m.Aliases, ",")
			modelType := m.Type
			if modelType == "" {
				modelType = "chat"
			}
			strategy := m.Strategy
			maxRetries := m.MaxRetries
			dropParams, dpErr := dropparams.Normalize(m.DropParams)
			if dpErr != nil {
				return fmt.Errorf("sync yaml models: %s: %w", m.Name, dpErr)
			}
			var sealKey KeySealer
			if m.APIKey != "" {
				sealKey = func(id string) (string, error) {
					return crypto.EncryptString(m.APIKey, encKey, []byte("model:"+id))
				}
			}
			created, createErr := d.CreateModel(ctx, CreateModelParams{
				SealAPIKey:            sealKey,
				Name:                  m.Name,
				Provider:              m.Provider,
				ModelType:             &modelType,
				BaseURL:               m.BaseURL,
				MaxContextTokens:      m.MaxContextTokens,
				InputPricePer1M:       m.Pricing.InputPer1M,
				OutputPricePer1M:      m.Pricing.OutputPer1M,
				CachedInputPricePer1M: m.Pricing.CachedInputPer1M,
				CacheWritePricePer1M:  m.Pricing.CacheWritePer1M,
				AzureDeployment:       m.AzureDeployment,
				AzureAPIVersion:       m.AzureAPIVersion,
				GCPProject:            m.GCPProject,
				GCPLocation:           m.GCPLocation,
				Region:                m.Region,
				BedrockModelID:        m.BedrockModelID,
				BedrockAuth:           m.BedrockAuth,
				BedrockRoleARN:        m.BedrockRoleARN,
				Source:                "yaml",
				Aliases:               aliases,
				Timeout:               m.Timeout,
				DropParams:            dropParams,
				ProbeModel:            m.ProbeModel,
				MatchPrefix:           m.IsPattern(),
				Strategy:              &strategy,
				MaxRetries:            &maxRetries,
				PIIFilter:             m.PIIFilter,
				FunctionalProbe:       m.FunctionalProbe,
			})
			if createErr != nil {
				return fmt.Errorf("sync yaml models: create %s: %w", m.Name, createErr)
			}

			// Sync deployments for the newly created model.
			if syncErr := d.syncYAMLDeployments(ctx, created.ID, m.Name, m.Deployments, encKey, log); syncErr != nil {
				return fmt.Errorf("sync yaml models: deployments for %s: %w", m.Name, syncErr)
			}
			continue
		}

		// Model exists in DB — skip if it was created via the Admin API.
		if existing.Source != "yaml" {
			continue
		}

		// source="yaml" — update with the current YAML values.
		aliases := strings.Join(m.Aliases, ",")
		name := m.Name
		providerName := m.Provider
		modelType := m.Type
		if modelType == "" {
			modelType = "chat"
		}
		baseURL := m.BaseURL
		maxCtx := m.MaxContextTokens
		inputPrice := m.Pricing.InputPer1M
		outputPrice := m.Pricing.OutputPer1M
		cachedInputPrice := m.Pricing.CachedInputPer1M
		cacheWritePrice := m.Pricing.CacheWritePer1M
		azureDeploy := m.AzureDeployment
		azureVersion := m.AzureAPIVersion
		gcpProject := m.GCPProject
		gcpLocation := m.GCPLocation
		region := m.Region
		bedrockModelID := m.BedrockModelID
		bedrockAuth := normalizeBedrockAuth(m.BedrockAuth)
		bedrockRoleARN := m.BedrockRoleARN
		timeout := m.Timeout
		dropParams, dpErr := dropparams.Normalize(m.DropParams)
		if dpErr != nil {
			return fmt.Errorf("sync yaml models: %s: %w", m.Name, dpErr)
		}
		strategy := m.Strategy
		maxRetries := m.MaxRetries
		probeModel := m.ProbeModel
		matchPrefix := m.IsPattern()

		params := UpdateModelParams{
			Name:                  &name,
			Provider:              &providerName,
			ModelType:             &modelType,
			BaseURL:               &baseURL,
			MaxContextTokens:      &maxCtx,
			InputPricePer1M:       &inputPrice,
			OutputPricePer1M:      &outputPrice,
			CachedInputPricePer1M: &cachedInputPrice,
			CacheWritePricePer1M:  &cacheWritePrice,
			AzureDeployment:       &azureDeploy,
			AzureAPIVersion:       &azureVersion,
			GCPProject:            &gcpProject,
			GCPLocation:           &gcpLocation,
			Region:                &region,
			BedrockModelID:        &bedrockModelID,
			BedrockAuth:           &bedrockAuth,
			BedrockRoleARN:        &bedrockRoleARN,
			Aliases:               &aliases,
			Timeout:               &timeout,
			DropParams:            &dropParams,
			ProbeModel:            &probeModel,
			MatchPrefix:           &matchPrefix,
			Strategy:              &strategy,
			MaxRetries:            &maxRetries,
			// Sync the YAML pii_filter value. If the YAML does not set pii_filter
			// (nil), we clear the column back to NULL so that a previously-set
			// value does not persist after the YAML flag is removed.
			PIIFilter:      m.PIIFilter,
			ClearPIIFilter: m.PIIFilter == nil,
			// Same clear-on-removal semantics for functional_probe.
			FunctionalProbe:      m.FunctionalProbe,
			ClearFunctionalProbe: m.FunctionalProbe == nil,
		}

		// IAM mode carries no upstream key: drop any key left over from a
		// previous api_key configuration.
		iam := m.Provider == "bedrock" && bedrockAuth == "iam"

		var updateErr error
		if m.APIKey != "" {
			enc, encErr := crypto.EncryptString(m.APIKey, encKey, []byte("model:"+existing.ID))
			if encErr != nil {
				return fmt.Errorf("sync yaml models: encrypt key for %s: %w", m.Name, encErr)
			}
			params.APIKeyEncrypted = &enc
			_, updateErr = d.UpdateModel(ctx, existing.ID, params)
		} else {
			var removed bool
			removed, updateErr = d.writeWithoutYAMLKey(ctx, "models", existing.ID,
				provider.NewDestination(m.Provider, m.BaseURL, m.Region),
				func(moved bool) (string, []any) {
					params.ClearAPIKey = iam || moved
					return d.modelUpdateQuery(existing.ID, params)
				})
			if removed {
				warnKeyRemoved(ctx, log, !iam, slog.String("model", m.Name))
			}
		}
		if updateErr != nil {
			return fmt.Errorf("sync yaml models: update %s: %w", m.Name, updateErr)
		}

		// Sync deployments for the existing model.
		if syncErr := d.syncYAMLDeployments(ctx, existing.ID, m.Name, m.Deployments, encKey, log); syncErr != nil {
			return fmt.Errorf("sync yaml models: deployments for %s: %w", m.Name, syncErr)
		}
	}
	return d.syncYAMLFallbacks(ctx, models)
}

// syncYAMLFallbacks stores the fallback of every YAML model that declares one
// and has none stored yet: a fallback set through the Admin API stays, also when
// the YAML names another target. It runs after all models were synced, because a
// target may be declared later than the model naming it. A fallback that cannot
// be stored as declared (unknown target, or one that would close a cycle) is
// skipped with a warning; only database errors are returned. All fallbacks are
// written in one transaction, and only to rows that still have none, so another
// instance starting at the same time wins or loses a row without an error.
func (d *DB) syncYAMLFallbacks(ctx context.Context, models []config.ModelConfig) error {
	if !slices.ContainsFunc(models, func(m config.ModelConfig) bool { return m.Fallback != "" }) {
		return nil
	}
	// A fallback may name its target by alias.
	canonical := make(map[string]string, len(models))
	for _, m := range models {
		for _, a := range m.Aliases {
			canonical[a] = m.Name
		}
	}

	update := "UPDATE models SET fallback_model_id = " + d.dialect.Placeholder(1) +
		", updated_at = CURRENT_TIMESTAMP WHERE id = " + d.dialect.Placeholder(2) +
		" AND (fallback_model_id IS NULL OR fallback_model_id NOT IN " +
		"(SELECT id FROM models WHERE deleted_at IS NULL))"

	err := d.WithTx(ctx, func(q Querier) error {
		// A write first: SQLite then takes the write lock at once, instead of
		// failing to upgrade a read snapshot another start has outdated.
		if _, err := q.ExecContext(ctx, "UPDATE models SET fallback_model_id = fallback_model_id WHERE 1 = 0"); err != nil {
			return fmt.Errorf("lock models: %w", translateError(err))
		}
		byID, byName, err := fallbackRows(ctx, q)
		if err != nil {
			return err
		}
		next := func(id string) (string, error) { return byID[id].fallbackID, nil }

		for _, m := range models {
			source, ok := byName[m.Name]
			if m.Fallback == "" || !ok || source.source != "yaml" {
				continue
			}
			targetName := m.Fallback
			if name, ok := canonical[targetName]; ok {
				targetName = name
			}
			target, ok := byName[targetName]
			// A stored fallback whose target was deleted counts as none.
			if stored, set := byID[source.fallbackID]; set {
				if !ok || stored.id != target.id {
					slog.Default().LogAttrs(ctx, slog.LevelInfo, "model keeps its stored fallback, which differs from the one in the YAML file",
						slog.String("model", m.Name),
						slog.String("stored_fallback", stored.name),
						slog.String("yaml_fallback", m.Fallback))
				}
				continue
			}
			var reason string
			switch {
			case !ok:
				reason = "no model of that name"
			case FallbackCycle(source.id, target.id, next) != nil:
				reason = "it would close a cycle"
			}
			if reason != "" {
				slog.Default().LogAttrs(ctx, slog.LevelWarn, "fallback from the YAML file skipped",
					slog.String("model", m.Name),
					slog.String("yaml_fallback", m.Fallback),
					slog.String("reason", reason))
				continue
			}
			if _, err := q.ExecContext(ctx, update, target.id, source.id); err != nil {
				return fmt.Errorf("set fallback of %s: %w", m.Name, translateError(err))
			}
			source.fallbackID = target.id
			byName[source.name], byID[source.id] = source, source
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sync yaml models: fallbacks: %w", err)
	}
	return nil
}

// fallbackRow is what storing a fallback needs to know about a model.
type fallbackRow struct {
	id, name, source, fallbackID string
}

// fallbackRows reads every model that is not deleted, by ID and by name.
func fallbackRows(ctx context.Context, q Querier) (byID, byName map[string]fallbackRow, err error) {
	rows, err := q.QueryContext(ctx,
		"SELECT id, name, source, COALESCE(fallback_model_id, '') FROM models WHERE deleted_at IS NULL")
	if err != nil {
		return nil, nil, fmt.Errorf("list fallbacks: %w", translateError(err))
	}
	defer rows.Close() //nolint:errcheck // read-only cursor, rows.Err is checked below

	byID, byName = map[string]fallbackRow{}, map[string]fallbackRow{}
	for rows.Next() {
		var r fallbackRow
		if err := rows.Scan(&r.id, &r.name, &r.source, &r.fallbackID); err != nil {
			return nil, nil, fmt.Errorf("scan fallback row: %w", err)
		}
		byID[r.id], byName[r.name] = r, r
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate fallbacks: %w", err)
	}
	return byID, byName, nil
}

// syncYAMLDeployments reconciles the deployments stored in the DB for a model
// against the list declared in the YAML configuration. It creates deployments
// that do not yet exist (matched by name), updates those that have changed, and
// soft-deletes those that are no longer present in the YAML. API keys are
// encrypted using AES-256-GCM before being written; the deployment's own ID is
// used as additional authenticated data. A stored key is removed when a
// deployment without an api_key moves to another destination; modelName is used
// for the warning about it.
func (d *DB) syncYAMLDeployments(ctx context.Context, modelID, modelName string, cfgDeps []config.DeploymentConfig, encKey []byte, log *slog.Logger) error {
	dbDeps, err := d.ListDeployments(ctx, modelID)
	if err != nil {
		return fmt.Errorf("list deployments: %w", err)
	}

	// Index existing DB deployments by name for O(1) lookup.
	byName := make(map[string]Deployment, len(dbDeps))
	for _, dep := range dbDeps {
		byName[dep.Name] = dep
	}

	// Track which DB deployment names are present in the YAML config so we can
	// soft-delete the remainder afterwards.
	seen := make(map[string]bool, len(cfgDeps))

	for _, cd := range cfgDeps {
		seen[cd.Name] = true

		existing, exists := byName[cd.Name]
		if !exists {
			// Deployment is new: create it together with its key.
			weight := cd.Weight
			if weight < 1 {
				weight = 1
			}
			var sealKey KeySealer
			if cd.APIKey != "" {
				sealKey = func(id string) (string, error) {
					return crypto.EncryptString(cd.APIKey, encKey, deploymentAAD(id))
				}
			}
			_, createErr := d.CreateDeployment(ctx, CreateDeploymentParams{
				SealAPIKey:      sealKey,
				ModelID:         modelID,
				Name:            cd.Name,
				Provider:        cd.Provider,
				BaseURL:         cd.BaseURL,
				AzureDeployment: cd.AzureDeployment,
				AzureAPIVersion: cd.AzureAPIVersion,
				GCPProject:      cd.GCPProject,
				GCPLocation:     cd.GCPLocation,
				Region:          cd.Region,
				BedrockModelID:  cd.BedrockModelID,
				BedrockAuth:     cd.BedrockAuth,
				BedrockRoleARN:  cd.BedrockRoleARN,
				Weight:          weight,
				Priority:        cd.Priority,
				PIIFilter:       cd.PIIFilter,
				FunctionalProbe: cd.FunctionalProbe,
			})
			if createErr != nil {
				return fmt.Errorf("create deployment %s: %w", cd.Name, createErr)
			}
			continue
		}

		// Deployment exists — build an update with the current YAML values.
		providerName := cd.Provider
		baseURL := cd.BaseURL
		azureDeploy := cd.AzureDeployment
		azureVersion := cd.AzureAPIVersion
		gcpProject := cd.GCPProject
		gcpLocation := cd.GCPLocation
		region := cd.Region
		bedrockModelID := cd.BedrockModelID
		bedrockAuth := normalizeBedrockAuth(cd.BedrockAuth)
		bedrockRoleARN := cd.BedrockRoleARN
		weight := cd.Weight
		if weight < 1 {
			weight = 1
		}
		priority := cd.Priority

		updateParams := UpdateDeploymentParams{
			Provider:        &providerName,
			BaseURL:         &baseURL,
			AzureDeployment: &azureDeploy,
			AzureAPIVersion: &azureVersion,
			GCPProject:      &gcpProject,
			GCPLocation:     &gcpLocation,
			Region:          &region,
			BedrockModelID:  &bedrockModelID,
			BedrockAuth:     &bedrockAuth,
			BedrockRoleARN:  &bedrockRoleARN,
			Weight:          &weight,
			Priority:        &priority,
			// Sync the YAML pii_filter value. Clear to NULL when not set in YAML
			// so that removing the flag from YAML also clears the DB column.
			PIIFilter:      cd.PIIFilter,
			ClearPIIFilter: cd.PIIFilter == nil,
			// Same clear-on-removal semantics for functional_probe.
			FunctionalProbe:      cd.FunctionalProbe,
			ClearFunctionalProbe: cd.FunctionalProbe == nil,
		}

		// IAM mode carries no upstream key: drop any key left over from a
		// previous api_key configuration.
		iam := cd.Provider == "bedrock" && bedrockAuth == "iam"

		var updateErr error
		if cd.APIKey != "" {
			enc, encErr := crypto.EncryptString(cd.APIKey, encKey, deploymentAAD(existing.ID))
			if encErr != nil {
				return fmt.Errorf("encrypt api key for deployment %s: %w", cd.Name, encErr)
			}
			updateParams.APIKeyEncrypted = &enc
			_, updateErr = d.UpdateDeployment(ctx, existing.ID, updateParams)
		} else {
			var removed bool
			removed, updateErr = d.writeWithoutYAMLKey(ctx, "model_deployments", existing.ID,
				provider.NewDestination(cd.Provider, cd.BaseURL, cd.Region),
				func(moved bool) (string, []any) {
					updateParams.ClearAPIKey = iam || moved
					return d.deploymentUpdateQuery(existing.ID, updateParams)
				})
			if removed {
				warnKeyRemoved(ctx, log, !iam, slog.String("model", modelName), slog.String("deployment", cd.Name))
			}
		}
		if updateErr != nil {
			return fmt.Errorf("update deployment %s: %w", cd.Name, updateErr)
		}
	}

	// Soft-delete DB deployments no longer present in the YAML config.
	for _, dep := range dbDeps {
		if !seen[dep.Name] {
			if deleteErr := d.DeleteDeployment(ctx, dep.ID); deleteErr != nil {
				return fmt.Errorf("delete removed deployment %s: %w", dep.Name, deleteErr)
			}
		}
	}

	return nil
}

// deploymentAAD returns the additional authenticated data used when encrypting
// or decrypting a deployment API key. The AAD binds the ciphertext to the
// specific deployment row so that a ciphertext from one row cannot be replayed
// against a different row.
func deploymentAAD(id string) []byte {
	return []byte("deployment:" + id)
}

// IsFallbackTarget reports whether another active model names the model with
// the given ID as its fallback.
func (d *DB) IsFallbackTarget(ctx context.Context, modelID string) (bool, error) {
	query := "SELECT 1 FROM models WHERE fallback_model_id = " + d.dialect.Placeholder(1) +
		" AND deleted_at IS NULL LIMIT 1"
	var one int
	err := d.sql.QueryRowContext(ctx, query, modelID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("is fallback target %s: %w", modelID, err)
	}
	return true, nil
}
