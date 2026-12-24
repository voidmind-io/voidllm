package db

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// deploymentSelectColumns is the ordered column list used in all model_deployments
// SELECT queries. It must match the scan order in scanDeployment exactly.
const deploymentSelectColumns = "id, model_id, name, provider, base_url, api_key_encrypted, " +
	"azure_deployment, azure_api_version, gcp_project, gcp_location, region, bedrock_model_id, bedrock_auth, bedrock_role_arn, " +
	"weight, priority, is_active, " +
	"created_at, updated_at, deleted_at, pii_filter, functional_probe"

// Deployment represents a row in the model_deployments table.
// Each deployment is a concrete upstream endpoint associated with a model.
// Multiple deployments on the same model enable load balancing strategies.
type Deployment struct {
	ID              string
	ModelID         string
	Name            string
	Provider        string
	BaseURL         string
	APIKeyEncrypted *string
	AzureDeployment string
	AzureAPIVersion string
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
	Weight         int
	Priority       int
	IsActive       bool
	CreatedAt      string
	UpdatedAt      string
	DeletedAt      *string
	// PIIFilter explicitly enables or disables PII anonymization for requests
	// routed to this deployment. Nil means not set — inherit the model-level or
	// network-level default. true enables anonymization; false disables it.
	PIIFilter *bool
	// FunctionalProbe overrides the model-level functional health probe flag
	// for this deployment. Nil means inherit the model-level value.
	FunctionalProbe *bool
}

// CreateDeploymentParams holds the input for creating a deployment.
type CreateDeploymentParams struct {
	ModelID  string
	Name     string
	Provider string
	BaseURL  string
	// SealAPIKey, when non-nil, encrypts the upstream API key of the new
	// deployment.
	SealAPIKey      KeySealer
	AzureDeployment string
	AzureAPIVersion string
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
	// Weight is the relative probability used for weighted routing. Must be >= 1.
	Weight int
	// Priority is the routing preference for the priority strategy; lower value
	// means higher priority. 0 is the highest priority.
	Priority int
	// PIIFilter, when non-nil, stores the PII anonymization override for this
	// deployment. true enables anonymization; false disables it. Nil stores NULL
	// (inherit model-level or network-level default).
	PIIFilter *bool
	// FunctionalProbe, when non-nil, stores the functional health probe
	// override for this deployment. Nil stores NULL (inherit model-level value).
	FunctionalProbe *bool
}

// UpdateDeploymentParams holds optional fields for a partial deployment update.
// A nil pointer means the field is not changed.
type UpdateDeploymentParams struct {
	Name            *string
	Provider        *string
	BaseURL         *string
	APIKeyEncrypted *string
	// ClearAPIKey, when true, sets the stored API key to NULL regardless of
	// APIKeyEncrypted.
	ClearAPIKey     bool
	AzureDeployment *string
	AzureAPIVersion *string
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
	// Weight, when non-nil, replaces the stored routing weight.
	Weight *int
	// Priority, when non-nil, replaces the stored routing priority.
	Priority *int
	// PIIFilter, when non-nil, sets the PII anonymization override for this
	// deployment. true enables anonymization; false disables it.
	PIIFilter *bool
	// ClearPIIFilter, when true, sets the pii_filter column to NULL regardless
	// of the PIIFilter pointer value. Allows callers to revert to inherit-from-model.
	ClearPIIFilter bool
	// FunctionalProbe, when non-nil, sets the functional health probe override
	// for this deployment to 0 or 1.
	FunctionalProbe *bool
	// ClearFunctionalProbe, when true, sets functional_probe to NULL regardless
	// of FunctionalProbe. Reverts to inherit-from-model.
	ClearFunctionalProbe bool
	// Guard, when non-nil, applies the update only while the row still has the
	// destination the caller read; otherwise ErrDestinationChanged is returned.
	Guard *DestinationGuard
}

// CreateDeployment inserts a new deployment and returns the persisted record.
// It returns ErrConflict if a deployment with the same (model_id, name) pair already exists.
// It returns ErrReservedValue if the name contains the reserved soft-delete
// tombstone marker (see tombstone.go).
func (d *DB) CreateDeployment(ctx context.Context, params CreateDeploymentParams) (*Deployment, error) {
	if ContainsTombstoneMarker(params.Name) {
		return nil, fmt.Errorf("create deployment: %w", ErrReservedValue)
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("create deployment: generate id: %w", err)
	}

	weight := params.Weight
	if weight < 1 {
		weight = 1
	}

	apiKeyEncrypted, err := params.SealAPIKey.seal(id.String())
	if err != nil {
		return nil, fmt.Errorf("create deployment: %w", err)
	}

	p := d.dialect.Placeholder
	insertQuery := "INSERT INTO model_deployments " +
		"(id, model_id, name, provider, base_url, api_key_encrypted, " +
		"azure_deployment, azure_api_version, gcp_project, gcp_location, region, bedrock_model_id, bedrock_auth, bedrock_role_arn, " +
		"weight, priority, is_active, pii_filter, functional_probe, " +
		"created_at, updated_at) " +
		"VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " + p(5) + ", " + p(6) + ", " +
		p(7) + ", " + p(8) + ", " + p(9) + ", " + p(10) + ", " + p(11) + ", " + p(12) + ", " +
		p(13) + ", " + p(14) + ", " + p(15) + ", " + p(16) + ", " +
		"1, " + p(17) + ", " + p(18) + ", CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)"

	selectQuery := "SELECT " + deploymentSelectColumns +
		" FROM model_deployments WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var dep *Deployment
	err = d.WithTx(ctx, func(q Querier) error {
		_, execErr := q.ExecContext(ctx, insertQuery,
			id.String(),
			params.ModelID,
			params.Name,
			params.Provider,
			params.BaseURL,
			apiKeyEncrypted,
			params.AzureDeployment,
			params.AzureAPIVersion,
			params.GCPProject,
			params.GCPLocation,
			params.Region,
			params.BedrockModelID,
			normalizeBedrockAuth(params.BedrockAuth),
			params.BedrockRoleARN,
			weight,
			params.Priority,
			boolPtrToNullableInt(params.PIIFilter),
			boolPtrToNullableInt(params.FunctionalProbe),
		)
		if execErr != nil {
			return translateError(execErr)
		}

		row := q.QueryRowContext(ctx, selectQuery, id.String())
		var scanErr error
		dep, scanErr = scanDeployment(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("create deployment: %w", err)
	}
	return dep, nil
}

// GetDeployment retrieves an active deployment by its ID.
// It returns ErrNotFound if the deployment does not exist or has been soft-deleted.
func (d *DB) GetDeployment(ctx context.Context, id string) (*Deployment, error) {
	query := "SELECT " + deploymentSelectColumns +
		" FROM model_deployments WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, id)
	dep, err := scanDeployment(row)
	if err != nil {
		return nil, fmt.Errorf("get deployment %s: %w", id, translateError(err))
	}
	return dep, nil
}

// ListDeployments returns all non-deleted deployments for the given model,
// ordered by priority ascending (lowest value first). Both active and inactive
// deployments are included. Use ListActiveDeployments for load-balancer paths.
func (d *DB) ListDeployments(ctx context.Context, modelID string) ([]Deployment, error) {
	query := "SELECT " + deploymentSelectColumns +
		" FROM model_deployments" +
		" WHERE model_id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL" +
		" ORDER BY priority ASC, id ASC"

	rows, err := d.sql.QueryContext(ctx, query, modelID)
	if err != nil {
		return nil, fmt.Errorf("list deployments query: %w", err)
	}
	defer rows.Close()

	var deps []Deployment
	for rows.Next() {
		dep, scanErr := scanDeployment(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("list deployments scan: %w", scanErr)
		}
		deps = append(deps, *dep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list deployments rows: %w", err)
	}

	return deps, nil
}

// ListActiveDeployments returns all active (is_active=1), non-deleted deployments
// for the given model, ordered by priority ascending. This is the path used by
// the load balancer on every proxy request.
func (d *DB) ListActiveDeployments(ctx context.Context, modelID string) ([]Deployment, error) {
	query := "SELECT " + deploymentSelectColumns +
		" FROM model_deployments" +
		" WHERE model_id = " + d.dialect.Placeholder(1) +
		" AND is_active = 1 AND deleted_at IS NULL" +
		" ORDER BY priority ASC, id ASC"

	rows, err := d.sql.QueryContext(ctx, query, modelID)
	if err != nil {
		return nil, fmt.Errorf("list active deployments query: %w", err)
	}
	defer rows.Close()

	var deps []Deployment
	for rows.Next() {
		dep, scanErr := scanDeployment(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("list active deployments scan: %w", scanErr)
		}
		deps = append(deps, *dep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list active deployments rows: %w", err)
	}

	return deps, nil
}

// deploymentUpdateQuery returns the UPDATE that applies params to the live deployment id and
// its arguments. The query is empty when params changes nothing.
func (d *DB) deploymentUpdateQuery(id string, params UpdateDeploymentParams) (string, []any) {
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
	if params.Weight != nil {
		setClauses = append(setClauses, "weight = "+p(argN))
		args = append(args, *params.Weight)
		argN++
	}
	if params.Priority != nil {
		setClauses = append(setClauses, "priority = "+p(argN))
		args = append(args, *params.Priority)
		argN++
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

	if len(setClauses) == 0 {
		return "", nil
	}

	setClauses = append(setClauses, "updated_at = CURRENT_TIMESTAMP")

	updateQuery := "UPDATE model_deployments SET " + strings.Join(setClauses, ", ") +
		" WHERE id = " + p(argN) + " AND deleted_at IS NULL"
	args = append(args, id)
	if params.Guard != nil {
		cond, condArgs := params.Guard.condition(p, argN+1)
		updateQuery += cond
		args = append(args, condArgs...)
	}

	return updateQuery, args
}

// UpdateDeployment applies a partial update to an active deployment.
// Only non-nil fields in params are written. If all fields are nil the record
// is returned unchanged without issuing an UPDATE.
// It returns ErrNotFound if the deployment does not exist or has been soft-deleted,
// ErrConflict if the new name collides with an existing deployment on the same
// model, ErrReservedValue if the new name contains the reserved
// soft-delete tombstone marker (see tombstone.go), and ErrDestinationChanged if
// params.Guard is set and the row no longer matches it.
func (d *DB) UpdateDeployment(ctx context.Context, id string, params UpdateDeploymentParams) (*Deployment, error) {
	if params.Name != nil && ContainsTombstoneMarker(*params.Name) {
		return nil, fmt.Errorf("update deployment %s: %w", id, ErrReservedValue)
	}

	p := d.dialect.Placeholder
	updateQuery, args := d.deploymentUpdateQuery(id, params)
	if updateQuery == "" {
		return d.GetDeployment(ctx, id)
	}

	selectQuery := "SELECT " + deploymentSelectColumns +
		" FROM model_deployments WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var dep *Deployment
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
				"SELECT id FROM model_deployments WHERE id = "+p(1)+" AND deleted_at IS NULL", id)
		}

		row := q.QueryRowContext(ctx, selectQuery, id)
		var scanErr error
		dep, scanErr = scanDeployment(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("update deployment %s: %w", id, err)
	}
	return dep, nil
}

// DeleteDeployment soft-deletes an active deployment by setting deleted_at.
// The name column is mangled with a tombstone suffix so its value is freed
// for reuse immediately; see StripTombstone and #172.
// It returns ErrNotFound if the deployment does not exist or is already deleted.
// It returns ErrConflict when a legacy row occupies the tombstone value; rename that row to resolve.
func (d *DB) DeleteDeployment(ctx context.Context, id string) error {
	p := d.dialect.Placeholder
	query := "UPDATE model_deployments SET name = name || ':deleted:' || id, " +
		"deleted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP " +
		"WHERE id = " + p(1) + " AND deleted_at IS NULL"

	result, err := d.sql.ExecContext(ctx, query, id)
	if err != nil {
		translated := translateError(err)
		if errors.Is(translated, ErrConflict) {
			return fmt.Errorf("delete deployment %s: legacy row occupies tombstone value: %w", id, ErrConflict)
		}
		return fmt.Errorf("delete deployment %s: %w", id, translated)
	}

	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete deployment %s rows affected: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("delete deployment %s: %w", id, ErrNotFound)
	}

	return nil
}

// ListDeploymentsByModelIDs returns all active non-deleted deployments for the
// given model IDs, grouped by model ID.
func (d *DB) ListDeploymentsByModelIDs(ctx context.Context, modelIDs []string) (map[string][]Deployment, error) {
	if len(modelIDs) == 0 {
		return nil, nil
	}

	// Build placeholder string: ?,?,? or $1,$2,$3
	placeholders := make([]string, len(modelIDs))
	args := make([]any, len(modelIDs))
	for i, id := range modelIDs {
		placeholders[i] = d.dialect.Placeholder(i + 1)
		args[i] = id
	}

	query := "SELECT " + deploymentSelectColumns +
		" FROM model_deployments WHERE model_id IN (" + strings.Join(placeholders, ",") + ")" +
		" AND deleted_at IS NULL ORDER BY priority ASC, id ASC"

	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("ListDeploymentsByModelIDs: %w", err)
	}
	defer rows.Close()

	result := make(map[string][]Deployment)
	for rows.Next() {
		dep, scanErr := scanDeployment(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("ListDeploymentsByModelIDs scan: %w", scanErr)
		}
		result[dep.ModelID] = append(result[dep.ModelID], *dep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListDeploymentsByModelIDs rows: %w", err)
	}
	return result, nil
}

// scanDeployment scans a single deployment row. The scanner may be a *sql.Row
// (from QueryRowContext) or *sql.Rows (from QueryContext); both satisfy the interface.
func scanDeployment(scanner interface{ Scan(...any) error }) (*Deployment, error) {
	var dep Deployment
	var isActiveInt int
	var piiFilterInt *int64
	var functionalProbeInt *int64
	err := scanner.Scan(
		&dep.ID, &dep.ModelID, &dep.Name, &dep.Provider, &dep.BaseURL, &dep.APIKeyEncrypted,
		&dep.AzureDeployment, &dep.AzureAPIVersion, &dep.GCPProject, &dep.GCPLocation,
		&dep.Region, &dep.BedrockModelID, &dep.BedrockAuth, &dep.BedrockRoleARN,
		&dep.Weight, &dep.Priority,
		&isActiveInt, &dep.CreatedAt, &dep.UpdatedAt, &dep.DeletedAt,
		&piiFilterInt, &functionalProbeInt,
	)
	if err != nil {
		return nil, err
	}
	dep.IsActive = isActiveInt == 1
	dep.PIIFilter = nullableIntToBoolPtr(piiFilterInt)
	dep.FunctionalProbe = nullableIntToBoolPtr(functionalProbeInt)
	return &dep, nil
}
