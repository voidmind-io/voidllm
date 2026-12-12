package db

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strconv"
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
// normalization.
const retentionNormalizeBatch = 1000

// budgetAlertKeyColumns are the columns that, together with window_start,
// form the UNIQUE key of budget_alert_events.
const budgetAlertKeyColumns = "channel_id, scope, scope_id, metric, budget_window, threshold"

// NormalizeRetentionTimestamps rewrites every non-canonical timestamp of the
// retention columns (usage_events.created_at, audit_logs.timestamp,
// budget_alert_events.window_start) into TimestampLayout, in pages that each
// commit on their own. It is applied by RunMigrations as the Go migration
// "0033_canonical_retention_timestamps.go" and is exported so the `voidllm
// migrate` command can run it against a freshly copied target database.
// Unparseable values are left unchanged; the function never fails because of
// the content of a row.
func NormalizeRetentionTimestamps(ctx context.Context, sqlDB *sql.DB, dialect Dialect, log *slog.Logger) error {
	return normalizeRetentionTimestamps(ctx, sqlDB, dialect, log)
}

// normalizeRetentionTimestamps is the migration body behind
// NormalizeRetentionTimestamps.
func normalizeRetentionTimestamps(ctx context.Context, runner migrationRunner, dialect Dialect, log *slog.Logger) error {
	return normalizeRetentionTimestampsPaged(ctx, runner, dialect, log, retentionNormalizeBatch)
}

// normalizeRetentionTimestampsPaged is normalizeRetentionTimestamps with an
// explicit page size, so tests can exercise several pages cheaply.
func normalizeRetentionTimestampsPaged(ctx context.Context, runner migrationRunner, dialect Dialect, log *slog.Logger, pageSize int) error {
	for _, tc := range retentionTimestampColumns {
		if err := normalizeColumnValues(ctx, runner, dialect, tc.table, tc.column, log, pageSize); err != nil {
			return fmt.Errorf("normalize %s.%s: %w", tc.table, tc.column, err)
		}
	}
	return nil
}

// retentionCandidate is one row selected for normalization. key holds the
// other columns of budget_alert_events' unique key (nil for other tables).
type retentionCandidate struct {
	id    string
	value string
	key   []any
}

// normalizeColumnValues pages through the rows of table whose column does not
// match the canonical shape (NOT LIKE the canonical pattern, so canonical rows
// are never selected or rewritten), ordered by id, and rewrites each
// parseable value. Every page's changes run in one transaction.
//
// For budget_alert_events a rewritten window_start can collide with an
// existing canonical row of the same alert (UNIQUE key). Such rows are
// transient alert-dedup records, so the non-canonical duplicate is deleted
// instead of failing the migration.
func normalizeColumnValues(ctx context.Context, runner migrationRunner, dialect Dialect, table, column string, log *slog.Logger, pageSize int) error {
	p := dialect.Placeholder
	isBudget := table == "budget_alert_events"
	cols := "id, " + column
	if isBudget {
		cols += ", " + budgetAlertKeyColumns
	}
	selectQuery := "SELECT " + cols + " FROM " + table +
		" WHERE id > " + p(1) + " AND " + column + " NOT LIKE " + p(2) +
		" ORDER BY id LIMIT " + strconv.Itoa(pageSize)
	update := "UPDATE " + table + " SET " + column + " = " + p(1) + " WHERE id = " + p(2)
	collision := "SELECT COUNT(*) FROM budget_alert_events WHERE " +
		"channel_id = " + p(1) + " AND scope = " + p(2) + " AND scope_id = " + p(3) +
		" AND metric = " + p(4) + " AND budget_window = " + p(5) + " AND threshold = " + p(6) +
		" AND window_start = " + p(7) + " AND id <> " + p(8)
	remove := "DELETE FROM " + table + " WHERE id = " + p(1)

	lastID := ""
	var rewritten, removed, skipped int64
	for {
		page, err := selectRetentionPage(ctx, runner, selectQuery, isBudget, lastID)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}

		tx, err := runner.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin page: %w", err)
		}
		for _, c := range page {
			t, err := ParseStoredTimestamp(c.value)
			if err != nil {
				skipped++
				continue
			}
			canonical := FormatTimestamp(t)
			if isBudget {
				var clashes int
				args := append(append([]any{}, c.key...), canonical, c.id)
				if err := tx.QueryRowContext(ctx, collision, args...).Scan(&clashes); err != nil {
					_ = tx.Rollback()
					return fmt.Errorf("check duplicate of row %s: %w", c.id, err)
				}
				if clashes > 0 {
					if _, err := tx.ExecContext(ctx, remove, c.id); err != nil {
						_ = tx.Rollback()
						return fmt.Errorf("delete duplicate row %s: %w", c.id, err)
					}
					removed++
					continue
				}
			}
			if _, err := tx.ExecContext(ctx, update, canonical, c.id); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("update row %s: %w", c.id, err)
			}
			rewritten++
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit page: %w", err)
		}
		lastID = page[len(page)-1].id
	}

	if rewritten > 0 || removed > 0 || skipped > 0 {
		log.LogAttrs(ctx, slog.LevelInfo, "normalized retention timestamps",
			slog.String("table", table),
			slog.Int64("rows_rewritten", rewritten),
			slog.Int64("duplicates_removed", removed),
			slog.Int64("rows_unparseable", skipped),
		)
	}
	return nil
}

// selectRetentionPage reads one page of non-canonical rows after lastID.
func selectRetentionPage(ctx context.Context, runner migrationRunner, query string, isBudget bool, lastID string) ([]retentionCandidate, error) {
	rows, err := runner.QueryContext(ctx, query, lastID, canonicalTimestampLike)
	if err != nil {
		return nil, fmt.Errorf("select non-canonical rows: %w", err)
	}
	var page []retentionCandidate
	for rows.Next() {
		var c retentionCandidate
		if isBudget {
			var channel, scope, scopeID, metric, window string
			var threshold int
			if err := rows.Scan(&c.id, &c.value, &channel, &scope, &scopeID, &metric, &window, &threshold); err != nil {
				rows.Close() //nolint:errcheck // already returning the scan error
				return nil, fmt.Errorf("scan row: %w", err)
			}
			c.key = []any{channel, scope, scopeID, metric, window, threshold}
		} else if err := rows.Scan(&c.id, &c.value); err != nil {
			rows.Close() //nolint:errcheck // already returning the scan error
			return nil, fmt.Errorf("scan row: %w", err)
		}
		page = append(page, c)
	}
	iterErr := rows.Err()
	closeErr := rows.Close()
	if iterErr != nil {
		return nil, fmt.Errorf("iterate rows: %w", iterErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close rows: %w", closeErr)
	}
	return page, nil
}
