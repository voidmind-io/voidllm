package db

import (
	"context"
	"fmt"
	"log/slog"
)

// retentionTimestampColumns lists the columns the retention purge compares as
// plain text against a canonical bound, so every stored value must be in the
// canonical TimestampLayout form.
var retentionTimestampColumns = []struct{ table, column string }{
	{"usage_events", "created_at"},
	{"audit_logs", "timestamp"},
	{"budget_alert_events", "window_start"},
}

// retentionNormalizeBatch is the page size of the retention timestamp
// normalization. A package variable so tests can force several pages.
var retentionNormalizeBatch = 1000

// normalizeRetentionTimestamps rewrites every non-canonical value of the
// retention columns (for example "2026-01-02 03:04:05" written by a
// CURRENT_TIMESTAMP default, which sorts before the canonical "T" form and
// would be purged early) into TimestampLayout. It is registered as the Go
// migration "0033_canonical_retention_timestamps.go". Values that cannot be
// parsed are left unchanged and counted in a warning, never failing startup.
func normalizeRetentionTimestamps(ctx context.Context, runner migrationRunner, dialect Dialect, log *slog.Logger) error {
	for _, tc := range retentionTimestampColumns {
		if err := normalizeColumnValues(ctx, runner, dialect, tc.table, tc.column, log); err != nil {
			return fmt.Errorf("normalize %s.%s: %w", tc.table, tc.column, err)
		}
	}
	return nil
}

// normalizeColumnValues pages through the rows of table whose column does not
// match the canonical shape, ordered by id, and rewrites each parseable value.
func normalizeColumnValues(ctx context.Context, runner migrationRunner, dialect Dialect, table, column string, log *slog.Logger) error {
	p := dialect.Placeholder
	selectQuery := "SELECT id, " + column + " FROM " + table +
		" WHERE id > " + p(1) + " AND " + column + " NOT LIKE " + p(2) +
		" ORDER BY id LIMIT " + fmt.Sprint(retentionNormalizeBatch)
	update := "UPDATE " + table + " SET " + column + " = " + p(1) + " WHERE id = " + p(2)

	type candidate struct{ id, value string }
	lastID := ""
	var rewritten, skipped int64
	for {
		rows, err := runner.QueryContext(ctx, selectQuery, lastID, canonicalTimestampLike)
		if err != nil {
			return fmt.Errorf("select non-canonical rows: %w", err)
		}
		var page []candidate
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.id, &c.value); err != nil {
				rows.Close() //nolint:errcheck // already returning the scan error
				return fmt.Errorf("scan row: %w", err)
			}
			page = append(page, c)
		}
		iterErr := rows.Err()
		closeErr := rows.Close()
		if iterErr != nil {
			return fmt.Errorf("iterate rows: %w", iterErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close rows: %w", closeErr)
		}
		if len(page) == 0 {
			break
		}
		for _, c := range page {
			t, err := ParseStoredTimestamp(c.value)
			if err != nil {
				skipped++
				continue
			}
			if _, err := runner.ExecContext(ctx, update, FormatTimestamp(t), c.id); err != nil {
				return fmt.Errorf("update row %s: %w", c.id, err)
			}
			rewritten++
		}
		lastID = page[len(page)-1].id
	}

	if rewritten > 0 || skipped > 0 {
		log.LogAttrs(ctx, slog.LevelInfo, "normalized retention timestamps",
			slog.String("table", table),
			slog.Int64("rows_rewritten", rewritten),
			slog.Int64("rows_unparseable", skipped),
		)
	}
	return nil
}
