package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
)

// openSQLiteFile opens and migrates a SQLite database file in dir.
func openSQLiteFile(t *testing.T, name string) *db.DB {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, config.DatabaseConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), name)})
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.RunMigrations(ctx, d.SQL(), d.Dialect(), slog.Default()); err != nil {
		t.Fatalf("migrate %s: %v", name, err)
	}
	return d
}

// schemaTables returns every user table in the SQLite database, excluding the
// migration bookkeeping table and SQLite internals.
func schemaTables(t *testing.T, sqlDB *sql.DB) []string {
	t.Helper()
	rows, err := sqlDB.QueryContext(context.Background(),
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name != 'schema_migrations' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		tables = append(tables, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list tables: %v", err)
	}
	return tables
}

func TestMigrationOrder_CoversSchema(t *testing.T) {
	d := openSQLiteFile(t, "schema.db")
	got := schemaTables(t, d.SQL())
	want := slices.Clone(migrationOrder)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("migrationOrder does not match schema tables\nschema: %v\norder:  %v", got, want)
	}
}

func TestMigrationOrder_ForeignKeysFirst(t *testing.T) {
	d := openSQLiteFile(t, "fk.db")
	pos := make(map[string]int, len(migrationOrder))
	for i, tbl := range migrationOrder {
		pos[tbl] = i
	}
	for _, tbl := range migrationOrder {
		for _, target := range foreignKeyTargets(t, d.SQL(), tbl) {
			if target == tbl {
				continue
			}
			if pos[target] >= pos[tbl] {
				t.Errorf("%s references %s but is listed before it", tbl, target)
			}
		}
	}
}

// foreignKeyTargets returns the referenced table of every foreign key on table.
func foreignKeyTargets(t *testing.T, sqlDB *sql.DB, table string) []string {
	t.Helper()
	rows, err := sqlDB.QueryContext(context.Background(), "SELECT * FROM pragma_foreign_key_list('"+table+"')")
	if err != nil {
		t.Fatalf("foreign_key_list %s: %v", table, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatalf("columns: %v", err)
	}
	var targets []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatalf("scan fk: %v", err)
		}
		for i, c := range cols {
			if c == "table" {
				targets = append(targets, fmt.Sprint(vals[i]))
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("fk rows: %v", err)
	}
	return targets
}

// tableColumn describes one column as reported by PRAGMA table_info.
type tableColumn struct {
	name, typ string
}

// seedTable inserts one row into table, filling every column. Primary keys get
// "<table>-1", foreign keys point at the parent's seeded row, and remaining
// columns get a type-appropriate value. Timestamps on the tables that
// migration normalizes are seeded in a non-canonical shape on purpose.
func seedTable(t *testing.T, sqlDB *sql.DB, table string) {
	t.Helper()
	ctx := context.Background()

	fkCols := map[string]string{}
	fr, err := sqlDB.QueryContext(ctx, "SELECT \"from\", \"table\" FROM pragma_foreign_key_list('"+table+"')")
	if err != nil {
		t.Fatalf("fk list %s: %v", table, err)
	}
	for fr.Next() {
		var from, parent string
		if err := fr.Scan(&from, &parent); err != nil {
			t.Fatalf("scan fk %s: %v", table, err)
		}
		fkCols[from] = parent
	}
	if err := fr.Err(); err != nil {
		t.Fatalf("fk rows %s: %v", table, err)
	}
	fr.Close()

	var cols []tableColumn
	cr, err := sqlDB.QueryContext(ctx, "SELECT name, type FROM pragma_table_info('"+table+"')")
	if err != nil {
		t.Fatalf("table_info %s: %v", table, err)
	}
	for cr.Next() {
		var c tableColumn
		if err := cr.Scan(&c.name, &c.typ); err != nil {
			t.Fatalf("scan column %s: %v", table, err)
		}
		cols = append(cols, c)
	}
	if err := cr.Err(); err != nil {
		t.Fatalf("column rows %s: %v", table, err)
	}
	cr.Close()

	names := make([]string, len(cols))
	marks := make([]string, len(cols))
	args := make([]any, len(cols))
	for i, c := range cols {
		names[i] = `"` + c.name + `"`
		marks[i] = "?"
		switch {
		case c.name == "id" || (table == "settings" && c.name == "key"):
			args[i] = table + "-1"
		case fkCols[c.name] != "":
			args[i] = fkCols[c.name] + "-1"
		case table == "api_keys" && c.name == "expires_at",
			(table == "usage_events" || table == "mcp_tool_calls") && c.name == "created_at":
			args[i] = "2026-01-02 03:04:05"
		case c.name == "kind":
			args[i] = "webhook"
		case strings.HasSuffix(c.name, "_at"):
			args[i] = "2026-01-02T03:04:05Z"
		case strings.EqualFold(c.typ, "INTEGER"):
			args[i] = 1
		case strings.EqualFold(c.typ, "REAL"):
			args[i] = 1.5
		default:
			args[i] = table + "." + c.name
		}
	}
	if table == "settings" {
		for i, c := range cols {
			if c.name == "key" {
				args[i] = "instance_id"
			}
			if c.name == "value" {
				args[i] = "instance-abc"
			}
		}
	}
	stmt := "INSERT INTO " + table + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(marks, ", ") + ")"
	if _, err := sqlDB.ExecContext(ctx, stmt, args...); err != nil {
		t.Fatalf("seed %s: %v", table, err)
	}
}

func rowCount(t *testing.T, sqlDB *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := sqlDB.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func scalar(t *testing.T, sqlDB *sql.DB, query string) string {
	t.Helper()
	var s string
	if err := sqlDB.QueryRowContext(context.Background(), query).Scan(&s); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return s
}

func TestMigrateTable_CopiesEveryTable(t *testing.T) {
	ctx := context.Background()
	src := openSQLiteFile(t, "src.db")
	dst := openSQLiteFile(t, "dst.db")

	if _, err := src.SQL().ExecContext(ctx, "DELETE FROM settings"); err != nil {
		t.Fatalf("clear seeded settings: %v", err)
	}
	for _, table := range migrationOrder {
		seedTable(t, src.SQL(), table)
	}

	// Mirror runMigrate: clear the target, copy in order, then normalize.
	for i := len(migrationOrder) - 1; i >= 0; i-- {
		if _, err := dst.SQL().ExecContext(ctx, "DELETE FROM "+migrationOrder[i]); err != nil {
			t.Fatalf("clear %s: %v", migrationOrder[i], err)
		}
	}
	for _, table := range migrationOrder {
		n, err := migrateTable(ctx, src, dst, table, false)
		if err != nil {
			t.Fatalf("migrateTable %s: %v", table, err)
		}
		if n != 1 {
			t.Errorf("migrateTable %s copied %d rows, want 1", table, n)
		}
	}
	if err := db.NormalizeEventTimestamps(ctx, dst.SQL(), dst.Dialect(), slog.Default()); err != nil {
		t.Fatalf("normalize: %v", err)
	}

	for _, table := range schemaTables(t, src.SQL()) {
		if got, want := rowCount(t, dst.SQL(), table), rowCount(t, src.SQL(), table); got != want {
			t.Errorf("%s: target has %d rows, source %d", table, got, want)
		}
	}

	if got := scalar(t, dst.SQL(), "SELECT value FROM settings WHERE key = 'instance_id'"); got != "instance-abc" {
		t.Errorf("settings instance_id = %q, want instance-abc", got)
	}
	if got := scalar(t, dst.SQL(), "SELECT auth_token_enc FROM mcp_servers"); got != "mcp_servers.auth_token_enc" {
		t.Errorf("mcp_servers.auth_token_enc = %q, want it copied unchanged", got)
	}
	if got := scalar(t, dst.SQL(), "SELECT url_enc FROM budget_alert_channels"); got != "budget_alert_channels.url_enc" {
		t.Errorf("budget_alert_channels.url_enc = %q, want it copied unchanged", got)
	}
	if got := scalar(t, dst.SQL(), "SELECT lease_owner FROM budget_alert_events"); got != "budget_alert_events.lease_owner" {
		t.Errorf("budget_alert_events.lease_owner = %q, want it copied unchanged", got)
	}
	for _, q := range []string{
		"SELECT created_at FROM usage_events",
		"SELECT created_at FROM mcp_tool_calls",
		"SELECT expires_at FROM api_keys",
	} {
		if got := scalar(t, dst.SQL(), q); got != "2026-01-02T03:04:05Z" {
			t.Errorf("%s = %q, want canonical timestamp", q, got)
		}
	}
}

func TestMigrateTable_SQLiteToPostgres(t *testing.T) {
	dsn := os.Getenv("VOIDLLM_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("VOIDLLM_TEST_POSTGRES_DSN not set")
	}
	ctx := context.Background()
	src := openSQLiteFile(t, "src.db")
	dst, err := db.Open(ctx, config.DatabaseConfig{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() { _ = dst.Close() })
	if err := db.RunMigrations(ctx, dst.SQL(), dst.Dialect(), slog.Default()); err != nil {
		t.Fatalf("migrate postgres: %v", err)
	}

	if _, err := src.SQL().ExecContext(ctx, "DELETE FROM settings"); err != nil {
		t.Fatalf("clear seeded settings: %v", err)
	}
	for _, table := range migrationOrder {
		seedTable(t, src.SQL(), table)
	}
	for i := len(migrationOrder) - 1; i >= 0; i-- {
		if _, err := dst.SQL().ExecContext(ctx, "DELETE FROM "+migrationOrder[i]); err != nil {
			t.Fatalf("clear %s: %v", migrationOrder[i], err)
		}
	}
	for _, table := range migrationOrder {
		if _, err := migrateTable(ctx, src, dst, table, false); err != nil {
			t.Fatalf("migrateTable %s: %v", table, err)
		}
		if got, want := rowCount(t, dst.SQL(), table), rowCount(t, src.SQL(), table); got != want {
			t.Errorf("%s: target has %d rows, source %d", table, got, want)
		}
	}
}
