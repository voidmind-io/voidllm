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
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("lock system admins: %w", translateError(err))
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan system admin: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate system admins: %w", err)
	}
	return ids, nil
}

// guardLastSystemAdmin returns ErrLastSystemAdmin when userID is the only
// system admin that is not deleted. It runs in the transaction that demotes or
// deletes the user, before the change.
func (d *DB) guardLastSystemAdmin(ctx context.Context, q Querier, userID string) error {
	ids, err := d.lockSystemAdmins(ctx, q)
	if err != nil {
		return err
	}
	if len(ids) == 1 && slices.Contains(ids, userID) {
		return ErrLastSystemAdmin
	}
	return nil
}

// guardSystemAdminOrgs returns ErrSoleOrgOfSystemAdmin when a system admin
// belongs to orgID and to no other organization that is not deleted. It runs in
// the transaction that deletes the organization, which holds the lock on its
// row already.
func (d *DB) guardSystemAdminOrgs(ctx context.Context, q Querier, orgID string) error {
	// Two deletions of the two organizations of one admin take turns here.
	if _, err := d.lockSystemAdmins(ctx, q); err != nil {
		return err
	}
	p := d.dialect.Placeholder
	query := "SELECT 1 FROM users u JOIN org_memberships m ON m.user_id = u.id " +
		"WHERE m.org_id = " + p(1) + " AND u.is_system_admin = 1 AND u.deleted_at IS NULL " +
		"AND NOT EXISTS (SELECT 1 FROM org_memberships other " +
		"JOIN organizations o ON o.id = other.org_id AND o.deleted_at IS NULL " +
		"WHERE other.user_id = u.id AND other.org_id <> " + p(2) + ") LIMIT 1"
	var one int
	err := q.QueryRowContext(ctx, query, orgID, orgID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check organizations of system admins: %w", translateError(err))
	}
	return ErrSoleOrgOfSystemAdmin
}
