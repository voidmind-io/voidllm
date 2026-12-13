package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// ErrScopeExceeded is returned when a self-issued key would be broader than the
// key issuing it.
var ErrScopeExceeded = errors.New("scope exceeds issuing key")

// ErrIssuerExpired is returned when the key issuing a self-issued key has
// already expired.
var ErrIssuerExpired = errors.New("issuing key expired")

// CreateSelfIssuedKey creates a user key for the owner of the issuing key
// parentID. Unless the issuing key is a session key (a login token that stands
// for the whole user), the new key may be at most as capable as the issuing
// key: it takes the issuing key's team binding, budget lineage and limits, and
// copies its model and MCP allowlists in the same transaction, and its expiry
// is never later than the issuing key's. A params.TeamID that differs from the
// issuing key's team yields ErrScopeExceeded. The issuing key must be active,
// in params.OrgID and owned by params.UserID, otherwise ErrNotFound is
// returned; an issuing key whose expiry has passed yields ErrIssuerExpired.
// Callers that are exempt from inheritance (system admins) use CreateAPIKey. params.KeyType must be the user key type.
func (d *DB) CreateSelfIssuedKey(ctx context.Context, parentID string, params CreateAPIKeyParams) (*APIKey, error) {
	if params.KeyType != keygen.KeyTypeUser || params.UserID == nil {
		return nil, fmt.Errorf("create self-issued key: %w", ErrScopeExceeded)
	}
	parent, err := d.GetAPIKey(ctx, parentID)
	if err != nil {
		return nil, fmt.Errorf("create self-issued key: get issuing key: %w", err)
	}
	if parent.DeletedAt != nil || parent.OrgID != params.OrgID || parent.UserID == nil || *parent.UserID != *params.UserID {
		return nil, fmt.Errorf("create self-issued key: %w", ErrNotFound)
	}
	if parent.ExpiresAt != nil {
		exp, parseErr := ParseStoredTimestamp(*parent.ExpiresAt)
		if parseErr != nil {
			return nil, fmt.Errorf("create self-issued key: %w", parseErr)
		}
		if !exp.After(time.Now()) {
			return nil, fmt.Errorf("create self-issued key: %w", ErrIssuerExpired)
		}
	}
	if parent.KeyType == keygen.KeyTypeSession {
		return d.CreateAPIKey(ctx, params)
	}

	if parent.TeamID != nil && *parent.TeamID != "" {
		if params.TeamID != nil && *params.TeamID != "" && *params.TeamID != *parent.TeamID {
			return nil, fmt.Errorf("create self-issued key: %w", ErrScopeExceeded)
		}
		params.TeamID = parent.TeamID
	}
	if parent.ExpiresAt != nil {
		parentExp, parseErr := ParseStoredTimestamp(*parent.ExpiresAt)
		if parseErr != nil {
			return nil, fmt.Errorf("create self-issued key: %w", parseErr)
		}
		capped := FormatTimestamp(parentExp)
		if params.ExpiresAt != nil {
			if reqExp, reqErr := ParseStoredTimestamp(*params.ExpiresAt); reqErr == nil && reqExp.Before(parentExp) {
				capped = FormatTimestamp(reqExp)
			}
		}
		params.ExpiresAt = &capped
	}
	newID, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("create self-issued key: generate id: %w", err)
	}
	p := d.dialect.Placeholder
	insertQuery := "INSERT INTO api_keys " +
		"(id, key_hash, key_hint, key_type, name, " +
		"org_id, team_id, user_id, service_account_id, " +
		"daily_token_limit, monthly_token_limit, requests_per_minute, requests_per_day, daily_cost_limit, monthly_cost_limit, " +
		"expires_at, created_by, budget_key_id, tokens_per_minute, created_at, updated_at) " +
		"VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " + p(5) + ", " +
		p(6) + ", " + p(7) + ", " + p(8) + ", " + p(9) + ", " +
		p(10) + ", " + p(11) + ", " + p(12) + ", " + p(13) + ", " +
		p(14) + ", " + p(15) + ", " + p(16) + ", " + p(17) + ", " + p(18) + ", " + p(19) + ", " +
		"CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)"
	lineageQuery := "SELECT COALESCE(budget_key_id, id), daily_token_limit, monthly_token_limit, " +
		"requests_per_minute, requests_per_day, daily_cost_limit, monthly_cost_limit, tokens_per_minute " +
		"FROM api_keys WHERE id = " + p(1) + " AND deleted_at IS NULL AND org_id = " + p(2)
	selectQuery := "SELECT " + apiKeySelectColumns + " FROM api_keys WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var key *APIKey
	txErr := d.WithTx(ctx, func(q Querier) error {
		var l APIKey
		var budgetKeyID string
		if err := q.QueryRowContext(ctx, lineageQuery, parentID, params.OrgID).Scan(
			&budgetKeyID, &l.DailyTokenLimit, &l.MonthlyTokenLimit, &l.RequestsPerMinute,
			&l.RequestsPerDay, &l.DailyCostLimit, &l.MonthlyCostLimit, &l.TokensPerMinute); err != nil {
			return fmt.Errorf("resolve budget lineage: %w", translateError(err))
		}
		if _, err := q.ExecContext(ctx, insertQuery,
			newID.String(), params.KeyHash, params.KeyHint, params.KeyType, params.Name,
			params.OrgID, params.TeamID, params.UserID, nil,
			l.DailyTokenLimit, l.MonthlyTokenLimit, l.RequestsPerMinute, l.RequestsPerDay,
			l.DailyCostLimit, l.MonthlyCostLimit,
			params.ExpiresAt, params.CreatedBy, budgetKeyID, l.TokensPerMinute,
		); err != nil {
			return fmt.Errorf("insert key: %w", translateError(err))
		}
		if err := copyKeyAccessRows(ctx, q, d.dialect, "key_model_access", "model_name", parentID, newID.String()); err != nil {
			return err
		}
		if err := copyKeyAccessRows(ctx, q, d.dialect, "key_mcp_access", "server_id", parentID, newID.String()); err != nil {
			return err
		}
		var scanErr error
		key, scanErr = scanAPIKey(q.QueryRowContext(ctx, selectQuery, newID.String()))
		if scanErr != nil {
			return fmt.Errorf("scan new key: %w", translateError(scanErr))
		}
		return nil
	})
	if txErr != nil {
		return nil, fmt.Errorf("create self-issued key: %w", txErr)
	}
	return key, nil
}
