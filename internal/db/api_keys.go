package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/voidmind-io/voidllm/internal/money"
)

// apiKeySelectColumns is the ordered column list used in all api_keys SELECT queries.
// It must match the scan order in scanAPIKey exactly.
// key_hash is included for cache population; it must never be exposed in API responses.
const apiKeySelectColumns = "id, key_hash, key_hint, key_type, name, " +
	"org_id, team_id, user_id, service_account_id, " +
	"daily_token_limit, monthly_token_limit, requests_per_minute, requests_per_day, daily_cost_limit, monthly_cost_limit, tokens_per_minute, " +
	"expires_at, last_used_at, created_by, created_at, updated_at, deleted_at, budget_key_id"

// APIKey represents an API key record in the database.
// KeyHash is included for cache keying and must never be included in API responses.
type APIKey struct {
	ID                string
	KeyHash           string
	KeyHint           string
	KeyType           string
	Name              string
	OrgID             string
	TeamID            *string
	UserID            *string
	ServiceAccountID  *string
	DailyTokenLimit   int64
	MonthlyTokenLimit int64
	RequestsPerMinute int
	RequestsPerDay    int
	DailyCostLimit    money.Micros
	MonthlyCostLimit  money.Micros
	TokensPerMinute   int64
	ExpiresAt         *string
	LastUsedAt        *string
	CreatedBy         string
	CreatedAt         string
	UpdatedAt         string
	DeletedAt         *string
	// BudgetKeyID is the key ID the key's token and cost budget counters are
	// keyed by. Nil means the key's own ID; a key created by a rotation holds
	// the root key ID of its rotation lineage.
	BudgetKeyID *string
}

// CreateAPIKeyParams holds the input for creating an API key.
type CreateAPIKeyParams struct {
	// KeyHash is the HMAC-SHA256 hash of the raw key. Never store the raw key.
	KeyHash           string
	KeyHint           string
	KeyType           string
	Name              string
	OrgID             string
	TeamID            *string
	UserID            *string
	ServiceAccountID  *string
	DailyTokenLimit   int64
	MonthlyTokenLimit int64
	RequestsPerMinute int
	RequestsPerDay    int
	DailyCostLimit    money.Micros
	MonthlyCostLimit  money.Micros
	TokensPerMinute   int64
	ExpiresAt         *string
	CreatedBy         string
}

// UpdateAPIKeyParams holds optional fields for updating an API key.
// A nil pointer means the field is not changed.
type UpdateAPIKeyParams struct {
	Name              *string
	DailyTokenLimit   *int64
	MonthlyTokenLimit *int64
	RequestsPerMinute *int
	RequestsPerDay    *int
	DailyCostLimit    *money.Micros
	MonthlyCostLimit  *money.Micros
	TokensPerMinute   *int64
	ExpiresAt         *string
}

// CreateAPIKey inserts a new API key and returns the persisted record.
func (d *DB) CreateAPIKey(ctx context.Context, params CreateAPIKeyParams) (*APIKey, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("create api key: generate id: %w", err)
	}

	var key *APIKey
	err = d.WithTx(ctx, func(q Querier) error {
		// A session key must never outlive its user.
		if params.KeyType == "session_key" && params.UserID != nil {
			if err := d.lockSessionOwner(ctx, q, *params.UserID, ""); err != nil {
				return err
			}
		}
		var err error
		key, err = d.insertAPIKey(ctx, q, id.String(), params)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create api key: %w", err)
	}
	return key, nil
}

// CreateSession stores the session key of a sign-in and ends the other sessions
// of the user, in one transaction. params.UserID names the user.
// checkedPasswordHash is the stored hash the sign-in verified the password
// against, or empty for a sign-in without a password. It returns the new key and
// the key hashes of the ended sessions for cache eviction. It returns
// ErrNotFound, changing nothing, when the user or the organization is deleted or
// the stored password is no longer the verified one.
func (d *DB) CreateSession(ctx context.Context, params CreateAPIKeyParams, checkedPasswordHash string) (*APIKey, []string, error) {
	if params.UserID == nil {
		return nil, nil, fmt.Errorf("create session: no user: %w", ErrNotFound)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, nil, fmt.Errorf("create session: generate id: %w", err)
	}

	p := d.dialect.Placeholder
	var key *APIKey
	var revoked []string
	err = d.WithTx(ctx, func(q Querier) error {
		// Organization before user: the lock order of mcp_user_oauth.go.
		if err := d.lockLiveParent(ctx, q, "organizations", params.OrgID); err != nil {
			return err
		}
		if err := d.lockSessionOwner(ctx, q, *params.UserID, checkedPasswordHash); err != nil {
			return err
		}
		var err error
		revoked, err = d.deleteSessionKeys(ctx, q, "user_id = "+p(1)+" AND key_type = "+p(2), *params.UserID, "session_key")
		if err != nil {
			return err
		}
		key, err = d.insertAPIKey(ctx, q, id.String(), params)
		return err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create session: %w", err)
	}
	return key, revoked, nil
}

// lockSessionOwner touches the row of the user who gets a session, which takes
// its row lock until the transaction ends: a concurrent deletion or password
// change either waits, and then ends the new session, or has committed, and this
// update matches nothing. With a passwordHash the stored hash must still be that
// one.
func (d *DB) lockSessionOwner(ctx context.Context, q Querier, userID, passwordHash string) error {
	args := d.newQueryArgs()
	query := "UPDATE users SET updated_at = updated_at WHERE id = " + args.bind(userID) + " AND deleted_at IS NULL"
	if passwordHash != "" {
		query += " AND password_hash = " + args.bind(passwordHash)
	}
	result, err := q.ExecContext(ctx, query, args.args...)
	if err != nil {
		return translateError(err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("lock session owner rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// insertAPIKey inserts an api_keys row using q and returns it.
func (d *DB) insertAPIKey(ctx context.Context, q Querier, id string, params CreateAPIKeyParams) (*APIKey, error) {
	p := d.dialect.Placeholder
	insertQuery := "INSERT INTO api_keys " +
		"(id, key_hash, key_hint, key_type, name, " +
		"org_id, team_id, user_id, service_account_id, " +
		"daily_token_limit, monthly_token_limit, requests_per_minute, requests_per_day, daily_cost_limit, monthly_cost_limit, " +
		"expires_at, created_by, tokens_per_minute, created_at, updated_at) " +
		"VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " + p(5) + ", " +
		p(6) + ", " + p(7) + ", " + p(8) + ", " + p(9) + ", " +
		p(10) + ", " + p(11) + ", " + p(12) + ", " + p(13) + ", " +
		p(14) + ", " + p(15) + ", " + p(16) + ", " + p(17) + ", " + p(18) + ", " +
		"CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)"

	selectQuery := "SELECT " + apiKeySelectColumns +
		" FROM api_keys WHERE id = " + p(1) + " AND deleted_at IS NULL"

	if _, err := q.ExecContext(ctx, insertQuery,
		id,
		params.KeyHash,
		params.KeyHint,
		params.KeyType,
		params.Name,
		params.OrgID,
		params.TeamID,
		params.UserID,
		params.ServiceAccountID,
		params.DailyTokenLimit,
		params.MonthlyTokenLimit,
		params.RequestsPerMinute,
		params.RequestsPerDay,
		params.DailyCostLimit,
		params.MonthlyCostLimit,
		params.ExpiresAt,
		params.CreatedBy,
		params.TokensPerMinute,
	); err != nil {
		return nil, translateError(err)
	}
	return scanAPIKey(q.QueryRowContext(ctx, selectQuery, id))
}

// GetAPIKey retrieves an active API key by its ID.
// It returns ErrNotFound if the key does not exist or has been soft-deleted.
func (d *DB) GetAPIKey(ctx context.Context, id string) (*APIKey, error) {
	query := "SELECT " + apiKeySelectColumns +
		" FROM api_keys WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, id)
	key, err := scanAPIKey(row)
	if err != nil {
		return nil, fmt.Errorf("get api key %s: %w", id, translateError(err))
	}
	return key, nil
}

// ListAPIKeys returns a page of API keys for the given org, ordered by ID ascending.
// cursor is an exclusive lower bound on ID for keyset pagination; pass "" to start from the beginning.
// limit controls the maximum number of records returned.
// includeDeleted controls whether soft-deleted keys are included.
// userID alone restricts the list to that user's keys. teamIDs selects a team
// scope: the team keys of those teams plus, when userID is also set, all of
// that user's own keys. Empty means the filter is not applied.
func (d *DB) ListAPIKeys(ctx context.Context, orgID, userID string, teamIDs []string, cursor string, limit int, includeDeleted bool) ([]APIKey, error) {
	q := d.newQueryArgs()
	conditions := apiKeyScopeConditions(q, orgID, userID, teamIDs, includeDeleted)
	if cursor != "" {
		conditions = append(conditions, "id > "+q.bind(cursor))
	}

	query := "SELECT " + apiKeySelectColumns + " FROM api_keys" +
		" WHERE " + strings.Join(conditions, " AND ") +
		" ORDER BY id ASC LIMIT " + q.bind(limit)

	rows, err := d.sql.QueryContext(ctx, query, q.args...)
	if err != nil {
		return nil, fmt.Errorf("list api keys query: %w", err)
	}
	defer rows.Close()

	var keys []APIKey
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(
			&k.ID, &k.KeyHash, &k.KeyHint, &k.KeyType, &k.Name,
			&k.OrgID, &k.TeamID, &k.UserID, &k.ServiceAccountID,
			&k.DailyTokenLimit, &k.MonthlyTokenLimit,
			&k.RequestsPerMinute, &k.RequestsPerDay,
			&k.DailyCostLimit, &k.MonthlyCostLimit,
			&k.TokensPerMinute,
			&k.ExpiresAt, &k.LastUsedAt,
			&k.CreatedBy, &k.CreatedAt, &k.UpdatedAt, &k.DeletedAt, &k.BudgetKeyID,
		); err != nil {
			return nil, fmt.Errorf("list api keys scan: %w", err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list api keys rows: %w", err)
	}

	return keys, nil
}

// UpdateAPIKey applies a partial update to an active API key.
// Only non-nil fields in params are written. If all fields are nil the record
// is returned unchanged without issuing an UPDATE.
// It returns ErrNotFound if the key does not exist or has been soft-deleted.
func (d *DB) UpdateAPIKey(ctx context.Context, id string, params UpdateAPIKeyParams) (*APIKey, error) {
	p := d.dialect.Placeholder
	argN := 1
	var setClauses []string
	var args []any

	if params.Name != nil {
		setClauses = append(setClauses, "name = "+p(argN))
		args = append(args, *params.Name)
		argN++
	}
	if params.DailyTokenLimit != nil {
		setClauses = append(setClauses, "daily_token_limit = "+p(argN))
		args = append(args, *params.DailyTokenLimit)
		argN++
	}
	if params.MonthlyTokenLimit != nil {
		setClauses = append(setClauses, "monthly_token_limit = "+p(argN))
		args = append(args, *params.MonthlyTokenLimit)
		argN++
	}
	if params.RequestsPerMinute != nil {
		setClauses = append(setClauses, "requests_per_minute = "+p(argN))
		args = append(args, *params.RequestsPerMinute)
		argN++
	}
	if params.RequestsPerDay != nil {
		setClauses = append(setClauses, "requests_per_day = "+p(argN))
		args = append(args, *params.RequestsPerDay)
		argN++
	}
	if params.DailyCostLimit != nil {
		setClauses = append(setClauses, "daily_cost_limit = "+p(argN))
		args = append(args, int64(*params.DailyCostLimit))
		argN++
	}
	if params.MonthlyCostLimit != nil {
		setClauses = append(setClauses, "monthly_cost_limit = "+p(argN))
		args = append(args, int64(*params.MonthlyCostLimit))
		argN++
	}
	if params.TokensPerMinute != nil {
		setClauses = append(setClauses, "tokens_per_minute = "+p(argN))
		args = append(args, *params.TokensPerMinute)
		argN++
	}
	if params.ExpiresAt != nil {
		setClauses = append(setClauses, "expires_at = "+p(argN))
		args = append(args, *params.ExpiresAt)
		argN++
	}

	if len(setClauses) == 0 {
		return d.GetAPIKey(ctx, id)
	}

	// The token and cost limits are budget limits: they apply to every
	// non-deleted key of the budget lineage, so the new values are written to
	// the sibling keys too. The other fields stay per key.
	var sibClauses []string
	var sibArgs []any
	addSibling := func(col string, v any) {
		sibClauses = append(sibClauses, col+" = "+p(len(sibArgs)+1))
		sibArgs = append(sibArgs, v)
	}
	if params.DailyTokenLimit != nil {
		addSibling("daily_token_limit", *params.DailyTokenLimit)
	}
	if params.MonthlyTokenLimit != nil {
		addSibling("monthly_token_limit", *params.MonthlyTokenLimit)
	}
	if params.DailyCostLimit != nil {
		addSibling("daily_cost_limit", int64(*params.DailyCostLimit))
	}
	if params.MonthlyCostLimit != nil {
		addSibling("monthly_cost_limit", int64(*params.MonthlyCostLimit))
	}

	setClauses = append(setClauses, "updated_at = CURRENT_TIMESTAMP")

	updateQuery := "UPDATE api_keys SET " + strings.Join(setClauses, ", ") +
		" WHERE id = " + p(argN) + " AND deleted_at IS NULL"
	args = append(args, id)

	selectQuery := "SELECT " + apiKeySelectColumns +
		" FROM api_keys WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var key *APIKey
	err := d.WithTx(ctx, func(q Querier) error {
		// A budget limit change is written to every non-deleted key of the
		// lineage (expired ones included, so reactivating a key never brings
		// back stale limits) in one statement, which takes the row locks in a
		// single pass. Two concurrent edits on different keys of a lineage
		// therefore queue instead of deadlocking on each other's rows.
		if len(sibClauses) > 0 {
			sibQuery := "UPDATE api_keys SET " + strings.Join(sibClauses, ", ") + ", updated_at = CURRENT_TIMESTAMP" +
				" WHERE COALESCE(budget_key_id, id) = (SELECT COALESCE(budget_key_id, id) FROM api_keys WHERE id = " + p(len(sibArgs)+1) + " AND deleted_at IS NULL)" +
				" AND org_id = (SELECT org_id FROM api_keys WHERE id = " + p(len(sibArgs)+2) + " AND deleted_at IS NULL)" +
				" AND deleted_at IS NULL"
			sibArgs = append(sibArgs, id, id)
			if _, execErr := q.ExecContext(ctx, sibQuery, sibArgs...); execErr != nil {
				return fmt.Errorf("update lineage limits: %w", translateError(execErr))
			}
		}

		result, execErr := q.ExecContext(ctx, updateQuery, args...)
		if execErr != nil {
			return translateError(execErr)
		}

		n, rowsErr := result.RowsAffected()
		if rowsErr != nil {
			return fmt.Errorf("rows affected: %w", rowsErr)
		}
		if n == 0 {
			return ErrNotFound
		}

		row := q.QueryRowContext(ctx, selectQuery, id)
		var scanErr error
		key, scanErr = scanAPIKey(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("update api key %s: %w", id, err)
	}
	return key, nil
}

// ListBudgetLineageKeys returns the active (not deleted, not expired) keys that
// share the budget of the key id, excluding the key itself. Callers use it to
// refresh the cache entries of keys whose limits changed together with id's.
// It returns an empty slice when id is unknown or has no siblings.
func (d *DB) ListBudgetLineageKeys(ctx context.Context, id string) ([]APIKey, error) {
	p := d.dialect.Placeholder
	query := "SELECT " + apiKeySelectColumns + " FROM api_keys" +
		" WHERE COALESCE(budget_key_id, id) = (SELECT COALESCE(budget_key_id, id) FROM api_keys WHERE id = " + p(1) + ")" +
		" AND id != " + p(2) +
		" AND org_id = (SELECT org_id FROM api_keys WHERE id = " + p(3) + ")" +
		" AND deleted_at IS NULL AND (expires_at IS NULL OR expires_at > " + p(4) + ")" +
		" ORDER BY id"
	rows, err := d.sql.QueryContext(ctx, query, id, id, id, FormatTimestamp(time.Now()))
	if err != nil {
		return nil, fmt.Errorf("ListBudgetLineageKeys query: %w", err)
	}
	defer rows.Close()

	var keys []APIKey
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(
			&k.ID, &k.KeyHash, &k.KeyHint, &k.KeyType, &k.Name,
			&k.OrgID, &k.TeamID, &k.UserID, &k.ServiceAccountID,
			&k.DailyTokenLimit, &k.MonthlyTokenLimit,
			&k.RequestsPerMinute, &k.RequestsPerDay,
			&k.DailyCostLimit, &k.MonthlyCostLimit,
			&k.TokensPerMinute,
			&k.ExpiresAt, &k.LastUsedAt,
			&k.CreatedBy, &k.CreatedAt, &k.UpdatedAt, &k.DeletedAt, &k.BudgetKeyID,
		); err != nil {
			return nil, fmt.Errorf("ListBudgetLineageKeys scan: %w", err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListBudgetLineageKeys rows: %w", err)
	}
	return keys, nil
}

// sessionAccessTables lists the tables whose rows reference api_keys(id) and
// must be removed before a session key row can be deleted.
var sessionAccessTables = []string{"key_model_access", "key_mcp_access"}

// deleteSessionKeys selects the id and key hash of the session keys matched by
// where (with args), then deletes their access rows and the keys strictly by
// that selected id list. A session created concurrently after the SELECT is
// therefore neither deleted nor missed by the caller's cache eviction. It must
// run inside a transaction and returns exactly the hashes of the deleted ids.
func (d *DB) deleteSessionKeys(ctx context.Context, q Querier, where string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT id, key_hash FROM api_keys WHERE "+where, args...)
	if err != nil {
		return nil, fmt.Errorf("select session keys: %w", translateError(err))
	}
	defer rows.Close()
	var ids, hashes []string
	for rows.Next() {
		var id, hash string
		if err := rows.Scan(&id, &hash); err != nil {
			return nil, fmt.Errorf("scan session key: %w", err)
		}
		ids = append(ids, id)
		hashes = append(hashes, hash)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate session keys: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close session keys: %w", err)
	}
	if len(ids) == 0 {
		return nil, nil
	}

	placeholders := make([]string, len(ids))
	idArgs := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = d.dialect.Placeholder(i + 1)
		idArgs[i] = id
	}
	inList := "(" + strings.Join(placeholders, ", ") + ")"

	for _, table := range sessionAccessTables {
		if _, err := q.ExecContext(ctx, "DELETE FROM "+table+" WHERE key_id IN "+inList, idArgs...); err != nil {
			return nil, fmt.Errorf("delete %s: %w", table, translateError(err))
		}
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM api_keys WHERE id IN "+inList, idArgs...); err != nil {
		return nil, fmt.Errorf("delete session keys: %w", translateError(err))
	}
	return hashes, nil
}

// RevokeSessionKey hard-deletes a single session key by ID together with any
// model and MCP access rows that reference it, in one transaction. Only rows
// with key_type session_key are affected, so a non-session key ID is a no-op.
// It returns the key hashes it deleted (empty when nothing matched), so the
// caller can evict them from caches. It is idempotent.
func (d *DB) RevokeSessionKey(ctx context.Context, keyID string) ([]string, error) {
	p := d.dialect.Placeholder
	where := "id = " + p(1) + " AND key_type = " + p(2)

	var hashes []string
	err := d.WithTx(ctx, func(q Querier) error {
		var err error
		hashes, err = d.deleteSessionKeys(ctx, q, where, keyID, "session_key")
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("revoke session key %s: %w", keyID, err)
	}
	return hashes, nil
}

// ChangePasswordAndRevokeOtherSessions atomically updates a user's password hash
// and hard-deletes all session keys for that user except the one identified by
// exceptKeyID. Both operations run in a single transaction: if either fails the
// whole operation is rolled back so the DB is never left in a partially-updated
// state. It returns the key hashes of the revoked sessions so the caller can
// evict them from caches, or ErrNotFound if the user does not exist or has been
// soft-deleted, or when the stored password is no longer checkedPasswordHash,
// the one the current password was verified against.
func (d *DB) ChangePasswordAndRevokeOtherSessions(ctx context.Context, userID, checkedPasswordHash, newPasswordHash, exceptKeyID string) ([]string, error) {
	p := d.dialect.Placeholder

	updateQuery := "UPDATE users SET password_hash = " + p(1) +
		", updated_at = CURRENT_TIMESTAMP" +
		" WHERE id = " + p(2) + " AND deleted_at IS NULL AND password_hash = " + p(3)
	where := "user_id = " + p(1) + " AND key_type = " + p(2) + " AND id != " + p(3)

	var hashes []string
	err := d.WithTx(ctx, func(q Querier) error {
		result, err := q.ExecContext(ctx, updateQuery, newPasswordHash, userID, checkedPasswordHash)
		if err != nil {
			return fmt.Errorf("update password hash: %w", translateError(err))
		}
		n, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("update password hash rows affected: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		hashes, err = d.deleteSessionKeys(ctx, q, where, userID, "session_key", exceptKeyID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return hashes, nil
}

// RevokeTeamKeysOfUser soft-deletes every active user key of the given user
// that is bound to the given team, in one transaction. It returns the key
// hashes of the revoked keys so the caller can evict them from caches; the
// result is empty when nothing matched. It is idempotent.
func (d *DB) RevokeTeamKeysOfUser(ctx context.Context, userID, teamID string) ([]string, error) {
	var hashes []string
	err := d.WithTx(ctx, func(q Querier) error {
		h, err := d.revokeTeamKeysOfUser(ctx, q, userID, teamID)
		if err != nil {
			return err
		}
		hashes = h
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("revoke team keys of user %s team %s: %w", userID, teamID, err)
	}
	return hashes, nil
}

// DeleteTeamMembershipAndRevokeKeys removes the team membership identified by
// id and soft-deletes the member's active user keys bound to that team in a
// single transaction, so the membership and the keys can never be out of step.
// It returns the key hashes of the revoked keys for cache eviction, or
// ErrNotFound when the membership does not exist (nothing is changed). With
// keepLastAdmin set it returns ErrLastTeamAdmin, changing nothing, when the
// membership is the only team_admin of its team; that check shares the
// transaction of the delete.
func (d *DB) DeleteTeamMembershipAndRevokeKeys(ctx context.Context, id, userID, teamID string, keepLastAdmin bool) ([]string, error) {
	p := d.dialect.Placeholder
	var hashes []string
	err := d.WithTx(ctx, func(q Querier) error {
		if guardErr := d.guardLastTeamAdmin(ctx, q, id, keepLastAdmin); guardErr != nil {
			return guardErr
		}
		result, err := q.ExecContext(ctx, "DELETE FROM team_memberships WHERE id = "+p(1), id)
		if err != nil {
			return fmt.Errorf("delete membership: %w", translateError(err))
		}
		n, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("delete membership rows affected: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		h, err := d.revokeTeamKeysOfUser(ctx, q, userID, teamID)
		if err != nil {
			return err
		}
		hashes = h
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("DeleteTeamMembershipAndRevokeKeys %s: %w", id, err)
	}
	return hashes, nil
}

// revokeTeamKeysOfUser soft-deletes the active user keys of userID bound to
// teamID using q, and returns their key hashes.
func (d *DB) revokeTeamKeysOfUser(ctx context.Context, q Querier, userID, teamID string) ([]string, error) {
	p := d.dialect.Placeholder
	selectQuery := "SELECT id, key_hash FROM api_keys WHERE user_id = " + p(1) +
		" AND team_id = " + p(2) + " AND key_type = 'user_key' AND deleted_at IS NULL"

	rows, err := q.QueryContext(ctx, selectQuery, userID, teamID)
	if err != nil {
		return nil, fmt.Errorf("select team keys: %w", translateError(err))
	}
	defer rows.Close()
	var ids, hashes []string
	for rows.Next() {
		var id, hash string
		if err := rows.Scan(&id, &hash); err != nil {
			return nil, fmt.Errorf("scan team key: %w", err)
		}
		ids = append(ids, id)
		hashes = append(hashes, hash)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate team keys: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close team keys: %w", err)
	}
	if len(ids) == 0 {
		return nil, nil
	}

	placeholders := make([]string, len(ids))
	idArgs := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = p(i + 1)
		idArgs[i] = id
	}
	update := "UPDATE api_keys SET deleted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP " +
		"WHERE deleted_at IS NULL AND id IN (" + strings.Join(placeholders, ", ") + ")"
	if _, err := q.ExecContext(ctx, update, idArgs...); err != nil {
		return nil, fmt.Errorf("revoke team keys: %w", translateError(err))
	}
	return hashes, nil
}

// DeleteAPIKey soft-deletes an active API key by setting deleted_at.
// It returns ErrNotFound if the key does not exist or is already deleted.
func (d *DB) DeleteAPIKey(ctx context.Context, id string) error {
	p := d.dialect.Placeholder
	query := "UPDATE api_keys SET deleted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP " +
		"WHERE id = " + p(1) + " AND deleted_at IS NULL"

	result, err := d.sql.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("delete api key %s: %w", id, translateError(err))
	}

	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete api key %s rows affected: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("delete api key %s: %w", id, ErrNotFound)
	}

	return nil
}

// RotateKeyTxResult holds both records produced by RotateKeyTx.
type RotateKeyTxResult struct {
	NewKey *APIKey
	OldKey *APIKey
}

// RotateKeyTx atomically inserts a new API key and updates the old key's expiry
// in a single transaction. newParams describes the replacement key; oldID is the
// ID of the key being rotated; oldExpiresAt is the grace-period deadline to write
// onto the old row. Both records are returned on success.
func (d *DB) RotateKeyTx(ctx context.Context, oldID string, oldExpiresAt string, newParams CreateAPIKeyParams) (*RotateKeyTxResult, error) {
	newID, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("rotate key tx: generate id: %w", err)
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

	updateQuery := "UPDATE api_keys SET expires_at = " + p(1) + ", updated_at = CURRENT_TIMESTAMP" +
		" WHERE id = " + p(2) + " AND deleted_at IS NULL"

	selectQuery := "SELECT " + apiKeySelectColumns +
		" FROM api_keys WHERE id = " + p(1)

	lineageQuery := "SELECT COALESCE(budget_key_id, id), daily_token_limit, monthly_token_limit, " +
		"daily_cost_limit, monthly_cost_limit FROM api_keys WHERE id = " + p(1) +
		" AND deleted_at IS NULL AND org_id = " + p(2)

	var result RotateKeyTxResult
	txErr := d.WithTx(ctx, func(q Querier) error {
		// Writing the old key's expiry first locks its row, so the limits
		// read below cannot be changed by a concurrent edit before this
		// transaction ends.
		updateResult, execErr := q.ExecContext(ctx, updateQuery, oldExpiresAt, oldID)
		if execErr != nil {
			return fmt.Errorf("update old key expiry: %w", translateError(execErr))
		}
		n, rowsErr := updateResult.RowsAffected()
		if rowsErr != nil {
			return fmt.Errorf("update old key rows affected: %w", rowsErr)
		}
		if n == 0 {
			return fmt.Errorf("update old key expiry: %w", ErrNotFound)
		}

		// The new key shares the budget of the root of the old key's lineage
		// and takes the budget limits the old key holds right now.
		var budgetKeyID string
		var dailyTok, monthlyTok int64
		var dailyCost, monthlyCost money.Micros
		if lineageErr := q.QueryRowContext(ctx, lineageQuery, oldID, newParams.OrgID).Scan(
			&budgetKeyID, &dailyTok, &monthlyTok, &dailyCost, &monthlyCost); lineageErr != nil {
			return fmt.Errorf("resolve budget lineage: %w", translateError(lineageErr))
		}

		_, execErr = q.ExecContext(ctx, insertQuery,
			newID.String(),
			newParams.KeyHash,
			newParams.KeyHint,
			newParams.KeyType,
			newParams.Name,
			newParams.OrgID,
			newParams.TeamID,
			newParams.UserID,
			newParams.ServiceAccountID,
			dailyTok,
			monthlyTok,
			newParams.RequestsPerMinute,
			newParams.RequestsPerDay,
			dailyCost,
			monthlyCost,
			newParams.ExpiresAt,
			newParams.CreatedBy,
			budgetKeyID,
			newParams.TokensPerMinute,
		)
		if execErr != nil {
			return fmt.Errorf("insert new key: %w", translateError(execErr))
		}

		if copyErr := copyKeyAccessRows(ctx, q, d.dialect, "key_model_access", "model_name", oldID, newID.String()); copyErr != nil {
			return copyErr
		}
		if copyErr := copyKeyAccessRows(ctx, q, d.dialect, "key_mcp_access", "server_id", oldID, newID.String()); copyErr != nil {
			return copyErr
		}

		newRow := q.QueryRowContext(ctx, selectQuery, newID.String())
		var scanErr error
		result.NewKey, scanErr = scanAPIKey(newRow)
		if scanErr != nil {
			return fmt.Errorf("scan new key: %w", scanErr)
		}

		oldRow := q.QueryRowContext(ctx, selectQuery, oldID)
		result.OldKey, scanErr = scanAPIKey(oldRow)
		if scanErr != nil {
			return fmt.Errorf("scan old key: %w", scanErr)
		}

		return nil
	})
	if txErr != nil {
		return nil, fmt.Errorf("rotate key tx: %w", txErr)
	}
	return &result, nil
}

// copyKeyAccessRows copies every row of a key-level access table (table is
// key_model_access or key_mcp_access, valueCol its allowlist column) from
// oldKeyID to newKeyID, minting a fresh UUIDv7 per row. table and valueCol are
// compile-time constants supplied by RotateKeyTx, never user input. It runs on
// the caller's transaction so a rotated key never exists without the old key's
// allowlist: a missing key-level allowlist means unrestricted.
func copyKeyAccessRows(ctx context.Context, q Querier, dialect Dialect, table, valueCol, oldKeyID, newKeyID string) error {
	p := dialect.Placeholder
	rows, err := q.QueryContext(ctx, "SELECT "+valueCol+" FROM "+table+" WHERE key_id = "+p(1), oldKeyID)
	if err != nil {
		return fmt.Errorf("select %s: %w", table, err)
	}
	defer rows.Close()

	var values []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return fmt.Errorf("scan %s: %w", table, err)
		}
		values = append(values, v)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate %s: %w", table, err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close %s rows: %w", table, err)
	}

	insert := "INSERT INTO " + table + " (id, key_id, " + valueCol + ") VALUES (" + p(1) + ", " + p(2) + ", " + p(3) + ")"
	for _, v := range values {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("copy %s: generate id: %w", table, err)
		}
		if _, err := q.ExecContext(ctx, insert, id.String(), newKeyID, v); err != nil {
			return fmt.Errorf("copy %s %q: %w", table, v, translateError(err))
		}
	}
	return nil
}

// GetUserOrgRole resolves the effective RBAC role for a user in an organization.
// It checks users.is_system_admin first (returns "system_admin" if true),
// then falls back to org_memberships.role. Returns ErrNotFound if the user
// has no membership in the org and is not a system admin.
func (d *DB) GetUserOrgRole(ctx context.Context, userID string, orgID string) (string, error) {
	p := d.dialect.Placeholder

	var isAdmin int
	err := d.sql.QueryRowContext(ctx,
		"SELECT is_system_admin FROM users WHERE id = "+p(1)+" AND deleted_at IS NULL",
		userID).Scan(&isAdmin)
	if err != nil {
		return "", fmt.Errorf("get user org role user %s: %w", userID, translateError(err))
	}
	if isAdmin == 1 {
		return "system_admin", nil
	}

	var role string
	err = d.sql.QueryRowContext(ctx,
		"SELECT role FROM org_memberships WHERE user_id = "+p(1)+" AND org_id = "+p(2),
		userID, orgID).Scan(&role)
	if err != nil {
		return "", fmt.Errorf("get user org role user %s org %s: %w", userID, orgID, translateError(err))
	}
	return role, nil
}

// GetOrgMembershipRole returns the role recorded in org_memberships for a user
// in an organization. Unlike GetUserOrgRole it does not consult
// users.is_system_admin, so it answers only whether a membership row exists.
// Returns ErrNotFound when the user has no membership in the org.
func (d *DB) GetOrgMembershipRole(ctx context.Context, userID string, orgID string) (string, error) {
	p := d.dialect.Placeholder
	var role string
	err := d.sql.QueryRowContext(ctx,
		"SELECT role FROM org_memberships WHERE user_id = "+p(1)+" AND org_id = "+p(2),
		userID, orgID).Scan(&role)
	if err != nil {
		return "", fmt.Errorf("get org membership role user %s org %s: %w", userID, orgID, translateError(err))
	}
	return role, nil
}

// CountOtherOrgMemberships returns the number of organizations other than
// orgID in which the user holds a membership. Memberships in soft-deleted
// organizations are ignored.
func (d *DB) CountOtherOrgMemberships(ctx context.Context, userID string, orgID string) (int, error) {
	p := d.dialect.Placeholder
	var n int
	err := d.sql.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM org_memberships om"+
			" JOIN organizations o ON o.id = om.org_id AND o.deleted_at IS NULL"+
			" WHERE om.user_id = "+p(1)+" AND om.org_id <> "+p(2),
		userID, orgID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count other org memberships user %s org %s: %w", userID, orgID, translateError(err))
	}
	return n, nil
}

// IsTeamMember reports whether a user is a member of the given team.
// It returns false (not an error) if the user has no membership row.
func (d *DB) IsTeamMember(ctx context.Context, userID string, teamID string) (bool, error) {
	p := d.dialect.Placeholder
	query := "SELECT COUNT(*) FROM team_memberships WHERE user_id = " +
		p(1) + " AND team_id = " + p(2)
	var count int
	if err := d.sql.QueryRowContext(ctx, query, userID, teamID).Scan(&count); err != nil {
		return false, fmt.Errorf("is team member: %w", err)
	}
	return count > 0, nil
}

// scanAPIKey scans a single API key row returned by QueryRowContext.
func scanAPIKey(row *sql.Row) (*APIKey, error) {
	var k APIKey
	err := row.Scan(
		&k.ID, &k.KeyHash, &k.KeyHint, &k.KeyType, &k.Name,
		&k.OrgID, &k.TeamID, &k.UserID, &k.ServiceAccountID,
		&k.DailyTokenLimit, &k.MonthlyTokenLimit,
		&k.RequestsPerMinute, &k.RequestsPerDay,
		&k.DailyCostLimit, &k.MonthlyCostLimit,
		&k.TokensPerMinute,
		&k.ExpiresAt, &k.LastUsedAt,
		&k.CreatedBy, &k.CreatedAt, &k.UpdatedAt, &k.DeletedAt, &k.BudgetKeyID,
	)
	if err != nil {
		return nil, err
	}
	return &k, nil
}

// apiKeyScopeConditions returns the WHERE conditions that decide which keys a
// list call sees. It is shared by ListAPIKeys and SummarizeAPIKeys so the list
// and its summary can never diverge.
func apiKeyScopeConditions(q *queryArgs, orgID, userID string, teamIDs []string, includeDeleted bool) []string {
	conditions := []string{
		"org_id = " + q.bind(orgID),
		// Session keys are internal (login tokens) - never expose them in the API list.
		"key_type != 'session_key'",
	}
	if !includeDeleted {
		conditions = append(conditions, "deleted_at IS NULL")
	}
	switch {
	case len(teamIDs) > 0 && userID != "":
		// Team scope: the team keys of the given teams plus the caller's own
		// keys. Another user's personal key is never in scope.
		conditions = append(conditions,
			"((key_type = 'team_key' AND team_id IN ("+q.bindAll(teamIDs)+")) OR user_id = "+q.bind(userID)+")")
	case len(teamIDs) > 0:
		// Team scope without a user identity (machine caller): team keys only.
		conditions = append(conditions,
			"team_id IN ("+q.bindAll(teamIDs)+")",
			"key_type = 'team_key'")
	case userID != "":
		conditions = append(conditions, "user_id = "+q.bind(userID))
	}
	return conditions
}

// APIKeysSummary holds aggregate figures over a whole key list scope.
type APIKeysSummary struct {
	// Total is the number of keys in scope.
	Total int
	// Active is the number of non-deleted keys without an expiry or whose expiry is in the future.
	Active int
	// ExpiringSoon is the number of active keys expiring within the next 7 days.
	ExpiringSoon int
}

// apiKeyExpiringSoonWindow is how far ahead a key counts as expiring soon.
const apiKeyExpiringSoonWindow = 7 * 24 * time.Hour

// SummarizeAPIKeys aggregates the keys that ListAPIKeys would return for the
// same arguments across all pages.
func (d *DB) SummarizeAPIKeys(ctx context.Context, orgID, userID string, teamIDs []string, includeDeleted bool) (*APIKeysSummary, error) {
	q := d.newQueryArgs()
	now := time.Now()
	nowTS := FormatTimestamp(now)

	query := "SELECT COUNT(*), " +
		"COALESCE(SUM(CASE WHEN deleted_at IS NULL AND (expires_at IS NULL OR expires_at > " + q.bind(nowTS) + ") THEN 1 ELSE 0 END), 0), " +
		"COALESCE(SUM(CASE WHEN deleted_at IS NULL AND expires_at IS NOT NULL AND expires_at > " + q.bind(nowTS) +
		" AND expires_at <= " + q.bind(FormatTimestamp(now.Add(apiKeyExpiringSoonWindow))) + " THEN 1 ELSE 0 END), 0)" +
		" FROM api_keys WHERE " + strings.Join(apiKeyScopeConditions(q, orgID, userID, teamIDs, includeDeleted), " AND ")

	var s APIKeysSummary
	if err := d.sql.QueryRowContext(ctx, query, q.args...).Scan(&s.Total, &s.Active, &s.ExpiringSoon); err != nil {
		return nil, fmt.Errorf("SummarizeAPIKeys: %w", err)
	}
	return &s, nil
}
