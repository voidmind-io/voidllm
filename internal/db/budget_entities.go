package db

import (
	"context"
	"fmt"
	"strings"

	"github.com/voidmind-io/voidllm/internal/money"
)

// UserBudget is an org membership that has at least one non-zero token or
// cost limit, together with the user's display name and email for labelling.
type UserBudget struct {
	// UserID is the ID of the member.
	UserID string
	// DisplayName is the user's display name; may be empty.
	DisplayName string
	// Email is the user's email address.
	Email string
	// DailyTokenLimit is the daily token limit; zero means unlimited.
	DailyTokenLimit int64
	// MonthlyTokenLimit is the monthly token limit; zero means unlimited.
	MonthlyTokenLimit int64
	// DailyCostLimit is the daily cost limit; zero means unlimited.
	DailyCostLimit money.Micros
	// MonthlyCostLimit is the monthly cost limit; zero means unlimited.
	MonthlyCostLimit money.Micros
}

// ListTeamsWithBudgets returns the active teams of an org that have a non-zero
// daily or monthly token or cost limit, newest first (IDs are time-sortable).
// A non-empty teamIDs restricts the result to those teams. A limit above zero
// caps the number of rows; zero means no cap.
func (d *DB) ListTeamsWithBudgets(ctx context.Context, orgID string, teamIDs []string, limit int) ([]Team, error) {
	q := d.newQueryArgs()
	query := "SELECT " + teamSelectColumns + " FROM teams" +
		" WHERE org_id = " + q.bind(orgID) +
		" AND deleted_at IS NULL" +
		" AND (daily_token_limit > 0 OR monthly_token_limit > 0 OR daily_cost_limit > 0 OR monthly_cost_limit > 0)"
	if len(teamIDs) > 0 {
		query += " AND id IN (" + q.bindAll(teamIDs) + ")"
	}
	query += " ORDER BY id DESC"
	query += d.budgetLimitClause(q, limit)

	rows, err := d.sql.QueryContext(ctx, query, q.args...)
	if err != nil {
		return nil, fmt.Errorf("ListTeamsWithBudgets query: %w", err)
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
			return nil, fmt.Errorf("ListTeamsWithBudgets scan: %w", err)
		}
		teams = append(teams, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListTeamsWithBudgets rows: %w", err)
	}
	return teams, nil
}

// ListUserBudgets returns the memberships of an org whose user is active and
// that have a non-zero daily or monthly token or cost limit, newest user first
// (IDs are time-sortable). A non-empty userID restricts the result to that
// user. A limit above zero caps the number of rows; zero means no cap.
func (d *DB) ListUserBudgets(ctx context.Context, orgID, userID string, limit int) ([]UserBudget, error) {
	q := d.newQueryArgs()
	query := "SELECT om.user_id, u.display_name, u.email," +
		" om.daily_token_limit, om.monthly_token_limit, om.daily_cost_limit, om.monthly_cost_limit" +
		" FROM org_memberships om" +
		" JOIN users u ON u.id = om.user_id AND u.deleted_at IS NULL" +
		" WHERE om.org_id = " + q.bind(orgID) +
		" AND (om.daily_token_limit > 0 OR om.monthly_token_limit > 0 OR om.daily_cost_limit > 0 OR om.monthly_cost_limit > 0)"
	if userID != "" {
		query += " AND om.user_id = " + q.bind(userID)
	}
	query += " ORDER BY om.user_id DESC"
	query += d.budgetLimitClause(q, limit)

	rows, err := d.sql.QueryContext(ctx, query, q.args...)
	if err != nil {
		return nil, fmt.Errorf("ListUserBudgets query: %w", err)
	}
	defer rows.Close()

	var users []UserBudget
	for rows.Next() {
		var u UserBudget
		if err := rows.Scan(
			&u.UserID, &u.DisplayName, &u.Email,
			&u.DailyTokenLimit, &u.MonthlyTokenLimit, &u.DailyCostLimit, &u.MonthlyCostLimit,
		); err != nil {
			return nil, fmt.Errorf("ListUserBudgets scan: %w", err)
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListUserBudgets rows: %w", err)
	}
	return users, nil
}

// KeyBudgetFilter selects which limited keys ListKeysWithBudgets returns.
type KeyBudgetFilter struct {
	// All returns every limited key of the org and ignores UserID and TeamIDs.
	All bool
	// UserID selects the keys owned by this user.
	UserID string
	// TeamIDs selects the team keys (key type team_key) of these teams.
	TeamIDs []string
	// Limit caps the number of rows when above zero; zero means no cap.
	Limit int
}

// ListKeysWithBudgets returns the active, non-session API keys of an org that
// have a non-zero daily or monthly token or cost limit, newest first (IDs are
// time-sortable). Unless f.All is set, only keys owned by f.UserID (whatever
// their team) or team keys of f.TeamIDs are returned; a filter with neither returns no keys.
func (d *DB) ListKeysWithBudgets(ctx context.Context, orgID string, f KeyBudgetFilter) ([]APIKey, error) {
	q := d.newQueryArgs()
	query := "SELECT " + apiKeySelectColumns + " FROM api_keys" +
		" WHERE org_id = " + q.bind(orgID) +
		" AND deleted_at IS NULL AND key_type != 'session_key'" +
		" AND (daily_token_limit > 0 OR monthly_token_limit > 0 OR daily_cost_limit > 0 OR monthly_cost_limit > 0)"
	if !f.All {
		var owners []string
		if f.UserID != "" {
			owners = append(owners, "user_id = "+q.bind(f.UserID))
		}
		if len(f.TeamIDs) > 0 {
			owners = append(owners, "(key_type = 'team_key' AND team_id IN ("+q.bindAll(f.TeamIDs)+"))")
		}
		if len(owners) == 0 {
			return nil, nil
		}
		query += " AND (" + strings.Join(owners, " OR ") + ")"
	}
	query += " ORDER BY id DESC"
	query += d.budgetLimitClause(q, f.Limit)

	rows, err := d.sql.QueryContext(ctx, query, q.args...)
	if err != nil {
		return nil, fmt.Errorf("ListKeysWithBudgets query: %w", err)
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
			return nil, fmt.Errorf("ListKeysWithBudgets scan: %w", err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListKeysWithBudgets rows: %w", err)
	}
	return keys, nil
}

// budgetLimitClause returns a LIMIT clause binding limit, or an empty string
// when limit is not above zero.
func (d *DB) budgetLimitClause(q *queryArgs, limit int) string {
	if limit <= 0 {
		return ""
	}
	return " LIMIT " + q.bind(limit)
}
