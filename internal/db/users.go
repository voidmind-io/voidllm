package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// userSelectColumns is the ordered column list used in all user SELECT queries.
// It must match the scan order in scanUser.
// password_hash and external_id are intentionally excluded — they are never
// returned to the API layer.
const userSelectColumns = "id, email, display_name, auth_provider, is_system_admin, " +
	"theme, created_at, updated_at, deleted_at"

// User represents a user record in the database.
// PasswordHash and ExternalID are not included; they are internal fields
// that must never appear in API responses.
type User struct {
	ID            string
	Email         string
	DisplayName   string
	AuthProvider  string
	IsSystemAdmin bool
	// Theme is the user's UI theme preference: dark, light or system. Nil
	// means the user has never chosen one.
	Theme     *string
	CreatedAt string
	UpdatedAt string
	DeletedAt *string
}

// CreateUserParams holds the input for creating a user.
// If AuthProvider is empty it defaults to "local".
// PasswordHash must already be a bcrypt digest when provided.
type CreateUserParams struct {
	Email         string
	DisplayName   string
	PasswordHash  *string
	AuthProvider  string
	ExternalID    *string
	IsSystemAdmin bool
}

// UpdateUserParams holds optional fields for updating a user.
// A nil pointer means the field is not changed.
// A password is not among them: see ApplyUserUpdate.
type UpdateUserParams struct {
	Email         *string
	DisplayName   *string
	IsSystemAdmin *bool
}

// PasswordChange is a new password for ApplyUserUpdate.
type PasswordChange struct {
	// Hash is the bcrypt digest of the new password.
	Hash string
	// KeepSessionKeyID names the one session of the user that stays. Empty
	// ends all of them.
	KeepSessionKeyID string
}

// CreateUser inserts a new user and returns the persisted record.
// It returns ErrConflict if the email is already taken.
// It returns ErrReservedValue if the email contains the reserved soft-delete
// tombstone marker (see tombstone.go).
// If params.AuthProvider is empty, "local" is used.
func (d *DB) CreateUser(ctx context.Context, params CreateUserParams) (*User, error) {
	if ContainsTombstoneMarker(params.Email) {
		return nil, fmt.Errorf("create user: %w", ErrReservedValue)
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("create user: generate id: %w", err)
	}

	authProvider := params.AuthProvider
	if authProvider == "" {
		authProvider = "local"
	}

	p := d.dialect.Placeholder
	insertQuery := "INSERT INTO users " +
		"(id, email, display_name, password_hash, auth_provider, external_id, is_system_admin, created_at, updated_at) " +
		"VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " +
		p(5) + ", " + p(6) + ", " + p(7) + ", " +
		"CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)"

	selectQuery := "SELECT " + userSelectColumns +
		" FROM users WHERE id = " + p(1) + " AND deleted_at IS NULL"

	isSystemAdminInt := 0
	if params.IsSystemAdmin {
		isSystemAdminInt = 1
	}

	var user *User
	err = d.WithTx(ctx, func(q Querier) error {
		_, execErr := q.ExecContext(ctx, insertQuery,
			id.String(),
			params.Email,
			params.DisplayName,
			params.PasswordHash,
			authProvider,
			params.ExternalID,
			isSystemAdminInt,
		)
		if execErr != nil {
			return translateError(execErr)
		}

		row := q.QueryRowContext(ctx, selectQuery, id.String())
		var scanErr error
		user, scanErr = scanUser(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("create user: %w", err)
	}
	return user, nil
}

// CreateUserWithMembership creates a user and an organization membership
// atomically within a single transaction. orgID must be non-empty; every user
// belongs to exactly one organization. role is the org membership role
// (e.g. "member", "team_admin", "org_admin").
//
// Returns ErrConflict if the email is already taken.
// Returns ErrNotFound if orgID names no organization that is not deleted.
// Returns ErrReservedValue if the email contains the reserved soft-delete
// tombstone marker (see tombstone.go).
func (d *DB) CreateUserWithMembership(ctx context.Context, userParams CreateUserParams, orgID, role string) (*User, error) {
	if ContainsTombstoneMarker(userParams.Email) {
		return nil, fmt.Errorf("create user with membership: %w", ErrReservedValue)
	}

	var user *User
	err := d.WithTx(ctx, func(q Querier) error {
		if err := d.lockLiveParent(ctx, q, "organizations", orgID); err != nil {
			return err
		}
		var err error
		user, err = d.insertUserWithMembership(ctx, q, userParams, orgID, role)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create user with membership: %w", err)
	}
	return user, nil
}

// insertUserWithMembership inserts a user and its membership in orgID using q.
// The caller has checked that the organization is not deleted.
func (d *DB) insertUserWithMembership(ctx context.Context, q Querier, userParams CreateUserParams, orgID, role string) (*User, error) {
	userID, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("generate user id: %w", err)
	}
	membershipID, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("generate membership id: %w", err)
	}

	authProvider := userParams.AuthProvider
	if authProvider == "" {
		authProvider = "local"
	}
	isSystemAdminInt := 0
	if userParams.IsSystemAdmin {
		isSystemAdminInt = 1
	}

	p := d.dialect.Placeholder
	insertUserQuery := "INSERT INTO users " +
		"(id, email, display_name, password_hash, auth_provider, external_id, is_system_admin, created_at, updated_at) " +
		"VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " +
		p(5) + ", " + p(6) + ", " + p(7) + ", " +
		"CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)"
	if _, err := q.ExecContext(ctx, insertUserQuery,
		userID.String(),
		userParams.Email,
		userParams.DisplayName,
		userParams.PasswordHash,
		authProvider,
		userParams.ExternalID,
		isSystemAdminInt,
	); err != nil {
		return nil, translateError(err)
	}

	insertMembershipQuery := "INSERT INTO org_memberships (id, org_id, user_id, role, created_at) " +
		"VALUES (" + p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", CURRENT_TIMESTAMP)"
	if _, err := q.ExecContext(ctx, insertMembershipQuery, membershipID.String(), orgID, userID.String(), role); err != nil {
		return nil, translateError(err)
	}

	selectUserQuery := "SELECT " + userSelectColumns +
		" FROM users WHERE id = " + p(1) + " AND deleted_at IS NULL"
	return scanUser(q.QueryRowContext(ctx, selectUserQuery, userID.String()))
}

// GetUser retrieves an active user by their ID.
// It returns ErrNotFound if the user does not exist or has been soft-deleted.
func (d *DB) GetUser(ctx context.Context, id string) (*User, error) {
	query := "SELECT " + userSelectColumns +
		" FROM users WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, id)
	user, err := scanUser(row)
	if err != nil {
		return nil, fmt.Errorf("GetUser %s: %w", id, translateError(err))
	}
	return user, nil
}

// GetUserByExternalID retrieves an active user by their identity provider and
// external subject identifier. provider is the auth_provider value (e.g. "oidc")
// and externalID is the subject claim from the ID token.
// It returns ErrNotFound if no matching active user exists.
func (d *DB) GetUserByExternalID(ctx context.Context, provider, externalID string) (*User, error) {
	query := "SELECT " + userSelectColumns +
		" FROM users WHERE auth_provider = " + d.dialect.Placeholder(1) +
		" AND external_id = " + d.dialect.Placeholder(2) +
		" AND deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, provider, externalID)
	user, err := scanUser(row)
	if err != nil {
		return nil, fmt.Errorf("GetUserByExternalID: %w", translateError(err))
	}
	return user, nil
}

// GetUserByEmail retrieves an active user by their email address.
// It returns ErrNotFound if no active user with that email exists.
func (d *DB) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	query := "SELECT " + userSelectColumns +
		" FROM users WHERE email = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, email)
	user, err := scanUser(row)
	if err != nil {
		return nil, fmt.Errorf("GetUserByEmail: %w", translateError(err))
	}
	return user, nil
}

// ListUsers returns a page of users ordered by ID ascending.
// cursor is an exclusive lower bound on ID for keyset pagination; pass "" to start from the beginning.
// limit controls the maximum number of records returned.
// includeDeleted controls whether soft-deleted users are included.
func (d *DB) ListUsers(ctx context.Context, cursor string, limit int, includeDeleted bool) ([]User, error) {
	q := d.newQueryArgs()
	conditions := userScopeConditions(includeDeleted)
	if cursor != "" {
		conditions = append(conditions, "id > "+q.bind(cursor))
	}

	query := "SELECT " + userSelectColumns + " FROM users"
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY id ASC LIMIT " + q.bind(limit)

	rows, err := d.sql.QueryContext(ctx, query, q.args...)
	if err != nil {
		return nil, fmt.Errorf("ListUsers query: %w", err)
	}
	defer rows.Close()

	var users []User
	for rows.Next() {
		var u User
		var isSystemAdminInt int
		if err := rows.Scan(
			&u.ID, &u.Email, &u.DisplayName, &u.AuthProvider,
			&isSystemAdminInt,
			&u.Theme,
			&u.CreatedAt, &u.UpdatedAt, &u.DeletedAt,
		); err != nil {
			return nil, fmt.Errorf("ListUsers scan: %w", err)
		}
		u.IsSystemAdmin = isSystemAdminInt != 0
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListUsers rows: %w", err)
	}

	return users, nil
}

// UpdateUser applies a partial update to an active user.
// Only non-nil fields in params are written. If all fields are nil the record
// is returned unchanged without issuing an UPDATE.
// It returns ErrNotFound if the user does not exist or has been soft-deleted,
// ErrConflict if the new email collides with an existing one, and
// ErrReservedValue if the new email contains the reserved soft-delete
// tombstone marker (see tombstone.go). It returns ErrLastSystemAdmin, changing
// nothing, when the update would demote the last system admin.
// It returns ErrNoOrganization when the update would make a user without a
// live organization system admin.
func (d *DB) UpdateUser(ctx context.Context, id string, params UpdateUserParams) (*User, error) {
	update, err := d.ApplyUserUpdate(ctx, id, params, nil)
	return update.User, err
}

// UpdateUserTheme sets the UI theme preference of an active user. Nil clears
// the preference. It returns ErrNotFound if the user does not exist or has
// been soft-deleted, and an error from the database CHECK constraint for a
// value other than dark, light or system.
func (d *DB) UpdateUserTheme(ctx context.Context, id string, theme *string) error {
	p := d.dialect.Placeholder
	query := "UPDATE users SET theme = " + p(1) + ", updated_at = CURRENT_TIMESTAMP " +
		"WHERE id = " + p(2) + " AND deleted_at IS NULL"

	result, err := d.sql.ExecContext(ctx, query, theme, id)
	if err != nil {
		return fmt.Errorf("UpdateUserTheme %s: %w", id, translateError(err))
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("UpdateUserTheme %s rows affected: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("UpdateUserTheme %s: %w", id, ErrNotFound)
	}
	return nil
}

// UserUpdate is the outcome of ApplyUserUpdate.
type UserUpdate struct {
	// User is the user as stored after the update.
	User *User
	// SystemAdminChanged reports whether the system admin flag has another value
	// than before.
	SystemAdminChanged bool
	// RevokedSessions holds the key hashes of the sessions a new password
	// ended, for cache eviction.
	RevokedSessions []string
}

// ApplyUserUpdate applies params like UpdateUser. With a password it also sets
// it and ends the sessions of the user except the one password names, in the
// same transaction: nothing is written when any part fails.
func (d *DB) ApplyUserUpdate(ctx context.Context, id string, params UpdateUserParams, password *PasswordChange) (UserUpdate, error) {
	if params.Email != nil && ContainsTombstoneMarker(*params.Email) {
		return UserUpdate{}, fmt.Errorf("UpdateUser %s: %w", id, ErrReservedValue)
	}

	p := d.dialect.Placeholder
	argN := 1
	var setClauses []string
	var args []any

	if params.Email != nil {
		setClauses = append(setClauses, "email = "+p(argN))
		args = append(args, *params.Email)
		argN++
	}
	if params.DisplayName != nil {
		setClauses = append(setClauses, "display_name = "+p(argN))
		args = append(args, *params.DisplayName)
		argN++
	}
	if password != nil {
		setClauses = append(setClauses, "password_hash = "+p(argN))
		args = append(args, password.Hash)
		argN++
	}
	if params.IsSystemAdmin != nil {
		isAdminInt := 0
		if *params.IsSystemAdmin {
			isAdminInt = 1
		}
		setClauses = append(setClauses, "is_system_admin = "+p(argN))
		args = append(args, isAdminInt)
		argN++
	}

	if len(setClauses) == 0 {
		user, err := d.GetUser(ctx, id)
		return UserUpdate{User: user}, err
	}

	setClauses = append(setClauses, "updated_at = CURRENT_TIMESTAMP")

	updateQuery := "UPDATE users SET " + strings.Join(setClauses, ", ") +
		" WHERE id = " + p(argN) + " AND deleted_at IS NULL"
	args = append(args, id)

	selectQuery := "SELECT " + userSelectColumns +
		" FROM users WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var update UserUpdate
	err := d.retryAdminChange(ctx, func(q Querier) error {
		update = UserUpdate{}
		if params.IsSystemAdmin != nil {
			guard := d.guardLastSystemAdmin
			if *params.IsSystemAdmin {
				guard = d.guardPromotion
			}
			if err := guard(ctx, q, id); err != nil {
				return err
			}
			// The guard holds the user row, so this is the value the update
			// replaces.
			var before int
			if err := q.QueryRowContext(ctx,
				"SELECT is_system_admin FROM users WHERE id = "+p(1)+" AND deleted_at IS NULL", id).Scan(&before); err != nil {
				return translateError(err)
			}
			update.SystemAdminChanged = (before == 1) != *params.IsSystemAdmin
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

		if password != nil {
			var err error
			update.RevokedSessions, err = d.deleteSessionKeys(ctx, q, "user_id = "+p(1)+" AND key_type = "+p(2)+" AND id != "+p(3),
				id, "session_key", password.KeepSessionKeyID)
			if err != nil {
				return err
			}
		}

		row := q.QueryRowContext(ctx, selectQuery, id)
		var scanErr error
		update.User, scanErr = scanUser(row)
		return scanErr
	})
	if err != nil {
		return UserUpdate{}, fmt.Errorf("UpdateUser %s: %w", id, err)
	}
	return update, nil
}

// DeleteUser soft-deletes an active user by setting deleted_at. The email
// column is mangled with a tombstone suffix so its value is freed for reuse
// immediately; see StripTombstone and #172.
// It returns ErrNotFound if the user does not exist or is already deleted.
// It returns ErrConflict when a legacy row occupies the tombstone value; rename that row to resolve.
// It returns ErrLastSystemAdmin when the user is the last system admin.
func (d *DB) DeleteUser(ctx context.Context, id string) error {
	return d.retryAdminChange(ctx, func(q Querier) error {
		_, err := d.deleteUser(ctx, q, id)
		return err
	})
}

// deleteUser soft-deletes the user row using q and applies the tombstone
// rules documented on DeleteUser. It returns the user's personal MCP servers,
// which are deleted with the user, as they were before.
func (d *DB) deleteUser(ctx context.Context, q Querier, id string) ([]MCPServer, error) {
	p := d.dialect.Placeholder
	if err := d.guardLastSystemAdmin(ctx, q, id); err != nil {
		return nil, fmt.Errorf("DeleteUser %s: %w", id, err)
	}
	// On PostgreSQL the UPDATE below takes the user row lock first, which
	// waits for any in-flight personal MCP server create (it holds the row
	// FOR SHARE) and makes later creates fail, so the sweep that follows sees
	// every personal server this user will ever have.
	query := "UPDATE users SET email = email || ':deleted:' || id, " +
		"deleted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP " +
		"WHERE id = " + p(1) + " AND deleted_at IS NULL"

	result, err := q.ExecContext(ctx, query, id)
	if err != nil {
		translated := translateError(err)
		if errors.Is(translated, ErrConflict) {
			return nil, fmt.Errorf("DeleteUser %s: legacy row occupies tombstone value: %w", id, ErrConflict)
		}
		return nil, fmt.Errorf("DeleteUser %s: %w", id, translated)
	}

	n, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("DeleteUser %s rows affected: %w", id, err)
	}
	if n == 0 {
		return nil, fmt.Errorf("DeleteUser %s: %w", id, ErrNotFound)
	}

	// The user's personal MCP servers go with the user, in the same statement
	// scope as the soft delete.
	servers, err := d.deletePersonalMCPServers(ctx, q, id, "")
	if err != nil {
		return nil, fmt.Errorf("DeleteUser %s: %w", id, err)
	}

	return servers, nil
}

// DeleteUserAndCleanup soft-deletes the user (see DeleteUser), removes all of
// the user's org and team memberships, soft-deletes the user's user keys and
// hard-deletes their session keys, all in one transaction. Service-account
// keys and team keys created by the user are not touched. It returns the key
// hashes of every deleted key so the caller can evict them from caches, the
// deleted personal MCP servers as they were before, and the same errors as
// DeleteUser.
func (d *DB) DeleteUserAndCleanup(ctx context.Context, id string) ([]string, []MCPServer, error) {
	p := d.dialect.Placeholder
	var hashes []string
	var servers []MCPServer
	err := d.retryAdminChange(ctx, func(q Querier) error {
		hashes = nil
		var err error
		servers, err = d.deleteUser(ctx, q, id)
		if err != nil {
			return err
		}
		for _, table := range []string{"org_memberships", "team_memberships"} {
			if _, err := q.ExecContext(ctx, "DELETE FROM "+table+" WHERE user_id = "+p(1), id); err != nil {
				return fmt.Errorf("delete %s: %w", table, translateError(err))
			}
		}

		rows, err := q.QueryContext(ctx,
			"SELECT id, key_hash FROM api_keys WHERE user_id = "+p(1)+
				" AND key_type = 'user_key' AND deleted_at IS NULL", id)
		if err != nil {
			return fmt.Errorf("select user keys: %w", translateError(err))
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var keyID, hash string
			if err := rows.Scan(&keyID, &hash); err != nil {
				return fmt.Errorf("scan user key: %w", err)
			}
			ids = append(ids, keyID)
			hashes = append(hashes, hash)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate user keys: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close user keys: %w", err)
		}

		if len(ids) > 0 {
			placeholders := make([]string, len(ids))
			idArgs := make([]any, len(ids))
			for i, keyID := range ids {
				placeholders[i] = p(i + 1)
				idArgs[i] = keyID
			}
			update := "UPDATE api_keys SET deleted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP " +
				"WHERE deleted_at IS NULL AND id IN (" + strings.Join(placeholders, ", ") + ")"
			if _, err := q.ExecContext(ctx, update, idArgs...); err != nil {
				return fmt.Errorf("revoke user keys: %w", translateError(err))
			}
		}

		sessionHashes, err := d.deleteSessionKeys(ctx, q, "user_id = "+p(1)+" AND key_type = "+p(2), id, "session_key")
		if err != nil {
			return err
		}
		hashes = append(hashes, sessionHashes...)
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("DeleteUserAndCleanup %s: %w", id, err)
	}
	return hashes, servers, nil
}

// GetUserPasswordHash retrieves the user ID and bcrypt password hash for login
// verification. Returns ErrNotFound if the user does not exist or is deleted.
// Returns ErrNoPassword if password_hash is NULL or the account does not use
// the local auth provider, so a hash left on an SSO account never authenticates.
func (d *DB) GetUserPasswordHash(ctx context.Context, email string) (string, string, error) {
	query := "SELECT id, password_hash, auth_provider FROM users WHERE email = " +
		d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	var id, authProvider string
	var passwordHash *string
	err := d.sql.QueryRowContext(ctx, query, email).Scan(&id, &passwordHash, &authProvider)
	if err != nil {
		return "", "", fmt.Errorf("GetUserPasswordHash: %w", translateError(err))
	}
	if passwordHash == nil || authProvider != "local" {
		return "", "", ErrNoPassword
	}
	return id, *passwordHash, nil
}

// GetUserPasswordHashByID retrieves the auth_provider and bcrypt password hash
// for a user identified by their ID. It is used by the self-service password
// change endpoint to verify the current password before accepting a new one.
// Returns ErrNotFound if the user does not exist or is deleted.
// Returns ErrNoPassword if password_hash is NULL, indicating an SSO-only account.
func (d *DB) GetUserPasswordHashByID(ctx context.Context, userID string) (authProvider string, hash string, err error) {
	query := "SELECT auth_provider, password_hash FROM users WHERE id = " +
		d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	var passwordHash *string
	scanErr := d.sql.QueryRowContext(ctx, query, userID).Scan(&authProvider, &passwordHash)
	if scanErr != nil {
		return "", "", fmt.Errorf("GetUserPasswordHashByID: %w", translateError(scanErr))
	}
	if passwordHash == nil {
		return authProvider, "", ErrNoPassword
	}
	return authProvider, *passwordHash, nil
}

// ResolveUserRole determines the effective RBAC role and organization for a user.
// If the user is a system admin, it returns RoleSystemAdmin with the first org (if any).
// Otherwise, it returns the role from the user's first org membership.
// Memberships in deleted organizations do not count: a session there could not
// be used.
// Returns ErrNotFound if the user has no org membership and is not a system admin.
func (d *DB) ResolveUserRole(ctx context.Context, userID string) (role string, orgID string, err error) {
	p := d.dialect.Placeholder

	var isAdmin int
	err = d.sql.QueryRowContext(ctx,
		"SELECT is_system_admin FROM users WHERE id = "+p(1)+" AND deleted_at IS NULL",
		userID,
	).Scan(&isAdmin)
	if err != nil {
		return "", "", fmt.Errorf("ResolveUserRole get admin flag: %w", translateError(err))
	}

	if isAdmin == 1 {
		// Best-effort: pick the first org this admin belongs to, but do not
		// fail if they have none (system admins are not required to be members).
		var firstOrg string
		scanErr := d.sql.QueryRowContext(ctx,
			"SELECT m.org_id FROM org_memberships m "+
				"JOIN organizations o ON o.id = m.org_id AND o.deleted_at IS NULL "+
				"WHERE m.user_id = "+p(1)+" LIMIT 1",
			userID,
		).Scan(&firstOrg)
		if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
			return "", "", fmt.Errorf("ResolveUserRole get admin org: %w", scanErr)
		}
		return "system_admin", firstOrg, nil
	}

	var memberOrgID, memberRole string
	scanErr := d.sql.QueryRowContext(ctx,
		"SELECT m.org_id, m.role FROM org_memberships m "+
			"JOIN organizations o ON o.id = m.org_id AND o.deleted_at IS NULL "+
			"WHERE m.user_id = "+p(1)+" LIMIT 1",
		userID,
	).Scan(&memberOrgID, &memberRole)
	if scanErr != nil {
		return "", "", fmt.Errorf("ResolveUserRole get membership: %w", translateError(scanErr))
	}
	return memberRole, memberOrgID, nil
}

// scanUser scans a single user row returned by QueryRowContext.
// It handles the is_system_admin INTEGER→bool conversion for SQLite compatibility.
func scanUser(row *sql.Row) (*User, error) {
	var u User
	var isSystemAdminInt int
	err := row.Scan(
		&u.ID, &u.Email, &u.DisplayName, &u.AuthProvider,
		&isSystemAdminInt,
		&u.Theme,
		&u.CreatedAt, &u.UpdatedAt, &u.DeletedAt,
	)
	if err != nil {
		return nil, err
	}
	u.IsSystemAdmin = isSystemAdminInt != 0
	return &u, nil
}

// userScopeConditions returns the WHERE conditions that decide which users a
// list call sees. It is shared by ListUsers and SummarizeUsers so the list and
// its summary can never diverge.
func userScopeConditions(includeDeleted bool) []string {
	var conditions []string
	if !includeDeleted {
		conditions = append(conditions, "deleted_at IS NULL")
	}
	return conditions
}

// UsersSummary holds aggregate figures over a whole user list scope.
type UsersSummary struct {
	// Total is the number of users in scope.
	Total int
	// SystemAdmins is the number of system admins who can sign in: not deleted
	// and member of an organization that is not deleted.
	SystemAdmins int
	// SSO is the number of users authenticated through OIDC.
	SSO int
}

// SummarizeUsers aggregates the users that ListUsers would return for the same
// includeDeleted value across all pages.
func (d *DB) SummarizeUsers(ctx context.Context, includeDeleted bool) (*UsersSummary, error) {
	query := "SELECT COUNT(*), " +
		"COALESCE(SUM(CASE WHEN " + usableSystemAdmin + " THEN 1 ELSE 0 END), 0), " +
		"COALESCE(SUM(CASE WHEN auth_provider = 'oidc' THEN 1 ELSE 0 END), 0) FROM users"
	if conditions := userScopeConditions(includeDeleted); len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}

	var s UsersSummary
	if err := d.sql.QueryRowContext(ctx, query).Scan(&s.Total, &s.SystemAdmins, &s.SSO); err != nil {
		return nil, fmt.Errorf("SummarizeUsers: %w", err)
	}
	return &s, nil
}
