package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/voidmind-io/voidllm/internal/money"
)

// orgSelectColumns is the ordered column list used in all org SELECT queries.
// It must match the scan order in scanOrg.
const orgSelectColumns = "id, name, slug, timezone, daily_token_limit, monthly_token_limit, " +
	"requests_per_minute, requests_per_day, daily_cost_limit, monthly_cost_limit, tokens_per_minute, mcp_personal_servers_enabled, created_at, updated_at, deleted_at"

// Org represents an organization record in the database.
type Org struct {
	ID                string
	Name              string
	Slug              string
	Timezone          *string
	DailyTokenLimit   int64
	MonthlyTokenLimit int64
	RequestsPerMinute int
	RequestsPerDay    int
	DailyCostLimit    money.Micros
	MonthlyCostLimit  money.Micros
	TokensPerMinute   int64
	// MCPPersonalServersEnabled reports whether members of this organization
	// may create personal (user-scoped) MCP servers. Existing personal servers
	// keep working when it is switched off.
	MCPPersonalServersEnabled bool
	CreatedAt                 string
	UpdatedAt                 string
	DeletedAt                 *string
}

// CreateOrgParams holds the input for creating an organization.
type CreateOrgParams struct {
	Name              string
	Slug              string
	Timezone          *string
	DailyTokenLimit   int64
	MonthlyTokenLimit int64
	RequestsPerMinute int
	RequestsPerDay    int
	DailyCostLimit    money.Micros
	MonthlyCostLimit  money.Micros
	TokensPerMinute   int64
}

// UpdateOrgParams holds optional fields for updating an organization.
// A nil pointer means the field is not changed.
type UpdateOrgParams struct {
	Name              *string
	Slug              *string
	Timezone          *string
	DailyTokenLimit   *int64
	MonthlyTokenLimit *int64
	RequestsPerMinute *int
	RequestsPerDay    *int
	DailyCostLimit    *money.Micros
	MonthlyCostLimit  *money.Micros
	TokensPerMinute   *int64
	// MCPPersonalServersEnabled, when non-nil, sets whether members may create
	// personal MCP servers.
	MCPPersonalServersEnabled *bool
}

// CreateOrg inserts a new organization and returns the persisted record.
// It returns ErrConflict if the slug is already taken.
// It returns ErrReservedValue if the slug contains the reserved soft-delete
// tombstone marker (see tombstone.go).
func (d *DB) CreateOrg(ctx context.Context, params CreateOrgParams) (*Org, error) {
	if ContainsTombstoneMarker(params.Slug) {
		return nil, fmt.Errorf("create org: %w", ErrReservedValue)
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("create org: generate id: %w", err)
	}

	p := d.dialect.Placeholder
	insertQuery := "INSERT INTO organizations " +
		"(id, name, slug, timezone, daily_token_limit, monthly_token_limit, requests_per_minute, requests_per_day, daily_cost_limit, monthly_cost_limit, tokens_per_minute, created_at, updated_at) " +
		"VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " +
		p(5) + ", " + p(6) + ", " + p(7) + ", " + p(8) + ", " + p(9) + ", " + p(10) + ", " + p(11) + ", " +
		"CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)"

	selectQuery := "SELECT " + orgSelectColumns +
		" FROM organizations WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var org *Org
	err = d.WithTx(ctx, func(q Querier) error {
		_, execErr := q.ExecContext(ctx, insertQuery,
			id.String(),
			params.Name,
			params.Slug,
			params.Timezone,
			params.DailyTokenLimit,
			params.MonthlyTokenLimit,
			params.RequestsPerMinute,
			params.RequestsPerDay,
			params.DailyCostLimit,
			params.MonthlyCostLimit,
			params.TokensPerMinute,
		)
		if execErr != nil {
			return translateError(execErr)
		}

		row := q.QueryRowContext(ctx, selectQuery, id.String())
		var scanErr error
		org, scanErr = scanOrg(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("create org: %w", err)
	}
	return org, nil
}

// GetOrg retrieves an active organization by its ID.
// It returns ErrNotFound if the organization does not exist or has been soft-deleted.
func (d *DB) GetOrg(ctx context.Context, id string) (*Org, error) {
	query := "SELECT " + orgSelectColumns +
		" FROM organizations WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, id)
	org, err := scanOrg(row)
	if err != nil {
		return nil, fmt.Errorf("GetOrg %s: %w", id, translateError(err))
	}
	return org, nil
}

// GetOrgBySlug retrieves an active organization by its URL-safe slug.
// It returns ErrNotFound if no matching active organization exists.
func (d *DB) GetOrgBySlug(ctx context.Context, slug string) (*Org, error) {
	query := "SELECT " + orgSelectColumns +
		" FROM organizations WHERE slug = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, slug)
	org, err := scanOrg(row)
	if err != nil {
		return nil, fmt.Errorf("GetOrgBySlug %q: %w", slug, translateError(err))
	}
	return org, nil
}

// ListOrgs returns a page of organizations ordered by ID ascending.
// cursor is an exclusive lower bound on ID for keyset pagination; pass "" to start from the beginning.
// limit controls the maximum number of records returned.
// includeDeleted controls whether soft-deleted organizations are included.
func (d *DB) ListOrgs(ctx context.Context, cursor string, limit int, includeDeleted bool) ([]Org, error) {
	p := d.dialect.Placeholder
	argN := 1
	var conditions []string
	var args []any

	if !includeDeleted {
		conditions = append(conditions, "deleted_at IS NULL")
	}
	if cursor != "" {
		conditions = append(conditions, "id > "+p(argN))
		args = append(args, cursor)
		argN++
	}

	query := "SELECT " + orgSelectColumns + " FROM organizations"
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY id ASC LIMIT " + p(argN)
	args = append(args, limit)

	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("ListOrgs query: %w", err)
	}
	defer rows.Close()

	var orgs []Org
	for rows.Next() {
		var o Org
		var personalEnabled int
		if err := rows.Scan(
			&o.ID, &o.Name, &o.Slug, &o.Timezone,
			&o.DailyTokenLimit, &o.MonthlyTokenLimit,
			&o.RequestsPerMinute, &o.RequestsPerDay,
			&o.DailyCostLimit, &o.MonthlyCostLimit,
			&o.TokensPerMinute, &personalEnabled,
			&o.CreatedAt, &o.UpdatedAt, &o.DeletedAt,
		); err != nil {
			return nil, fmt.Errorf("ListOrgs scan: %w", err)
		}
		o.MCPPersonalServersEnabled = personalEnabled == 1
		orgs = append(orgs, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListOrgs rows: %w", err)
	}

	return orgs, nil
}

// UpdateOrg applies a partial update to an active organization.
// Only non-nil fields in params are written. If all fields are nil the record
// is returned unchanged without issuing an UPDATE.
// It returns ErrNotFound if the organization does not exist or has been soft-deleted,
// ErrConflict if the new slug collides with an existing one, and
// ErrReservedValue if the new slug contains the reserved soft-delete
// tombstone marker (see tombstone.go).
func (d *DB) UpdateOrg(ctx context.Context, id string, params UpdateOrgParams) (*Org, error) {
	if params.Slug != nil && ContainsTombstoneMarker(*params.Slug) {
		return nil, fmt.Errorf("UpdateOrg %s: %w", id, ErrReservedValue)
	}

	p := d.dialect.Placeholder
	argN := 1
	var setClauses []string
	var args []any

	if params.Name != nil {
		setClauses = append(setClauses, "name = "+p(argN))
		args = append(args, *params.Name)
		argN++
	}
	if params.Slug != nil {
		setClauses = append(setClauses, "slug = "+p(argN))
		args = append(args, *params.Slug)
		argN++
	}
	if params.Timezone != nil {
		setClauses = append(setClauses, "timezone = "+p(argN))
		args = append(args, *params.Timezone)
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

	if params.MCPPersonalServersEnabled != nil {
		val := 0
		if *params.MCPPersonalServersEnabled {
			val = 1
		}
		setClauses = append(setClauses, "mcp_personal_servers_enabled = "+p(argN))
		args = append(args, val)
		argN++
	}

	if len(setClauses) == 0 {
		return d.GetOrg(ctx, id)
	}

	setClauses = append(setClauses, "updated_at = CURRENT_TIMESTAMP")

	updateQuery := "UPDATE organizations SET " + strings.Join(setClauses, ", ") +
		" WHERE id = " + p(argN) + " AND deleted_at IS NULL"
	args = append(args, id)

	selectQuery := "SELECT " + orgSelectColumns +
		" FROM organizations WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var org *Org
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
			return ErrNotFound
		}

		row := q.QueryRowContext(ctx, selectQuery, id)
		var scanErr error
		org, scanErr = scanOrg(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("UpdateOrg %s: %w", id, err)
	}
	return org, nil
}

// DeleteOrg soft-deletes an active organization by setting deleted_at. The
// slug column is mangled with a tombstone suffix so its value is freed for
// reuse immediately; see StripTombstone and #172. In the same transaction it
// deletes the org's MCP servers (org, team and personal), permanently removes
// its SSO configuration and budget alert channels, and empties its PII
// policies (see emptyPIIPolicies). It returns the deleted MCP servers as they
// were before the delete.
// It returns ErrNotFound if the organization does not exist or is already deleted.
// It returns ErrConflict when a legacy row occupies the tombstone value; rename that row to resolve.
// It returns ErrSoleOrgOfSystemAdmin when a system admin belongs to no other organization.
func (d *DB) DeleteOrg(ctx context.Context, id string) ([]MCPServer, error) {
	p := d.dialect.Placeholder
	query := "UPDATE organizations SET slug = slug || ':deleted:' || id, " +
		"deleted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP " +
		"WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var servers []MCPServer
	err := d.WithTx(ctx, func(q Querier) error {
		result, err := q.ExecContext(ctx, query, id)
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
		// Two deletions of the two organizations of one admin take turns on
		// the locks of the system admins.
		if _, err := d.lockSystemAdmins(ctx, q); err != nil {
			return err
		}
		if err := d.guardSystemAdminOrgs(ctx, q, id, ""); err != nil {
			return err
		}
		servers, err = d.deleteOrgMCPServers(ctx, q, id)
		if err != nil {
			return err
		}
		if err := d.emptyPIIPolicies(ctx, q, "org_id", id); err != nil {
			return fmt.Errorf("empty pii_policies: %w", err)
		}
		// Both tables hold secrets that nothing can use after the org is gone.
		for _, table := range []string{"org_sso_config", "budget_alert_channels"} {
			if _, err := q.ExecContext(ctx, "DELETE FROM "+table+" WHERE org_id = "+p(1), id); err != nil {
				return fmt.Errorf("delete %s: %w", table, translateError(err))
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrConflict) {
			return nil, fmt.Errorf("DeleteOrg %s: legacy row occupies tombstone value: %w", id, ErrConflict)
		}
		return nil, fmt.Errorf("DeleteOrg %s: %w", id, err)
	}
	return servers, nil
}

// scanOrg scans a single organization row returned by QueryRowContext.
func scanOrg(row *sql.Row) (*Org, error) {
	var o Org
	var personalEnabled int
	err := row.Scan(
		&o.ID, &o.Name, &o.Slug, &o.Timezone,
		&o.DailyTokenLimit, &o.MonthlyTokenLimit,
		&o.RequestsPerMinute, &o.RequestsPerDay,
		&o.DailyCostLimit, &o.MonthlyCostLimit,
		&o.TokensPerMinute, &personalEnabled,
		&o.CreatedAt, &o.UpdatedAt, &o.DeletedAt,
	)
	if err != nil {
		return nil, err
	}
	o.MCPPersonalServersEnabled = personalEnabled == 1
	return &o, nil
}

// OrgWithCounts extends Org with computed member and team counts.
type OrgWithCounts struct {
	Org
	MemberCount int
	TeamCount   int
}

// orgWithCountsBase is the SELECT expression used in all *WithCounts org queries.
// Counts are computed via correlated subqueries. Placeholder positions are
// dialect-specific: p(1)=cursor (optional), p(N)=limit for ListOrgsWithCounts;
// or p(1)=org id for GetOrgWithCounts.
const orgWithCountsBase = "SELECT o.id, o.name, o.slug, o.timezone, " +
	"o.daily_token_limit, o.monthly_token_limit, " +
	"o.requests_per_minute, o.requests_per_day, " +
	"o.daily_cost_limit, o.monthly_cost_limit, o.tokens_per_minute, o.mcp_personal_servers_enabled, " +
	"o.created_at, o.updated_at, o.deleted_at, " +
	"(SELECT COUNT(*) FROM org_memberships WHERE org_id = o.id) AS member_count, " +
	"(SELECT COUNT(*) FROM teams WHERE org_id = o.id AND deleted_at IS NULL) AS team_count " +
	"FROM organizations o"

// scanOrgWithCounts scans a single row from a *WithCounts query into an OrgWithCounts.
func scanOrgWithCounts(rows interface {
	Scan(...any) error
}) (*OrgWithCounts, error) {
	var o OrgWithCounts
	var personalEnabled int
	err := rows.Scan(
		&o.ID, &o.Name, &o.Slug, &o.Timezone,
		&o.DailyTokenLimit, &o.MonthlyTokenLimit,
		&o.RequestsPerMinute, &o.RequestsPerDay,
		&o.DailyCostLimit, &o.MonthlyCostLimit,
		&o.TokensPerMinute, &personalEnabled,
		&o.CreatedAt, &o.UpdatedAt, &o.DeletedAt,
		&o.MemberCount, &o.TeamCount,
	)
	if err != nil {
		return nil, err
	}
	o.MCPPersonalServersEnabled = personalEnabled == 1
	return &o, nil
}

// ListOrgsWithCounts returns a page of organizations ordered by ID ascending,
// each augmented with its total member count and active team count computed via
// correlated subqueries. cursor is an exclusive lower bound on ID for keyset
// pagination; pass "" to start from the beginning. limit controls the maximum
// number of records returned. includeDeleted controls whether soft-deleted
// organizations are included.
func (d *DB) ListOrgsWithCounts(ctx context.Context, cursor string, limit int, includeDeleted bool) ([]OrgWithCounts, error) {
	q := d.newQueryArgs()
	conditions := orgScopeConditions(includeDeleted)
	if cursor != "" {
		conditions = append(conditions, "o.id > "+q.bind(cursor))
	}

	query := orgWithCountsBase
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY o.id ASC LIMIT " + q.bind(limit)

	rows, err := d.sql.QueryContext(ctx, query, q.args...)
	if err != nil {
		return nil, fmt.Errorf("ListOrgsWithCounts query: %w", err)
	}
	defer rows.Close()

	var orgs []OrgWithCounts
	for rows.Next() {
		o, scanErr := scanOrgWithCounts(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("ListOrgsWithCounts scan: %w", scanErr)
		}
		orgs = append(orgs, *o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListOrgsWithCounts rows: %w", err)
	}

	return orgs, nil
}

// GetOrgWithCounts retrieves an active organization by its ID along with its
// total member count and active team count computed via correlated subqueries.
// It returns ErrNotFound if the organization does not exist or has been soft-deleted.
func (d *DB) GetOrgWithCounts(ctx context.Context, id string) (*OrgWithCounts, error) {
	p := d.dialect.Placeholder

	// p(1)=org id.
	query := orgWithCountsBase + " WHERE o.id = " + p(1) + " AND o.deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, id)
	o, err := scanOrgWithCounts(row)
	if err != nil {
		return nil, fmt.Errorf("GetOrgWithCounts %s: %w", id, translateError(err))
	}
	return o, nil
}

// orgScopeConditions returns the WHERE conditions that decide which
// organizations a system admin list call sees. It is shared by
// ListOrgsWithCounts and SummarizeOrgs so the list and its summary can never diverge.
func orgScopeConditions(includeDeleted bool) []string {
	var conditions []string
	if !includeDeleted {
		conditions = append(conditions, "o.deleted_at IS NULL")
	}
	return conditions
}

// OrgsSummary holds aggregate figures over a whole organization list scope.
type OrgsSummary struct {
	// Total is the number of organizations in scope.
	Total int
	// Members is the sum of the member counts of the organizations in scope,
	// counted the same way as OrgWithCounts.MemberCount.
	Members int
	// Teams is the sum of the active team counts of the organizations in scope,
	// counted the same way as OrgWithCounts.TeamCount.
	Teams int
}

// SummarizeOrgs aggregates the organizations that ListOrgsWithCounts would
// return for the same includeDeleted value across all pages.
func (d *DB) SummarizeOrgs(ctx context.Context, includeDeleted bool) (*OrgsSummary, error) {
	scope := "SELECT o.id FROM organizations o"
	if conditions := orgScopeConditions(includeDeleted); len(conditions) > 0 {
		scope += " WHERE " + strings.Join(conditions, " AND ")
	}
	query := "WITH scoped AS (" + scope + ") SELECT " +
		"(SELECT COUNT(*) FROM scoped), " +
		"(SELECT COUNT(*) FROM org_memberships WHERE org_id IN (SELECT id FROM scoped)), " +
		"(SELECT COUNT(*) FROM teams WHERE deleted_at IS NULL AND org_id IN (SELECT id FROM scoped))"

	var s OrgsSummary
	if err := d.sql.QueryRowContext(ctx, query).Scan(&s.Total, &s.Members, &s.Teams); err != nil {
		return nil, fmt.Errorf("SummarizeOrgs: %w", err)
	}
	return &s, nil
}
