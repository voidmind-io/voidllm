package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/voidmind-io/voidllm/internal/money"
)

// teamSelectColumns is the ordered column list used in all team SELECT queries.
// It must match the scan order in scanTeam.
const teamSelectColumns = "id, org_id, name, slug, daily_token_limit, monthly_token_limit, " +
	"requests_per_minute, requests_per_day, daily_cost_limit, monthly_cost_limit, tokens_per_minute, created_at, updated_at, deleted_at"

// Team represents a team record in the database.
type Team struct {
	ID                string
	OrgID             string
	Name              string
	Slug              string
	DailyTokenLimit   int64
	MonthlyTokenLimit int64
	RequestsPerMinute int
	RequestsPerDay    int
	DailyCostLimit    money.Micros
	MonthlyCostLimit  money.Micros
	TokensPerMinute   int64
	CreatedAt         string
	UpdatedAt         string
	DeletedAt         *string
}

// CreateTeamParams holds the input for creating a team.
type CreateTeamParams struct {
	OrgID             string
	Name              string
	Slug              string
	DailyTokenLimit   int64
	MonthlyTokenLimit int64
	RequestsPerMinute int
	RequestsPerDay    int
	DailyCostLimit    money.Micros
	MonthlyCostLimit  money.Micros
	TokensPerMinute   int64
}

// UpdateTeamParams holds optional fields for updating a team.
// A nil pointer means the field is not changed.
type UpdateTeamParams struct {
	Name              *string
	Slug              *string
	DailyTokenLimit   *int64
	MonthlyTokenLimit *int64
	RequestsPerMinute *int
	RequestsPerDay    *int
	DailyCostLimit    *money.Micros
	MonthlyCostLimit  *money.Micros
	TokensPerMinute   *int64
}

// CreateTeam inserts a new team and returns the persisted record.
// It returns ErrConflict if the (org_id, slug) pair is already taken.
// It returns ErrReservedValue if the slug contains the reserved soft-delete
// tombstone marker (see tombstone.go).
func (d *DB) CreateTeam(ctx context.Context, params CreateTeamParams) (*Team, error) {
	if ContainsTombstoneMarker(params.Slug) {
		return nil, fmt.Errorf("create team: %w", ErrReservedValue)
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("create team: generate id: %w", err)
	}

	p := d.dialect.Placeholder
	insertQuery := "INSERT INTO teams " +
		"(id, org_id, name, slug, daily_token_limit, monthly_token_limit, requests_per_minute, requests_per_day, daily_cost_limit, monthly_cost_limit, tokens_per_minute, created_at, updated_at) " +
		"VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " +
		p(5) + ", " + p(6) + ", " + p(7) + ", " + p(8) + ", " + p(9) + ", " + p(10) + ", " + p(11) + ", " +
		"CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)"

	selectQuery := "SELECT " + teamSelectColumns +
		" FROM teams WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var team *Team
	err = d.WithTx(ctx, func(q Querier) error {
		_, execErr := q.ExecContext(ctx, insertQuery,
			id.String(),
			params.OrgID,
			params.Name,
			params.Slug,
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
		team, scanErr = scanTeam(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("create team: %w", err)
	}
	return team, nil
}

// GetTeam retrieves an active team by its ID.
// It returns ErrNotFound if the team does not exist or has been soft-deleted.
func (d *DB) GetTeam(ctx context.Context, id string) (*Team, error) {
	query := "SELECT " + teamSelectColumns +
		" FROM teams WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, id)
	team, err := scanTeam(row)
	if err != nil {
		return nil, fmt.Errorf("GetTeam %s: %w", id, translateError(err))
	}
	return team, nil
}

// GetTeamByName retrieves an active team within an organization by its display
// name. It returns ErrNotFound if no matching active team exists.
func (d *DB) GetTeamByName(ctx context.Context, orgID, name string) (*Team, error) {
	query := "SELECT " + teamSelectColumns +
		" FROM teams WHERE org_id = " + d.dialect.Placeholder(1) +
		" AND name = " + d.dialect.Placeholder(2) +
		" AND deleted_at IS NULL"

	row := d.sql.QueryRowContext(ctx, query, orgID, name)
	team, err := scanTeam(row)
	if err != nil {
		return nil, fmt.Errorf("GetTeamByName: %w", translateError(err))
	}
	return team, nil
}

// ListTeams returns a page of teams for the given org ordered by ID ascending.
// cursor is an exclusive lower bound on ID for keyset pagination; pass "" to start from the beginning.
// limit controls the maximum number of records returned.
// includeDeleted controls whether soft-deleted teams are included.
func (d *DB) ListTeams(ctx context.Context, orgID string, cursor string, limit int, includeDeleted bool) ([]Team, error) {
	p := d.dialect.Placeholder
	argN := 1
	var conditions []string
	var args []any

	conditions = append(conditions, "org_id = "+p(argN))
	args = append(args, orgID)
	argN++

	if !includeDeleted {
		conditions = append(conditions, "deleted_at IS NULL")
	}
	if cursor != "" {
		conditions = append(conditions, "id > "+p(argN))
		args = append(args, cursor)
		argN++
	}

	query := "SELECT " + teamSelectColumns + " FROM teams"
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY id ASC LIMIT " + p(argN)
	args = append(args, limit)

	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("ListTeams query: %w", err)
	}
	defer rows.Close()

	var teams []Team
	for rows.Next() {
		var t Team
		if err := rows.Scan(
			&t.ID, &t.OrgID, &t.Name, &t.Slug,
			&t.DailyTokenLimit, &t.MonthlyTokenLimit,
			&t.RequestsPerMinute, &t.RequestsPerDay,
			&t.DailyCostLimit, &t.MonthlyCostLimit,
			&t.TokensPerMinute,
			&t.CreatedAt, &t.UpdatedAt, &t.DeletedAt,
		); err != nil {
			return nil, fmt.Errorf("ListTeams scan: %w", err)
		}
		teams = append(teams, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListTeams rows: %w", err)
	}

	return teams, nil
}

// UpdateTeam applies a partial update to an active team.
// Only non-nil fields in params are written. If all fields are nil the record
// is returned unchanged without issuing an UPDATE.
// It returns ErrNotFound if the team does not exist or has been soft-deleted,
// ErrConflict if the new slug collides with an existing one in the same org,
// and ErrReservedValue if the new slug contains the reserved soft-delete
// tombstone marker (see tombstone.go).
func (d *DB) UpdateTeam(ctx context.Context, id string, params UpdateTeamParams) (*Team, error) {
	if params.Slug != nil && ContainsTombstoneMarker(*params.Slug) {
		return nil, fmt.Errorf("UpdateTeam %s: %w", id, ErrReservedValue)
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

	if len(setClauses) == 0 {
		return d.GetTeam(ctx, id)
	}

	setClauses = append(setClauses, "updated_at = CURRENT_TIMESTAMP")

	updateQuery := "UPDATE teams SET " + strings.Join(setClauses, ", ") +
		" WHERE id = " + p(argN) + " AND deleted_at IS NULL"
	args = append(args, id)

	selectQuery := "SELECT " + teamSelectColumns +
		" FROM teams WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var team *Team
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
		team, scanErr = scanTeam(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("UpdateTeam %s: %w", id, err)
	}
	return team, nil
}

// DeleteTeam soft-deletes an active team by setting deleted_at, together with
// the team's MCP servers, and empties its PII policies (see emptyPIIPolicies),
// in one transaction. The slug column is mangled with a
// tombstone suffix so its value is freed for reuse immediately; see
// StripTombstone and #172. It returns the deleted MCP servers as they were
// before the delete.
// It returns ErrNotFound if the team does not exist or is already deleted.
// It returns ErrConflict when a legacy row occupies the tombstone value; rename that row to resolve.
func (d *DB) DeleteTeam(ctx context.Context, id string) ([]MCPServer, error) {
	p := d.dialect.Placeholder
	query := "UPDATE teams SET slug = slug || ':deleted:' || id, " +
		"deleted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP " +
		"WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var servers []MCPServer
	err := d.WithTx(ctx, func(q Querier) error {
		result, err := q.ExecContext(ctx, query, id)
		if err != nil {
			translated := translateError(err)
			if errors.Is(translated, ErrConflict) {
				return fmt.Errorf("legacy row occupies tombstone value: %w", ErrConflict)
			}
			return translated
		}
		n, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("rows affected: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		where := "team_id = " + p(1)
		servers, err = d.deleteMCPServers(ctx, q, where, []any{id}, where, []any{id})
		if err != nil {
			return err
		}
		if err := d.emptyPIIPolicies(ctx, q, "team_id", id); err != nil {
			return fmt.Errorf("empty pii_policies: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("DeleteTeam %s: %w", id, err)
	}
	return servers, nil
}

// TeamWithCounts extends Team with computed member and key counts.
type TeamWithCounts struct {
	Team
	MemberCount int
	KeyCount    int
}

// teamWithCountsSelectExpr is the SELECT expression used in all *WithCounts queries.
// It joins team_memberships and api_keys via LEFT JOIN and aggregates counts.
// Placeholder positions are relative: p(1)=expires_at threshold, p(2)=org_id,
// then optional p(3)=cursor, and p(N)=limit for ListTeamsWithCounts; or
// p(1)=expires_at threshold, p(2)=team_id for GetTeamWithCounts.
const teamWithCountsBase = "SELECT t.id, t.org_id, t.name, t.slug, " +
	"t.daily_token_limit, t.monthly_token_limit, " +
	"t.requests_per_minute, t.requests_per_day, " +
	"t.daily_cost_limit, t.monthly_cost_limit, t.tokens_per_minute, " +
	"t.created_at, t.updated_at, t.deleted_at, " +
	"COUNT(DISTINCT tm.user_id) AS member_count, " +
	"COUNT(DISTINCT " + teamActiveKeyCase + ") AS key_count" +
	teamCountsFrom

// teamActiveKeyCase is the CASE expression selecting the IDs of non-deleted,
// non-expired keys of a team. The %s token is the expires_at threshold placeholder.
const teamActiveKeyCase = "CASE WHEN ak.deleted_at IS NULL " +
	"AND (ak.expires_at IS NULL OR ak.expires_at > %s) " +
	"THEN ak.id END"

// teamCountsFrom is the FROM clause shared by the list and summary queries.
const teamCountsFrom = " FROM teams t " +
	"LEFT JOIN team_memberships tm ON tm.team_id = t.id " +
	"LEFT JOIN api_keys ak ON ak.team_id = t.id"

// scanTeamWithCounts scans a single row from a *WithCounts query into a TeamWithCounts.
func scanTeamWithCounts(rows interface {
	Scan(...any) error
}) (*TeamWithCounts, error) {
	var t TeamWithCounts
	err := rows.Scan(
		&t.ID, &t.OrgID, &t.Name, &t.Slug,
		&t.DailyTokenLimit, &t.MonthlyTokenLimit,
		&t.RequestsPerMinute, &t.RequestsPerDay,
		&t.DailyCostLimit, &t.MonthlyCostLimit,
		&t.TokensPerMinute,
		&t.CreatedAt, &t.UpdatedAt, &t.DeletedAt,
		&t.MemberCount, &t.KeyCount,
	)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ListTeamsWithCounts returns paginated teams for the given org with member and
// active key counts computed in a single query via LEFT JOIN aggregation.
// cursor is an exclusive lower bound on ID for keyset pagination; pass "" to start
// from the beginning. limit controls the maximum number of records returned.
// includeDeleted controls whether soft-deleted teams are included.
func (d *DB) ListTeamsWithCounts(ctx context.Context, orgID string, cursor string, limit int, includeDeleted bool) ([]TeamWithCounts, error) {
	q := d.newQueryArgs()
	// The expires_at threshold is the first placeholder in the SELECT list.
	query := fmt.Sprintf(teamWithCountsBase, q.bind(FormatTimestamp(time.Now())))

	conditions := teamScopeConditions(q, orgID, includeDeleted)
	if cursor != "" {
		conditions = append(conditions, "t.id > "+q.bind(cursor))
	}

	query += " WHERE " + strings.Join(conditions, " AND ")
	query += " GROUP BY t.id ORDER BY t.id ASC LIMIT " + q.bind(limit)
	args := q.args

	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("ListTeamsWithCounts query: %w", err)
	}
	defer rows.Close()

	var teams []TeamWithCounts
	for rows.Next() {
		t, scanErr := scanTeamWithCounts(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("ListTeamsWithCounts scan: %w", scanErr)
		}
		teams = append(teams, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListTeamsWithCounts rows: %w", err)
	}

	return teams, nil
}

// GetTeamWithCounts retrieves an active team by its ID along with its member and
// active key counts computed in a single query via LEFT JOIN aggregation.
// It returns ErrNotFound if the team does not exist or has been soft-deleted.
func (d *DB) GetTeamWithCounts(ctx context.Context, id string) (*TeamWithCounts, error) {
	p := d.dialect.Placeholder
	now := FormatTimestamp(time.Now())

	// p(1)=expires_at threshold, p(2)=team id.
	query := fmt.Sprintf(teamWithCountsBase, p(1)) +
		" WHERE t.id = " + p(2) + " AND t.deleted_at IS NULL" +
		" GROUP BY t.id"

	row := d.sql.QueryRowContext(ctx, query, now, id)
	t, err := scanTeamWithCounts(row)
	if err != nil {
		return nil, fmt.Errorf("GetTeamWithCounts %s: %w", id, translateError(err))
	}
	return t, nil
}

// ListUserTeams returns all active teams within an org that the given user is a
// member of, joined via team_memberships. Results are ordered by team ID ascending.
// It is used to enforce team-scoped visibility for team_admin callers.
func (d *DB) ListUserTeams(ctx context.Context, orgID, userID string) ([]TeamWithCounts, error) {
	q := d.newQueryArgs()
	query := fmt.Sprintf(teamWithCountsBase, q.bind(FormatTimestamp(time.Now()))) +
		userTeamsJoin(q, userID) +
		" WHERE " + strings.Join(teamScopeConditions(q, orgID, false), " AND ") +
		" GROUP BY t.id ORDER BY t.id ASC"
	args := q.args

	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("ListUserTeams query: %w", err)
	}
	defer rows.Close()

	var teams []TeamWithCounts
	for rows.Next() {
		t, scanErr := scanTeamWithCounts(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("ListUserTeams scan: %w", scanErr)
		}
		teams = append(teams, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListUserTeams rows: %w", err)
	}

	return teams, nil
}

// scanTeam scans a single team row returned by QueryRowContext.
func scanTeam(row *sql.Row) (*Team, error) {
	var t Team
	err := row.Scan(
		&t.ID, &t.OrgID, &t.Name, &t.Slug,
		&t.DailyTokenLimit, &t.MonthlyTokenLimit,
		&t.RequestsPerMinute, &t.RequestsPerDay,
		&t.DailyCostLimit, &t.MonthlyCostLimit,
		&t.TokensPerMinute,
		&t.CreatedAt, &t.UpdatedAt, &t.DeletedAt,
	)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// teamScopeConditions returns the WHERE conditions that decide which teams of
// an org are visible to a list call. It is shared by ListTeamsWithCounts and
// SummarizeTeams so the list and its summary can never diverge.
func teamScopeConditions(q *queryArgs, orgID string, includeDeleted bool) []string {
	conditions := []string{"t.org_id = " + q.bind(orgID)}
	if !includeDeleted {
		conditions = append(conditions, "t.deleted_at IS NULL")
	}
	return conditions
}

// TeamsSummary holds aggregate figures over a whole team list scope.
type TeamsSummary struct {
	// Total is the number of teams in scope.
	Total int
	// Members is the number of distinct users that belong to any team in scope.
	Members int
	// Keys is the number of non-deleted, non-expired keys scoped to a team in scope.
	Keys int
}

// SummarizeTeams aggregates the teams that ListTeamsWithCounts would return
// for the same orgID and includeDeleted across all pages.
func (d *DB) SummarizeTeams(ctx context.Context, orgID string, includeDeleted bool) (*TeamsSummary, error) {
	query, args := d.teamsSummaryQuery(func(q *queryArgs) string {
		return "SELECT t.id FROM teams t WHERE " +
			strings.Join(teamScopeConditions(q, orgID, includeDeleted), " AND ")
	})
	return d.scanTeamsSummary(ctx, "SummarizeTeams", query, args)
}

// SummarizeUserTeams aggregates the teams that ListUserTeams would return for
// the same orgID and userID.
func (d *DB) SummarizeUserTeams(ctx context.Context, orgID, userID string) (*TeamsSummary, error) {
	query, args := d.teamsSummaryQuery(func(q *queryArgs) string {
		return "SELECT t.id FROM teams t" + userTeamsJoin(q, userID) +
			" WHERE " + strings.Join(teamScopeConditions(q, orgID, false), " AND ")
	})
	return d.scanTeamsSummary(ctx, "SummarizeUserTeams", query, args)
}

// teamsSummaryQuery builds the summary query from a scoped-teams subquery
// builder. The subquery is rendered once per aggregate so that members and
// keys are counted independently, without a members x keys cross product.
// Placeholders are bound in textual order.
func (d *DB) teamsSummaryQuery(scoped func(q *queryArgs) string) (string, []any) {
	q := d.newQueryArgs()
	query := "SELECT (SELECT COUNT(*) FROM (" + scoped(q) + ") st), " +
		"(SELECT COUNT(DISTINCT tm.user_id) FROM team_memberships tm WHERE tm.team_id IN (" + scoped(q) + ")), " +
		"(SELECT COUNT(ak.id) FROM api_keys ak WHERE ak.team_id IN (" + scoped(q) + ")" +
		" AND ak.deleted_at IS NULL AND (ak.expires_at IS NULL OR ak.expires_at > " +
		q.bind(FormatTimestamp(time.Now())) + "))"
	return query, q.args
}

// userTeamsJoin restricts a team query to teams the given user belongs to.
func userTeamsJoin(q *queryArgs, userID string) string {
	return " INNER JOIN team_memberships tm2 ON tm2.team_id = t.id AND tm2.user_id = " + q.bind(userID)
}

func (d *DB) scanTeamsSummary(ctx context.Context, op, query string, args []any) (*TeamsSummary, error) {
	var s TeamsSummary
	if err := d.sql.QueryRowContext(ctx, query, args...).Scan(&s.Total, &s.Members, &s.Keys); err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	return &s, nil
}
