package db

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// forEachEmptyDialect is forEachDialect with a database that has no schema yet.
func forEachEmptyDialect(t *testing.T, fn func(t *testing.T, d *DB)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		d, err := Open(context.Background(), config.DatabaseConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "voidllm.db")})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(func() { _ = d.Close() })
		fn(t, d)
	})
	dsn := postgresTestDSN()
	if dsn == "" {
		return
	}
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		fn(t, openEmptyPostgresDB(t, dsn))
	})
}

// createAsV006 builds the schema v0.0.6 left behind: migrations 0001 to 0003,
// which never changed, and 0004 as that release shipped it.
func createAsV006(t *testing.T, d *DB) {
	t.Helper()
	ctx := context.Background()
	mustExec(t, d, "CREATE TABLE schema_migrations (filename TEXT PRIMARY KEY, applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)")
	for _, name := range []string{"0001_initial_schema.up.sql", "0002_model_type.up.sql", "0003_model_deployments.up.sql"} {
		if err := applyMigration(ctx, d.SQL(), d.Dialect(), name); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	old, err := os.ReadFile("testdata/0004_mcp_gateway_v0.0.6.sql")
	if err != nil {
		t.Fatalf("read v0.0.6 migration: %v", err)
	}
	mustExec(t, d, string(old))
	mustExec(t, d, "INSERT INTO schema_migrations (filename) VALUES (?)", "0004_mcp_gateway.up.sql")
}

func insertOldMCPRows(t *testing.T, d *DB, suffix string) {
	t.Helper()
	mustExec(t, d, "INSERT INTO mcp_servers (id, name, alias, url) VALUES (?, ?, ?, ?)",
		"srv-"+suffix, "Server "+suffix, "alias-"+suffix, "http://mcp.example.com")
	mustExec(t, d, "INSERT INTO mcp_tool_calls (id, key_id, key_type, org_id, server_alias, tool_name) VALUES (?, ?, ?, ?, ?, ?)",
		"call-"+suffix, "key", "user_key", "org", "alias-"+suffix, "tool")
}

func hasColumn(t *testing.T, d *DB, table, column string) bool {
	t.Helper()
	var n int
	if err := d.SQL().QueryRowContext(context.Background(), d.Dialect().ColumnCount(), table, column).Scan(&n); err != nil {
		t.Fatalf("column count %s.%s: %v", table, column, err)
	}
	return n == 1
}

// columnShapes describes every column of the two repaired tables: type,
// nullability and default, keyed by table and column name.
func columnShapes(t *testing.T, d *DB) string {
	t.Helper()
	query := "SELECT name, type, CAST(\"notnull\" AS TEXT), COALESCE(dflt_value, '') FROM pragma_table_info(?) ORDER BY name"
	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		query = "SELECT column_name, data_type, is_nullable, COALESCE(column_default, '') FROM information_schema.columns " +
			"WHERE table_schema = current_schema() AND table_name = $1 ORDER BY column_name"
	}
	var out strings.Builder
	for _, table := range []string{"mcp_servers", "mcp_tool_calls"} {
		writeColumnShapes(t, d, &out, query, table)
	}
	return out.String()
}

func writeColumnShapes(t *testing.T, d *DB, out *strings.Builder, query, table string) {
	t.Helper()
	rows, err := d.SQL().QueryContext(context.Background(), query, table)
	if err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name, typ, null, def string
		if err := rows.Scan(&name, &typ, &null, &def); err != nil {
			t.Fatalf("scan column: %v", err)
		}
		fmt.Fprintf(out, "%s.%s %s %s %s\n", table, name, typ, null, def)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}
}

func TestRepairCodeModeColumns_DatabaseFromV006(t *testing.T) {
	t.Parallel()
	server, call := codeModeColumns[0], codeModeColumns[1]
	add := func(table, column, definition string) string {
		return "ALTER TABLE " + table + " ADD COLUMN " + column + " " + definition
	}
	for _, tc := range []struct {
		name string
		// before changes the v0.0.6 schema and its rows ahead of the upgrade.
		before       []string
		wantEnabled  int
		wantCodeMode int
	}{
		{name: "both missing", wantEnabled: 1},
		{
			name:   "only code_mode_enabled there",
			before: []string{add(server.table, server.column, server.definition), "UPDATE mcp_servers SET code_mode_enabled = 0"},
		},
		{
			name:         "only code_mode there",
			before:       []string{add(call.table, call.column, call.definition), "UPDATE mcp_tool_calls SET code_mode = 1"},
			wantEnabled:  1,
			wantCodeMode: 1,
		},
		{
			// SQLite takes this for the same column; PostgreSQL folds the
			// unquoted name to lower case.
			name: "added by hand in upper case",
			before: []string{
				add(server.table, "CODE_MODE_ENABLED", "INTEGER NOT NULL DEFAULT 1 CHECK (CODE_MODE_ENABLED IN (0, 1))"),
				add(call.table, "CODE_MODE", call.definition),
			},
			wantEnabled: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			forEachEmptyDialect(t, func(t *testing.T, d *DB) {
				ctx := context.Background()
				createAsV006(t, d)
				insertOldMCPRows(t, d, "old")
				if hasColumn(t, d, "mcp_servers", "code_mode_enabled") || hasColumn(t, d, "mcp_tool_calls", "code_mode") {
					t.Fatal("the v0.0.6 schema already has the columns")
				}
				for _, statement := range tc.before {
					mustExec(t, d, statement)
				}

				if err := RunMigrations(ctx, d.SQL(), d.Dialect(), slog.Default()); err != nil {
					t.Fatalf("RunMigrations: %v", err)
				}

				var alias string
				var enabled, codeMode int
				if err := d.SQL().QueryRowContext(ctx, "SELECT alias, code_mode_enabled FROM mcp_servers WHERE id = 'srv-old'").Scan(&alias, &enabled); err != nil {
					t.Fatalf("read server: %v", err)
				}
				if alias != "alias-old" || enabled != tc.wantEnabled {
					t.Errorf("server = %q, %d; want alias-old, %d", alias, enabled, tc.wantEnabled)
				}
				if err := d.SQL().QueryRowContext(ctx, "SELECT code_mode FROM mcp_tool_calls WHERE id = 'call-old'").Scan(&codeMode); err != nil {
					t.Fatalf("read tool call: %v", err)
				}
				if codeMode != tc.wantCodeMode {
					t.Errorf("code_mode = %d, want %d", codeMode, tc.wantCodeMode)
				}

				insertOldMCPRows(t, d, "new")
				if err := d.SQL().QueryRowContext(ctx, "SELECT code_mode_enabled FROM mcp_servers WHERE id = 'srv-new'").Scan(&enabled); err != nil {
					t.Fatalf("read new server: %v", err)
				}
				if enabled != 1 {
					t.Errorf("default code_mode_enabled = %d, want 1", enabled)
				}
				for _, bad := range []string{"2", "NULL"} {
					if _, err := d.SQL().ExecContext(ctx, "UPDATE mcp_servers SET code_mode_enabled = "+bad); err == nil {
						t.Errorf("code_mode_enabled = %s was accepted", bad)
					}
				}
				if _, err := d.SQL().ExecContext(ctx, "UPDATE mcp_tool_calls SET code_mode = NULL"); err == nil {
					t.Error("code_mode = NULL was accepted")
				}
			})
		})
	}
}

// TestRepairCodeModeColumns_Rerun checks that the migration changes neither the
// schema nor a row of a database that has the columns.
func TestRepairCodeModeColumns_Rerun(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		insertOldMCPRows(t, d, "kept")
		mustExec(t, d, "UPDATE mcp_servers SET code_mode_enabled = 0")
		mustExec(t, d, "UPDATE mcp_tool_calls SET code_mode = 1")
		shapes, rows := columnShapes(t, d), snapshotDB(t, d)

		const name = "0039_repair_code_mode_columns.go"
		assertRecorded := func() {
			t.Helper()
			applied, err := isMigrationApplied(ctx, d.SQL(), d.Dialect(), name)
			if err != nil {
				t.Fatalf("isMigrationApplied: %v", err)
			}
			if !applied {
				t.Fatalf("%s is not recorded", name)
			}
		}
		assertRecorded()
		mustExec(t, d, "DELETE FROM schema_migrations WHERE filename = ?", name)
		if err := RunMigrations(ctx, d.SQL(), d.Dialect(), slog.Default()); err != nil {
			t.Fatalf("RunMigrations: %v", err)
		}
		assertRecorded()

		if got := columnShapes(t, d); got != shapes {
			t.Errorf("schema changed:\n got %s\nwant %s", got, shapes)
		}
		diffSnapshots(t, rows, snapshotDB(t, d))
	})
}

// TestRepairCodeModeColumns_OtherSchema checks that complete tables of the same
// name in another PostgreSQL schema do not hide the missing columns.
func TestRepairCodeModeColumns_OtherSchema(t *testing.T) {
	t.Parallel()
	dsn := postgresTestDSN()
	if dsn == "" {
		t.Skip("VOIDLLM_TEST_POSTGRES_DSN not set")
	}
	openMigratedPostgresDB(t, dsn)
	d := openEmptyPostgresDB(t, dsn)
	createAsV006(t, d)
	if err := RunMigrations(context.Background(), d.SQL(), d.Dialect(), slog.Default()); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	for _, c := range codeModeColumns {
		if !hasColumn(t, d, c.table, c.column) {
			t.Errorf("%s.%s is missing", c.table, c.column)
		}
	}
}
