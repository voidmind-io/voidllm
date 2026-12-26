package db

import (
	"context"
	"fmt"
	"log/slog"
)

// codeModeColumns lists the columns that were added to migration 0004 after
// v0.0.6 had shipped it. A database first created by v0.0.6 recorded 0004 as
// applied without them.
var codeModeColumns = []struct{ table, column, definition string }{
	{"mcp_servers", "code_mode_enabled", "INTEGER NOT NULL DEFAULT 1 CHECK (code_mode_enabled IN (0, 1))"},
	{"mcp_tool_calls", "code_mode", "INTEGER NOT NULL DEFAULT 0"},
}

// repairCodeModeColumns is the Go migration
// "0039_repair_code_mode_columns.go". It adds each of codeModeColumns that is
// missing and leaves existing ones alone, so it does nothing on a correct
// database and completes a run that was interrupted between the two columns.
// SQLite has no ADD COLUMN IF NOT EXISTS, which is why this is not a SQL file.
func repairCodeModeColumns(ctx context.Context, runner migrationRunner, dialect Dialect, log *slog.Logger) error {
	for _, c := range codeModeColumns {
		var count int
		if err := runner.QueryRowContext(ctx, dialect.ColumnCount(), c.table, c.column).Scan(&count); err != nil {
			return fmt.Errorf("look up %s.%s: %w", c.table, c.column, err)
		}
		if count > 0 {
			continue
		}
		if _, err := runner.ExecContext(ctx, "ALTER TABLE "+c.table+" ADD COLUMN "+c.column+" "+c.definition); err != nil {
			return fmt.Errorf("add %s.%s: %w", c.table, c.column, err)
		}
		log.LogAttrs(ctx, slog.LevelInfo, "added missing column",
			slog.String("table", c.table), slog.String("column", c.column))
	}
	return nil
}
