package db

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// PIIUsageRollup is the number of PII detections of one type in one
// (org, team, model, hour) bucket. It holds counts only, never values.
type PIIUsageRollup struct {
	OrgID  string
	TeamID string // empty string = no team
	// ModelName is the canonical model that served the requests.
	ModelName string
	// PIIType is the statistics category label, for example "EMAIL".
	PIIType string
	// BucketHour is the hour in the canonical TimestampLayout form, the same
	// as usage_hourly.bucket_hour.
	BucketHour     string
	DetectionCount int
}

// UpsertPIIUsageHourlyQ adds r.DetectionCount to the matching bucket, creating
// it when absent. It runs on q, so the logger can write it in the same
// transaction as the usage_hourly rollups.
func (d *DB) UpsertPIIUsageHourlyQ(ctx context.Context, q Querier, r PIIUsageRollup) error {
	p := d.dialect.Placeholder
	query := "INSERT INTO pii_usage_hourly (" +
		"org_id, team_id, model_name, pii_type, bucket_hour, detection_count" +
		") VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " + p(5) + ", " + p(6) +
		") ON CONFLICT (org_id, team_id, model_name, pii_type, bucket_hour) DO UPDATE SET " +
		"detection_count = pii_usage_hourly.detection_count + excluded.detection_count"
	if _, err := q.ExecContext(ctx, query,
		r.OrgID, r.TeamID, r.ModelName, r.PIIType, r.BucketHour, r.DetectionCount,
	); err != nil {
		return fmt.Errorf("upsert pii usage hourly: %w", err)
	}
	return nil
}

// PIIUsageFilter selects the buckets of a statistics query. OrgID is required;
// TeamID limits the result to one team. Both bounds are inclusive and are
// applied at hour granularity.
type PIIUsageFilter struct {
	OrgID  string
	TeamID string
	From   time.Time
	To     time.Time
}

// PIIUsageGroup is one value of the grouping column of PIIUsageTotals.
type PIIUsageGroup string

// The supported groupings of PIIUsageTotals.
const (
	// PIIGroupType groups by PII category.
	PIIGroupType PIIUsageGroup = "type"
	// PIIGroupTeam groups by team; the key is empty for requests without a team.
	PIIGroupTeam PIIUsageGroup = "team"
	// PIIGroupModel groups by the model that served the requests.
	PIIGroupModel PIIUsageGroup = "model"
)

// PIIUsageTotal is the detection count of one group.
type PIIUsageTotal struct {
	Key   string
	Count int64
}

// PIIUsageDay is the detection count of one category on one UTC day.
type PIIUsageDay struct {
	// Day is the UTC date as YYYY-MM-DD.
	Day     string
	PIIType string
	Count   int64
}

// piiUsageWhere builds the WHERE clause of a statistics query and its
// arguments. bucket_hour is stored in the canonical fixed-width layout, so the
// plain text comparison is chronological and lets the (org_id, bucket_hour)
// index serve the range.
func (d *DB) piiUsageWhere(f PIIUsageFilter) (string, []any) {
	p := d.dialect.Placeholder
	conds := []string{
		"org_id = " + p(1),
		"bucket_hour >= " + p(2),
		"bucket_hour <= " + p(3),
	}
	args := []any{f.OrgID, FormatTimestamp(f.From.UTC().Truncate(time.Hour)), FormatTimestamp(f.To.UTC().Truncate(time.Hour))}
	if f.TeamID != "" {
		conds = append(conds, "team_id = "+p(4))
		args = append(args, f.TeamID)
	}
	return strings.Join(conds, " AND "), args
}

// PIIUsageTotals returns the detection counts in the range of f, summed per
// group, largest first.
func (d *DB) PIIUsageTotals(ctx context.Context, f PIIUsageFilter, group PIIUsageGroup) ([]PIIUsageTotal, error) {
	var column string
	switch group {
	case PIIGroupType:
		column = "pii_type"
	case PIIGroupTeam:
		column = "team_id"
	case PIIGroupModel:
		column = "model_name"
	default:
		return nil, fmt.Errorf("pii usage totals: unknown grouping %q", string(group))
	}
	where, args := d.piiUsageWhere(f)
	query := "SELECT " + column + ", SUM(detection_count) FROM pii_usage_hourly WHERE " + where +
		" GROUP BY " + column + " ORDER BY SUM(detection_count) DESC, " + column + " ASC"
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("pii usage totals: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []PIIUsageTotal{}
	for rows.Next() {
		var t PIIUsageTotal
		if err := rows.Scan(&t.Key, &t.Count); err != nil {
			return nil, fmt.Errorf("pii usage totals: scan: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pii usage totals: %w", err)
	}
	return out, nil
}

// PIIUsageDaily returns the detection counts in the range of f per UTC day and
// category, oldest day first.
func (d *DB) PIIUsageDaily(ctx context.Context, f PIIUsageFilter) ([]PIIUsageDay, error) {
	where, args := d.piiUsageWhere(f)
	query := "SELECT substr(bucket_hour, 1, 10), pii_type, SUM(detection_count) FROM pii_usage_hourly WHERE " + where +
		" GROUP BY substr(bucket_hour, 1, 10), pii_type ORDER BY substr(bucket_hour, 1, 10) ASC, pii_type ASC"
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("pii usage daily: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []PIIUsageDay{}
	for rows.Next() {
		var day PIIUsageDay
		if err := rows.Scan(&day.Day, &day.PIIType, &day.Count); err != nil {
			return nil, fmt.Errorf("pii usage daily: scan: %w", err)
		}
		out = append(out, day)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pii usage daily: %w", err)
	}
	return out, nil
}
