package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/voidmind-io/voidllm/internal/money"
)

// orgMembershipSelectColumns is the ordered column list used in all org_memberships
// SELECT queries. It must match the scan order in scanOrgMembership.
const orgMembershipSelectColumns = "id, org_id, user_id, role, created_at, " +
	"daily_token_limit, monthly_token_limit, requests_per_minute, requests_per_day, " +
	"daily_cost_limit, monthly_cost_limit, tokens_per_minute"

// OrgMembership represents a single org_memberships record in the database.
// The four limit fields cap a single user's aggregate usage within this org,
// enforced across every API key that user owns in that org. Zero means unlimited.
type OrgMembership struct {
	ID        string
	OrgID     string
	UserID    string
	Role      string
	CreatedAt string

	// DailyTokenLimit is the maximum number of tokens this user may consume per
	// day (UTC) across all their keys in this org. Zero means unlimited.
	DailyTokenLimit int64
	// MonthlyTokenLimit is the maximum number of tokens this user may consume
	// per calendar month (UTC) across all their keys in this org. Zero means
	// unlimited.
	MonthlyTokenLimit int64
	// RequestsPerMinute is the maximum number of requests this user may make
	// per minute across all their keys in this org. Zero means unlimited.
	RequestsPerMinute int
	// RequestsPerDay is the maximum number of requests this user may make per
	// day across all their keys in this org. Zero means unlimited.
	RequestsPerDay int
	// DailyCostLimit is the maximum cost this user may incur per day (UTC)
	// across all their keys in this org. Zero means unlimited.
	DailyCostLimit money.Micros
	// MonthlyCostLimit is the maximum cost this user may incur per calendar
	// month (UTC) across all their keys in this org. Zero means unlimited.
	MonthlyCostLimit money.Micros
	// TokensPerMinute is the maximum number of tokens (cached prompt-cache reads
	// excluded) this user may consume per minute across all their keys in this
	// org. Zero means unlimited.
	TokensPerMinute int64
}

// CreateOrgMembershipParams holds the input for creating an org membership.
type CreateOrgMembershipParams struct {
	OrgID  string
	UserID string
	Role   string
}

// UpdateOrgMembershipParams holds optional fields for updating an org membership.
// A nil pointer means the field is not changed. Only system admins and org
// admins may set the limit fields; enforcement happens in the API layer.
type UpdateOrgMembershipParams struct {
	Role              *string
	DailyTokenLimit   *int64
	MonthlyTokenLimit *int64
	RequestsPerMinute *int
	RequestsPerDay    *int
	DailyCostLimit    *money.Micros
	MonthlyCostLimit  *money.Micros
	TokensPerMinute   *int64
}

// CreateOrgMembership inserts a new org membership and returns the persisted record.
// It returns ErrConflict if the (org_id, user_id) pair already exists.
func (d *DB) CreateOrgMembership(ctx context.Context, params CreateOrgMembershipParams) (*OrgMembership, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("create org membership: generate id: %w", err)
	}

	p := d.dialect.Placeholder
	insertQuery := "INSERT INTO org_memberships (id, org_id, user_id, role, created_at) " +
		"VALUES (" + p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", CURRENT_TIMESTAMP)"

	selectQuery := "SELECT " + orgMembershipSelectColumns +
		" FROM org_memberships WHERE id = " + p(1)

	var m *OrgMembership
	err = d.WithTx(ctx, func(q Querier) error {
		_, execErr := q.ExecContext(ctx, insertQuery,
			id.String(),
			params.OrgID,
			params.UserID,
			params.Role,
		)
		if execErr != nil {
			return translateError(execErr)
		}

		row := q.QueryRowContext(ctx, selectQuery, id.String())
		var scanErr error
		m, scanErr = scanOrgMembership(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("create org membership: %w", err)
	}
	return m, nil
}

// GetOrgMembership retrieves an org membership by its ID.
// It returns ErrNotFound if the record does not exist.
func (d *DB) GetOrgMembership(ctx context.Context, id string) (*OrgMembership, error) {
	query := "SELECT " + orgMembershipSelectColumns +
		" FROM org_memberships WHERE id = " + d.dialect.Placeholder(1)

	row := d.sql.QueryRowContext(ctx, query, id)
	m, err := scanOrgMembership(row)
	if err != nil {
		return nil, fmt.Errorf("GetOrgMembership %s: %w", id, translateError(err))
	}
	return m, nil
}

// ListOrgMemberships returns a page of memberships for the given org, ordered by ID
// ascending. cursor is an exclusive lower bound on ID for keyset pagination; pass ""
// to start from the beginning. limit controls the maximum number of records returned.
func (d *DB) ListOrgMemberships(ctx context.Context, orgID string, cursor string, limit int) ([]OrgMembership, error) {
	q := d.newQueryArgs()
	conditions := orgMembershipScopeConditions(q, orgID)
	if cursor != "" {
		conditions = append(conditions, "id > "+q.bind(cursor))
	}

	query := "SELECT " + orgMembershipSelectColumns + " FROM org_memberships" +
		" WHERE " + strings.Join(conditions, " AND ") +
		" ORDER BY id ASC LIMIT " + q.bind(limit)

	rows, err := d.sql.QueryContext(ctx, query, q.args...)
	if err != nil {
		return nil, fmt.Errorf("ListOrgMemberships query: %w", err)
	}
	defer rows.Close()

	var memberships []OrgMembership
	for rows.Next() {
		var m OrgMembership
		if err := rows.Scan(
			&m.ID, &m.OrgID, &m.UserID, &m.Role, &m.CreatedAt,
			&m.DailyTokenLimit, &m.MonthlyTokenLimit, &m.RequestsPerMinute, &m.RequestsPerDay,
			&m.DailyCostLimit, &m.MonthlyCostLimit,
			&m.TokensPerMinute,
		); err != nil {
			return nil, fmt.Errorf("ListOrgMemberships scan: %w", err)
		}
		memberships = append(memberships, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListOrgMemberships rows: %w", err)
	}

	return memberships, nil
}

// UpdateOrgMembership applies a partial update to an org membership.
// Only non-nil fields in params are written. If all fields are nil the record
// is returned unchanged without issuing an UPDATE.
// It returns ErrNotFound if the record does not exist.
func (d *DB) UpdateOrgMembership(ctx context.Context, id string, params UpdateOrgMembershipParams) (*OrgMembership, error) {
	m, _, err := d.ChangeOrgMembership(ctx, id, params)
	return m, err
}

// ChangeOrgMembership is UpdateOrgMembership and also reports whether the role
// has another value than before.
func (d *DB) ChangeOrgMembership(ctx context.Context, id string, params UpdateOrgMembershipParams) (*OrgMembership, bool, error) {
	if params.Role == nil && params.DailyTokenLimit == nil && params.MonthlyTokenLimit == nil &&
		params.RequestsPerMinute == nil && params.RequestsPerDay == nil &&
		params.DailyCostLimit == nil && params.MonthlyCostLimit == nil &&
		params.TokensPerMinute == nil {
		m, err := d.GetOrgMembership(ctx, id)
		return m, false, err
	}

	p := d.dialect.Placeholder
	argN := 1
	var setClauses []string
	var args []any

	if params.Role != nil {
		setClauses = append(setClauses, "role = "+p(argN))
		args = append(args, *params.Role)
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

	updateQuery := "UPDATE org_memberships SET " + strings.Join(setClauses, ", ") +
		" WHERE id = " + p(argN)
	args = append(args, id)

	selectQuery := "SELECT " + orgMembershipSelectColumns +
		" FROM org_memberships WHERE id = " + p(1)

	roleQuery := "SELECT role FROM org_memberships WHERE id = " + d.dialect.Placeholder(1)
	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		// The lock the update takes, so that the role read is the one it replaces.
		roleQuery += " FOR NO KEY UPDATE"
	}

	var m *OrgMembership
	var roleChanged bool
	err := d.WithTx(ctx, func(q Querier) error {
		if params.Role != nil {
			var before string
			if err := q.QueryRowContext(ctx, roleQuery, id).Scan(&before); err != nil {
				return translateError(err)
			}
			roleChanged = before != *params.Role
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
		m, scanErr = scanOrgMembership(row)
		return scanErr
	})
	if err != nil {
		return nil, false, fmt.Errorf("UpdateOrgMembership %s: %w", id, err)
	}
	return m, roleChanged, nil
}

// DeleteOrgMembership permanently removes an org membership by its ID, together
// with the user's team memberships in teams of that org and the user's active
// user keys bound to those teams, all in one transaction. The last-admin rule
// is not enforced here: only org admins remove org memberships. It returns the
// key hashes of the revoked team-bound keys for cache eviction and the deleted
// personal MCP servers as they were before, or ErrNotFound if no matching
// record exists.
//
// Every team the user leaves is locked before the org membership is deleted, so
// that guarded admin changes and key inserts of the team are serialized with the
// removal. When the user joins a team after the locks were taken, the
// transaction is rolled back and the removal starts over, up to
// orgMembershipRemovalAttempts times, after which it returns
// ErrMembershipChanged.
// It returns ErrSoleOrgOfSystemAdmin when the membership is the only one of a
// system admin in an organization that is not deleted.
func (d *DB) DeleteOrgMembership(ctx context.Context, id string) ([]string, []MCPServer, error) {
	var revoked []string
	var servers []MCPServer
	var err error
	for range orgMembershipRemovalAttempts {
		revoked, servers, err = d.deleteOrgMembership(ctx, id)
		if !errors.Is(err, ErrMembershipChanged) && !errors.Is(err, ErrSystemAdminsChanged) {
			break
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("DeleteOrgMembership %s: %w", id, err)
	}
	return revoked, servers, nil
}

// orgMembershipRemovalAttempts bounds how often DeleteOrgMembership starts over.
const orgMembershipRemovalAttempts = 5

// deleteOrgMembership is one attempt of DeleteOrgMembership, in its own
// transaction.
func (d *DB) deleteOrgMembership(ctx context.Context, id string) ([]string, []MCPServer, error) {
	p := d.dialect.Placeholder
	var revoked []string
	var servers []MCPServer
	err := d.WithTx(ctx, func(q Querier) error {
		var orgID, userID string
		if err := q.QueryRowContext(ctx,
			"SELECT org_id, user_id FROM org_memberships WHERE id = "+p(1), id).Scan(&orgID, &userID); err != nil {
			return translateError(err)
		}
		// Teams, then the user, then the membership: see the lock order in
		// mcp_user_oauth.go. A deleted user's memberships can still be removed.
		teamIDs, err := d.teamIDsOfMember(ctx, q, userID, orgID)
		if err != nil {
			return err
		}
		for _, teamID := range teamIDs {
			if err := d.lockTeam(ctx, q, teamID); err != nil {
				return err
			}
		}
		isAdmin, err := d.lockIfSystemAdmin(ctx, q, userID, "FOR SHARE")
		if err != nil {
			return err
		}
		if isAdmin {
			if err := d.guardSystemAdminOrgs(ctx, q, orgID, userID); err != nil {
				return err
			}
		}

		result, err := q.ExecContext(ctx, "DELETE FROM org_memberships WHERE id = "+p(1), id)
		if err != nil {
			return translateError(err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("rows affected: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}

		hashes, err := d.removeTeamMembershipsInOrg(ctx, q, userID, orgID, teamIDs)
		if err != nil {
			return err
		}
		revoked = hashes

		// The member's personal MCP servers in this org end with the membership.
		servers, err = d.deletePersonalMCPServers(ctx, q, userID, orgID)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return revoked, servers, nil
}

// scanOrgMembership scans a single org_memberships row returned by QueryRowContext.
func scanOrgMembership(row *sql.Row) (*OrgMembership, error) {
	var m OrgMembership
	err := row.Scan(
		&m.ID, &m.OrgID, &m.UserID, &m.Role, &m.CreatedAt,
		&m.DailyTokenLimit, &m.MonthlyTokenLimit, &m.RequestsPerMinute, &m.RequestsPerDay,
		&m.DailyCostLimit, &m.MonthlyCostLimit,
		&m.TokensPerMinute,
	)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// orgMembershipScopeConditions returns the WHERE conditions that decide which
// memberships a list call sees. It is shared by ListOrgMemberships and
// SummarizeOrgMemberships so the list and its summary can never diverge.
func orgMembershipScopeConditions(q *queryArgs, orgID string) []string {
	return []string{"org_id = " + q.bind(orgID)}
}

// OrgMembershipsSummary holds aggregate figures over all memberships of an org.
type OrgMembershipsSummary struct {
	// Total is the number of memberships in the org.
	Total int
	// Admins is the number of memberships with an admin role (org_admin or system_admin).
	Admins int
}

// SummarizeOrgMemberships aggregates the memberships that ListOrgMemberships
// would return for the same orgID across all pages.
func (d *DB) SummarizeOrgMemberships(ctx context.Context, orgID string) (*OrgMembershipsSummary, error) {
	q := d.newQueryArgs()
	query := "SELECT COUNT(*), " +
		"COALESCE(SUM(CASE WHEN role IN ('org_admin', 'system_admin') THEN 1 ELSE 0 END), 0)" +
		" FROM org_memberships WHERE " + strings.Join(orgMembershipScopeConditions(q, orgID), " AND ")

	var s OrgMembershipsSummary
	if err := d.sql.QueryRowContext(ctx, query, q.args...).Scan(&s.Total, &s.Admins); err != nil {
		return nil, fmt.Errorf("SummarizeOrgMemberships: %w", err)
	}
	return &s, nil
}

// teamIDsOfMember returns the ids of the teams of orgID that userID belongs to,
// in id order.
func (d *DB) teamIDsOfMember(ctx context.Context, q Querier, userID, orgID string) ([]string, error) {
	p := d.dialect.Placeholder
	rows, err := q.QueryContext(ctx,
		"SELECT tm.team_id FROM team_memberships tm JOIN teams t ON t.id = tm.team_id"+
			" WHERE tm.user_id = "+p(1)+" AND t.org_id = "+p(2)+" ORDER BY tm.team_id",
		userID, orgID)
	if err != nil {
		return nil, fmt.Errorf("list team memberships in org: %w", translateError(err))
	}
	var teamIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan team membership: %w", err)
		}
		teamIDs = append(teamIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate team memberships: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close team memberships: %w", err)
	}
	return teamIDs, nil
}

// removeTeamMembershipsInOrg deletes the team memberships of userID in the
// teams of orgID and soft-deletes the user's active user keys bound to those
// teams, using q, and returns the key hashes of the revoked keys. locked names
// the teams the caller has locked. The list is read again, and a team that is
// not among them yields ErrMembershipChanged: its lock cannot be taken here,
// after the org membership, without running against the lock order in
// mcp_user_oauth.go.
func (d *DB) removeTeamMembershipsInOrg(ctx context.Context, q Querier, userID, orgID string, locked []string) ([]string, error) {
	p := d.dialect.Placeholder
	teamIDs, err := d.teamIDsOfMember(ctx, q, userID, orgID)
	if err != nil {
		return nil, err
	}
	for _, teamID := range teamIDs {
		if !slices.Contains(locked, teamID) {
			return nil, ErrMembershipChanged
		}
	}
	var hashes []string
	for _, teamID := range teamIDs {
		if _, err := q.ExecContext(ctx,
			"DELETE FROM team_memberships WHERE user_id = "+p(1)+" AND team_id = "+p(2), userID, teamID); err != nil {
			return nil, fmt.Errorf("delete team membership: %w", translateError(err))
		}
		h, err := d.revokeTeamKeysOfUser(ctx, q, userID, teamID)
		if err != nil {
			return nil, err
		}
		hashes = append(hashes, h...)
	}
	return hashes, nil
}
