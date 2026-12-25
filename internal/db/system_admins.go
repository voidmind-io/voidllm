package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// lockSystemAdmins returns the ids of the system admins that are not deleted.
// On PostgreSQL their user rows are locked FOR UPDATE, in id order, until the
// transaction ends: of two transactions that would each take away one of the
// last two, the second waits and then sees what the first committed. SQLite
// runs one transaction at a time. See the lock order in mcp_user_oauth.go.
func (d *DB) lockSystemAdmins(ctx context.Context, q Querier) ([]string, error) {
	query := "SELECT id FROM users WHERE is_system_admin = 1 AND deleted_at IS NULL ORDER BY id"
	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		query += " FOR UPDATE"
	}
	ids, err := queryIDs(ctx, q, query)
	if err != nil {
		return nil, fmt.Errorf("lock system admins: %w", err)
	}
	return ids, nil
}

// lockIfSystemAdmin reports whether userID is a system admin that is not
// deleted, and locks accordingly until the transaction ends: the rows of all
// system admins if it is one, otherwise the row of the user alone, with
// rowLock on PostgreSQL, so that the user cannot be promoted meanwhile. It
// returns ErrSystemAdminsChanged when the flag changed while it took the locks;
// the caller runs its transaction again, see retryAdminChange.
func (d *DB) lockIfSystemAdmin(ctx context.Context, q Querier, userID, rowLock string) (bool, error) {
	query := "SELECT is_system_admin FROM users WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"
	flag := func(query string) (bool, error) {
		var isAdmin int
		err := q.QueryRowContext(ctx, query, userID).Scan(&isAdmin)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read system admin flag: %w", translateError(err))
		}
		return isAdmin == 1, nil
	}

	isAdmin, err := flag(query)
	if err != nil {
		return false, err
	}
	if isAdmin {
		ids, err := d.lockSystemAdmins(ctx, q)
		if err != nil {
			return false, err
		}
		if !slices.Contains(ids, userID) {
			return false, ErrSystemAdminsChanged
		}
		return true, nil
	}

	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		query += " " + rowLock
	}
	isAdmin, err = flag(query)
	if err != nil {
		return false, err
	}
	if isAdmin {
		return false, ErrSystemAdminsChanged
	}
	return false, nil
}

// adminChangeAttempts bounds how often retryAdminChange runs a change.
const adminChangeAttempts = 3

// retryAdminChange runs fn in a transaction, and again when lockIfSystemAdmin
// found a promotion or demotion happening at the same moment.
func (d *DB) retryAdminChange(ctx context.Context, fn func(q Querier) error) error {
	var err error
	for range adminChangeAttempts {
		err = d.WithTx(ctx, fn)
		if !errors.Is(err, ErrSystemAdminsChanged) {
			break
		}
	}
	return err
}

// usableSystemAdmin is the condition on a row of users for a system admin who
// can sign in: not deleted and member of an organization that is not deleted.
// The guards and the user summary count by it.
const usableSystemAdmin = "users.is_system_admin = 1 AND users.deleted_at IS NULL AND EXISTS (" +
	"SELECT 1 FROM org_memberships m JOIN organizations o ON o.id = m.org_id AND o.deleted_at IS NULL " +
	"WHERE m.user_id = users.id)"

// guardLastSystemAdmin returns ErrLastSystemAdmin when userID is the only
// system admin who can sign in. It runs in the transaction that demotes or
// deletes the user, before the change.
func (d *DB) guardLastSystemAdmin(ctx context.Context, q Querier, userID string) error {
	isAdmin, err := d.lockIfSystemAdmin(ctx, q, userID, "FOR UPDATE")
	if err != nil || !isAdmin {
		return err
	}
	ids, err := queryIDs(ctx, q, "SELECT id FROM users WHERE "+usableSystemAdmin)
	if err != nil {
		return fmt.Errorf("list system admins: %w", err)
	}
	if len(ids) == 1 && ids[0] == userID {
		return ErrLastSystemAdmin
	}
	return nil
}

// guardPromotion returns ErrNoOrganization when userID is not a system admin
// yet and belongs to no organization that is not deleted: such an admin could
// not sign in. It locks the organizations of the user FOR SHARE, in id order,
// and then the user row, so that neither a deletion of one of them nor a change
// of the user runs alongside the promotion. It returns ErrSystemAdminsChanged
// when the user joined another organization in between and none of the locked
// ones is left.
func (d *DB) guardPromotion(ctx context.Context, q Querier, userID string) error {
	p := d.dialect.Placeholder
	orgsQuery := "SELECT o.id FROM org_memberships m JOIN organizations o ON o.id = m.org_id AND o.deleted_at IS NULL " +
		"WHERE m.user_id = " + p(1) + " ORDER BY o.id"
	orgIDs, err := queryIDs(ctx, q, orgsQuery, userID)
	if err != nil {
		return fmt.Errorf("list organizations of user: %w", err)
	}
	var locked []string
	for _, orgID := range orgIDs {
		err := d.lockLiveParent(ctx, q, "organizations", orgID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		locked = append(locked, orgID)
	}

	query := "SELECT is_system_admin FROM users WHERE id = " + p(1) + " AND deleted_at IS NULL"
	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		query += " FOR UPDATE"
	}
	var isAdmin int
	if err := q.QueryRowContext(ctx, query, userID).Scan(&isAdmin); err != nil {
		return translateError(err)
	}
	if isAdmin == 1 {
		return nil
	}

	current, err := queryIDs(ctx, q, orgsQuery, userID)
	if err != nil {
		return fmt.Errorf("check organizations of user: %w", err)
	}
	if len(current) == 0 {
		return ErrNoOrganization
	}
	if !slices.ContainsFunc(current, func(id string) bool { return slices.Contains(locked, id) }) {
		return ErrSystemAdminsChanged
	}
	return nil
}

// queryIDs returns the single text column of query, run on q.
func queryIDs(ctx context.Context, q Querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, translateError(err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ids: %w", err)
	}
	return ids, nil
}

// guardSystemAdminOrgs returns ErrSoleOrgOfSystemAdmin when a system admin
// belongs to orgID and to no other organization that is not deleted. A non-empty
// userID limits the check to that user. It runs in the transaction that deletes
// the organization, which holds the lock on its row already, or a membership;
// the caller holds the locks of the system admins.
func (d *DB) guardSystemAdminOrgs(ctx context.Context, q Querier, orgID, userID string) error {
	args := d.newQueryArgs()
	query := "SELECT 1 FROM users u JOIN org_memberships m ON m.user_id = u.id " +
		"JOIN organizations own ON own.id = m.org_id " +
		"WHERE m.org_id = " + args.bind(orgID) + " AND u.is_system_admin = 1 AND u.deleted_at IS NULL " +
		"AND NOT EXISTS (SELECT 1 FROM org_memberships other " +
		"JOIN organizations o ON o.id = other.org_id AND o.deleted_at IS NULL " +
		"WHERE other.user_id = u.id AND other.org_id <> " + args.bind(orgID) + ")"
	if userID != "" {
		// Removing a membership in a deleted organization takes nothing away.
		query += " AND u.id = " + args.bind(userID) + " AND own.deleted_at IS NULL"
	}
	var one int
	err := q.QueryRowContext(ctx, query+" LIMIT 1", args.args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check organizations of system admins: %w", translateError(err))
	}
	return ErrSoleOrgOfSystemAdmin
}
