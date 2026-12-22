package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// teamMembershipSelectColumns is the ordered column list used in all team_memberships
// SELECT queries. It must match the scan order in scanTeamMembership.
const teamMembershipSelectColumns = "id, team_id, user_id, role, created_at"

// TeamMembership represents a single team_memberships record in the database.
type TeamMembership struct {
	ID        string
	TeamID    string
	UserID    string
	Role      string
	CreatedAt string
}

// CreateTeamMembershipParams holds the input for creating a team membership.
type CreateTeamMembershipParams struct {
	TeamID string
	UserID string
	Role   string
}

// UpdateTeamMembershipParams holds optional fields for updating a team membership.
// A nil pointer means the field is not changed.
type UpdateTeamMembershipParams struct {
	Role *string
	// KeepLastAdmin makes the update fail with ErrLastTeamAdmin when it would
	// demote the only team_admin of the team. The check runs in the same
	// transaction as the write, under a lock on the team.
	KeepLastAdmin bool
}

// CreateTeamMembership inserts a new team membership and returns the persisted record.
// It returns ErrConflict if the (team_id, user_id) pair already exists.
func (d *DB) CreateTeamMembership(ctx context.Context, params CreateTeamMembershipParams) (*TeamMembership, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("create team membership: generate id: %w", err)
	}

	p := d.dialect.Placeholder
	insertQuery := "INSERT INTO team_memberships (id, team_id, user_id, role, created_at) " +
		"VALUES (" + p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", CURRENT_TIMESTAMP)"

	selectQuery := "SELECT " + teamMembershipSelectColumns +
		" FROM team_memberships WHERE id = " + p(1)

	var m *TeamMembership
	err = d.WithTx(ctx, func(q Querier) error {
		_, execErr := q.ExecContext(ctx, insertQuery,
			id.String(),
			params.TeamID,
			params.UserID,
			params.Role,
		)
		if execErr != nil {
			return translateError(execErr)
		}

		row := q.QueryRowContext(ctx, selectQuery, id.String())
		var scanErr error
		m, scanErr = scanTeamMembership(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("create team membership: %w", err)
	}
	return m, nil
}

// GetTeamMembership retrieves a team membership by its ID.
// It returns ErrNotFound if the record does not exist.
func (d *DB) GetTeamMembership(ctx context.Context, id string) (*TeamMembership, error) {
	query := "SELECT " + teamMembershipSelectColumns +
		" FROM team_memberships WHERE id = " + d.dialect.Placeholder(1)

	row := d.sql.QueryRowContext(ctx, query, id)
	m, err := scanTeamMembership(row)
	if err != nil {
		return nil, fmt.Errorf("GetTeamMembership %s: %w", id, translateError(err))
	}
	return m, nil
}

// ListTeamMemberships returns a page of memberships for the given team, ordered by ID
// ascending. cursor is an exclusive lower bound on ID for keyset pagination; pass ""
// to start from the beginning. limit controls the maximum number of records returned.
func (d *DB) ListTeamMemberships(ctx context.Context, teamID string, cursor string, limit int) ([]TeamMembership, error) {
	p := d.dialect.Placeholder
	argN := 1
	var conditions []string
	var args []any

	conditions = append(conditions, "team_id = "+p(argN))
	args = append(args, teamID)
	argN++

	if cursor != "" {
		conditions = append(conditions, "id > "+p(argN))
		args = append(args, cursor)
		argN++
	}

	query := "SELECT " + teamMembershipSelectColumns + " FROM team_memberships" +
		" WHERE " + strings.Join(conditions, " AND ") +
		" ORDER BY id ASC LIMIT " + p(argN)
	args = append(args, limit)

	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("ListTeamMemberships query: %w", err)
	}
	defer rows.Close()

	var memberships []TeamMembership
	for rows.Next() {
		var m TeamMembership
		if err := rows.Scan(&m.ID, &m.TeamID, &m.UserID, &m.Role, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("ListTeamMemberships scan: %w", err)
		}
		memberships = append(memberships, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListTeamMemberships rows: %w", err)
	}

	return memberships, nil
}

// UpdateTeamMembership applies a partial update to a team membership.
// Only non-nil fields in params are written. If all fields are nil the record
// is returned unchanged without issuing an UPDATE.
// It returns ErrNotFound if the record does not exist.
func (d *DB) UpdateTeamMembership(ctx context.Context, id string, params UpdateTeamMembershipParams) (*TeamMembership, error) {
	if params.Role == nil {
		return d.GetTeamMembership(ctx, id)
	}

	p := d.dialect.Placeholder
	argN := 1
	var setClauses []string
	var args []any

	setClauses = append(setClauses, "role = "+p(argN))
	args = append(args, *params.Role)
	argN++

	updateQuery := "UPDATE team_memberships SET " + strings.Join(setClauses, ", ") +
		" WHERE id = " + p(argN)
	args = append(args, id)

	selectQuery := "SELECT " + teamMembershipSelectColumns +
		" FROM team_memberships WHERE id = " + p(1)

	var m *TeamMembership
	err := d.WithTx(ctx, func(q Querier) error {
		if *params.Role != "team_admin" {
			if guardErr := d.guardLastTeamAdmin(ctx, q, id, params.KeepLastAdmin); guardErr != nil {
				return guardErr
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
		m, scanErr = scanTeamMembership(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("UpdateTeamMembership %s: %w", id, err)
	}
	return m, nil
}

// DeleteTeamMembership permanently removes a team membership by its ID.
// It returns ErrNotFound if no matching record exists.
func (d *DB) DeleteTeamMembership(ctx context.Context, id string) error {
	p := d.dialect.Placeholder
	query := "DELETE FROM team_memberships WHERE id = " + p(1)

	result, err := d.sql.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("DeleteTeamMembership %s: %w", id, translateError(err))
	}

	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("DeleteTeamMembership %s rows affected: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("DeleteTeamMembership %s: %w", id, ErrNotFound)
	}

	return nil
}

// scanTeamMembership scans a single team_memberships row returned by QueryRowContext.
func scanTeamMembership(row *sql.Row) (*TeamMembership, error) {
	var m TeamMembership
	err := row.Scan(&m.ID, &m.TeamID, &m.UserID, &m.Role, &m.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// GetTeamMemberRole returns the role of a user in a team. It returns
// ErrNotFound when the user holds no membership in the team.
func (d *DB) GetTeamMemberRole(ctx context.Context, userID, teamID string) (string, error) {
	p := d.dialect.Placeholder
	var role string
	err := d.sql.QueryRowContext(ctx,
		"SELECT role FROM team_memberships WHERE user_id = "+p(1)+" AND team_id = "+p(2),
		userID, teamID).Scan(&role)
	if err != nil {
		return "", fmt.Errorf("GetTeamMemberRole user %s team %s: %w", userID, teamID, translateError(err))
	}
	return role, nil
}

// ListAdminTeamIDs returns the IDs of the active teams of orgID in which the
// user holds the team_admin role, ordered by team ID.
func (d *DB) ListAdminTeamIDs(ctx context.Context, userID, orgID string) ([]string, error) {
	p := d.dialect.Placeholder
	rows, err := d.sql.QueryContext(ctx,
		"SELECT t.id FROM teams t"+
			" JOIN team_memberships tm ON tm.team_id = t.id"+
			" WHERE tm.user_id = "+p(1)+" AND t.org_id = "+p(2)+
			" AND tm.role = 'team_admin' AND t.deleted_at IS NULL"+
			" ORDER BY t.id ASC",
		userID, orgID)
	if err != nil {
		return nil, fmt.Errorf("ListAdminTeamIDs query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("ListAdminTeamIDs scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListAdminTeamIDs rows: %w", err)
	}
	return ids, nil
}

// lockTeam takes a row lock on the team (PostgreSQL; SQLite's single writer
// already serializes transactions) so changes to the team's admin memberships
// run one after another. Every write that can remove a team_admin takes it,
// guarded or not.
func (d *DB) lockTeam(ctx context.Context, q Querier, teamID string) error {
	if _, isPostgres := d.dialect.(PostgresDialect); !isPostgres {
		return nil
	}
	var locked string
	if err := q.QueryRowContext(ctx,
		"SELECT id FROM teams WHERE id = "+d.dialect.Placeholder(1)+" FOR UPDATE", teamID).Scan(&locked); err != nil {
		return fmt.Errorf("lock team %s: %w", teamID, translateError(err))
	}
	return nil
}

// guardLastTeamAdmin runs before a write that may demote or remove the
// membership id. It always takes the team lock, so guarded and unguarded
// (org admin) writes serialize. When enforce is set it fails with
// ErrLastTeamAdmin if the membership is a team_admin one and the only one of
// its team. It must run inside the transaction of the write it protects.
// It returns ErrNotFound when the membership does not exist.
func (d *DB) guardLastTeamAdmin(ctx context.Context, q Querier, membershipID string, enforce bool) error {
	p := d.dialect.Placeholder
	var teamID string
	if err := q.QueryRowContext(ctx,
		"SELECT team_id FROM team_memberships WHERE id = "+p(1), membershipID).Scan(&teamID); err != nil {
		return fmt.Errorf("guard last team admin: %w", translateError(err))
	}
	if err := d.lockTeam(ctx, q, teamID); err != nil {
		return err
	}
	if !enforce {
		return nil
	}
	var role string
	if err := q.QueryRowContext(ctx,
		"SELECT role FROM team_memberships WHERE id = "+p(1), membershipID).Scan(&role); err != nil {
		return fmt.Errorf("guard last team admin: %w", translateError(err))
	}
	if role != "team_admin" {
		return nil
	}
	var admins int
	if err := q.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM team_memberships WHERE team_id = "+p(1)+" AND role = 'team_admin'",
		teamID).Scan(&admins); err != nil {
		return fmt.Errorf("guard last team admin: count: %w", translateError(err))
	}
	if d.guardWindowHook != nil {
		d.guardWindowHook()
	}
	if admins <= 1 {
		return ErrLastTeamAdmin
	}
	return nil
}

// UserTeamRole is a team of a user together with the user's role in it.
type UserTeamRole struct {
	TeamID string
	Name   string
	Role   string
}

// ListUserTeamRoles returns the active teams of orgID the user belongs to with
// the user's role in each, ordered by team ID.
func (d *DB) ListUserTeamRoles(ctx context.Context, userID, orgID string) ([]UserTeamRole, error) {
	p := d.dialect.Placeholder
	rows, err := d.sql.QueryContext(ctx,
		"SELECT t.id, t.name, tm.role FROM teams t"+
			" JOIN team_memberships tm ON tm.team_id = t.id"+
			" WHERE tm.user_id = "+p(1)+" AND t.org_id = "+p(2)+
			" AND t.deleted_at IS NULL ORDER BY t.id ASC",
		userID, orgID)
	if err != nil {
		return nil, fmt.Errorf("ListUserTeamRoles query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []UserTeamRole
	for rows.Next() {
		var r UserTeamRole
		if err := rows.Scan(&r.TeamID, &r.Name, &r.Role); err != nil {
			return nil, fmt.Errorf("ListUserTeamRoles scan: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListUserTeamRoles rows: %w", err)
	}
	return out, nil
}

// CountDistinctTeamMembers returns the number of distinct users who belong to
// at least one of the given teams. It returns 0 for an empty list.
func (d *DB) CountDistinctTeamMembers(ctx context.Context, teamIDs []string) (int, error) {
	if len(teamIDs) == 0 {
		return 0, nil
	}
	q := d.newQueryArgs()
	var n int
	if err := d.sql.QueryRowContext(ctx,
		"SELECT COUNT(DISTINCT user_id) FROM team_memberships WHERE team_id IN ("+q.bindAll(teamIDs)+")",
		q.args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("CountDistinctTeamMembers: %w", translateError(err))
	}
	return n, nil
}
