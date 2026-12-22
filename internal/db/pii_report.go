package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PIIUsageTeam is the detection count of one team.
type PIIUsageTeam struct {
	// TeamID is empty for requests of keys without a team.
	TeamID string
	// Name is the team name, empty without a team or when no team row exists.
	Name string
	// Deleted reports that the team has been deleted.
	Deleted bool
	Count   int64
}

// PIIUsageSummary holds the detection counts of one range grouped three ways,
// each largest first. All three describe the same state.
type PIIUsageSummary struct {
	Types  []PIIUsageTotal
	Teams  []PIIUsageTeam
	Models []PIIUsageTotal
}

// PIIUsageRow is the detection count of one UTC day, team, model and category.
type PIIUsageRow struct {
	// Day is the UTC date as YYYY-MM-DD.
	Day      string
	TeamID   string
	TeamName string
	Model    string
	PIIType  string
	Count    int64
}

// PIIUsageReport returns the detection counts in the range of f per category,
// team and model, read in one read-only transaction.
func (d *DB) PIIUsageReport(ctx context.Context, f PIIUsageFilter) (sum PIIUsageSummary, err error) {
	tx, err := d.beginPIIRead(ctx)
	if err != nil {
		return PIIUsageSummary{}, fmt.Errorf("pii usage report: begin: %w", err)
	}
	defer func() { err = errors.Join(err, rollbackIgnoringDone(tx)) }()

	where, args := d.piiUsageWhere(f)
	grouped := func(column string) ([]PIIUsageTotal, error) {
		return scanPIIUsageTotals(ctx, tx,
			"SELECT "+column+", SUM(detection_count) FROM pii_usage_hourly WHERE "+where+
				" GROUP BY "+column+" ORDER BY SUM(detection_count) DESC, "+column+" ASC", args)
	}
	if sum.Types, err = grouped("pii_type"); err != nil {
		return PIIUsageSummary{}, err
	}
	if sum.Models, err = grouped("model_name"); err != nil {
		return PIIUsageSummary{}, err
	}
	if sum.Teams, err = scanPIIUsageTeams(ctx, tx,
		"SELECT u.team_id, t.name, t.deleted_at, u.total FROM ("+
			"SELECT org_id, team_id, SUM(detection_count) AS total FROM pii_usage_hourly WHERE "+where+
			" GROUP BY org_id, team_id) u"+
			" LEFT JOIN teams t ON t.id = u.team_id AND t.org_id = u.org_id"+
			" ORDER BY u.total DESC, u.team_id ASC", args); err != nil {
		return PIIUsageSummary{}, err
	}
	return sum, nil
}

// scanPIIUsageTeams runs the per-team query on q.
func scanPIIUsageTeams(ctx context.Context, q Querier, query string, args []any) (out []PIIUsageTeam, err error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("pii usage teams: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	out = []PIIUsageTeam{}
	for rows.Next() {
		var t PIIUsageTeam
		var name, deletedAt sql.NullString
		if err := rows.Scan(&t.TeamID, &name, &deletedAt, &t.Count); err != nil {
			return nil, fmt.Errorf("pii usage teams: scan: %w", err)
		}
		t.Name = name.String
		t.Deleted = deletedAt.Valid
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pii usage teams: %w", err)
	}
	return out, nil
}

// PIIUsageRows returns the detection counts in the range of f per UTC day,
// team, model and category, oldest day first. It returns at most limit rows;
// truncated reports that more exist.
func (d *DB) PIIUsageRows(ctx context.Context, f PIIUsageFilter, limit int) (out []PIIUsageRow, truncated bool, err error) {
	where, args := d.piiUsageWhere(f)
	query := "SELECT u.day, u.team_id, t.name, u.model_name, u.pii_type, u.total FROM (" +
		"SELECT org_id, substr(bucket_hour, 1, 10) AS day, team_id, model_name, pii_type, SUM(detection_count) AS total" +
		" FROM pii_usage_hourly WHERE " + where +
		" GROUP BY org_id, substr(bucket_hour, 1, 10), team_id, model_name, pii_type) u" +
		" LEFT JOIN teams t ON t.id = u.team_id AND t.org_id = u.org_id" +
		" ORDER BY u.day ASC, u.team_id ASC, u.model_name ASC, u.pii_type ASC" +
		fmt.Sprintf(" LIMIT %d", limit+1)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("pii usage rows: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	out = []PIIUsageRow{}
	for rows.Next() {
		var r PIIUsageRow
		var name sql.NullString
		if err := rows.Scan(&r.Day, &r.TeamID, &name, &r.Model, &r.PIIType, &r.Count); err != nil {
			return nil, false, fmt.Errorf("pii usage rows: scan: %w", err)
		}
		r.TeamName = name.String
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("pii usage rows: %w", err)
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// TeamPIIPolicy is the stored policy of a team together with the team name.
type TeamPIIPolicy struct {
	PIIPolicy
	// TeamName is the name of the team.
	TeamName string
}

// OrgPIIPolicies are the live policies of one organization.
type OrgPIIPolicies struct {
	// Org is the organization policy, nil when there is none.
	Org *PIIPolicy
	// Teams are the policies of its live teams, ordered by team name.
	Teams []TeamPIIPolicy
}

// namedPolicyScanner scans a policy row that carries the team name as an extra
// last column.
type namedPolicyScanner struct {
	rows *sql.Rows
	name *sql.NullString
}

// Scan scans the policy columns into dest and the team name into s.name.
func (s namedPolicyScanner) Scan(dest ...any) error {
	return s.rows.Scan(append(dest, s.name)...)
}

// ListOrgPIIPolicies returns the policy of an organization and of each of its
// live teams in one query, term lists decrypted. encKey must be a 32-byte
// AES-256 key.
func (d *DB) ListOrgPIIPolicies(ctx context.Context, encKey []byte, orgID string) (out OrgPIIPolicies, err error) {
	q := d.newQueryArgs()
	query := "SELECT p.id, p.scope, p.org_id, p.team_id, p.policy, p.terms_encrypted, p.version, p.created_at, p.updated_at, p.updated_by, t.name" +
		" FROM pii_policies p" +
		" LEFT JOIN teams t ON t.id = p.team_id AND t.org_id = p.org_id" +
		" WHERE p.org_id = " + q.bind(orgID) + " AND p.deleted_at IS NULL" +
		" AND (p.scope = 'org' OR (t.id IS NOT NULL AND t.deleted_at IS NULL))" +
		" ORDER BY t.name ASC, p.id ASC"
	rows, err := d.sql.QueryContext(ctx, query, q.args...)
	if err != nil {
		return OrgPIIPolicies{}, fmt.Errorf("ListOrgPIIPolicies %s: %w", orgID, err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var name sql.NullString
		p, scanErr := scanPIIPolicy(namedPolicyScanner{rows: rows, name: &name}, encKey)
		if scanErr != nil {
			return OrgPIIPolicies{}, fmt.Errorf("ListOrgPIIPolicies %s: %w", orgID, scanErr)
		}
		if p.Scope == PIIScopeOrg {
			out.Org = p
			continue
		}
		out.Teams = append(out.Teams, TeamPIIPolicy{PIIPolicy: *p, TeamName: name.String})
	}
	if err := rows.Err(); err != nil {
		return OrgPIIPolicies{}, fmt.Errorf("ListOrgPIIPolicies %s: %w", orgID, err)
	}
	return out, nil
}
