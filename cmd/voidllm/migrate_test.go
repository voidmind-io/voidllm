package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/dbtest"
)

// openSQLiteFile places a migrated copy of the database in a temporary
// directory under name and opens it.
func openSQLiteFile(t *testing.T, name string) *db.DB {
	t.Helper()
	return openSQLiteAt(t, filepath.Join(t.TempDir(), name))
}

// openSQLiteAt creates a migrated SQLite database at path and opens it.
func openSQLiteAt(t *testing.T, path string) *db.DB {
	t.Helper()
	dbtest.Write(t, path)
	d, err := db.Open(context.Background(), config.DatabaseConfig{Driver: "sqlite", DSN: path})
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = d.Close() })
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
	t.Cleanup(func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close table list rows: %v", err)
		}
	})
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
				if _, ok := selfReferencingColumns[tbl]; !ok {
					t.Errorf("%s references itself but is missing from selfReferencingColumns", tbl)
				}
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
	t.Cleanup(func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close foreign key rows %s: %v", table, err)
		}
	})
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
	required  bool
}

// seedTable inserts one row into table, filling every column. Primary keys get
// "<table>-1", foreign keys point at the parent's seeded row, and remaining
// columns get a type-appropriate value. With minimal set, only NOT NULL
// columns without a default are filled, leaving the rest NULL or defaulted.
// Timestamps on the tables that
// migration normalizes are seeded in a non-canonical shape on purpose.
func seedTable(t *testing.T, sqlDB *sql.DB, table string, minimal bool) {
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
	if err := fr.Close(); err != nil {
		t.Fatalf("close fk rows %s: %v", table, err)
	}

	var cols []tableColumn
	cr, err := sqlDB.QueryContext(ctx, "SELECT name, type, \"notnull\" = 1 AND dflt_value IS NULL FROM pragma_table_info('"+table+"')")
	if err != nil {
		t.Fatalf("table_info %s: %v", table, err)
	}
	for cr.Next() {
		var c tableColumn
		if err := cr.Scan(&c.name, &c.typ, &c.required); err != nil {
			t.Fatalf("scan column %s: %v", table, err)
		}
		cols = append(cols, c)
	}
	if err := cr.Err(); err != nil {
		t.Fatalf("column rows %s: %v", table, err)
	}
	if err := cr.Close(); err != nil {
		t.Fatalf("close column rows %s: %v", table, err)
	}

	if minimal {
		cols = slices.DeleteFunc(cols, func(c tableColumn) bool { return !c.required && c.name != "id" })
	}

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
		case table == "output_schemas" && c.name == "inferred_at":
			args[i] = "2026-01-02 03:04:05.123456+00"
		case c.name == "kind":
			args[i] = "webhook"
		case table == "pii_policies" && c.name == "scope":
			args[i] = "team"
		case table == "users" && c.name == "theme":
			args[i] = "dark"
		case strings.HasSuffix(c.name, "_at"):
			args[i] = "2026-01-02T03:04:05Z"
		case strings.Contains(strings.ToUpper(c.typ), "INT"):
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
		seedTable(t, src.SQL(), table, false)
	}

	copyAllTables(t, src, dst)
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
		"SELECT inferred_at FROM output_schemas",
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
	dst := openFreshPostgres(t, dsn)
	src := openSQLiteFile(t, "src.db")

	if _, err := src.SQL().ExecContext(ctx, "DELETE FROM settings"); err != nil {
		t.Fatalf("clear seeded settings: %v", err)
	}
	for _, table := range migrationOrder {
		seedTable(t, src.SQL(), table, false)
	}
	copyAllTables(t, src, dst)
	for _, table := range migrationOrder {
		if got, want := rowCount(t, dst.SQL(), table), rowCount(t, src.SQL(), table); got != want {
			t.Errorf("%s: target has %d rows, source %d", table, got, want)
		}
	}
	if got := scalar(t, dst.SQL(), "SELECT inferred_at FROM output_schemas"); got != "2026-01-02T03:04:05Z" {
		t.Errorf("output_schemas.inferred_at = %q, want canonical timestamp", got)
	}
}

// openFreshPostgres creates a uniquely named schema on the server at dsn,
// opens a migrated pool scoped to it, and drops the schema on cleanup. The
// default schema is never touched.
func openFreshPostgres(t *testing.T, dsn string) *db.DB {
	t.Helper()
	ctx := context.Background()
	admin, err := db.Open(ctx, config.DatabaseConfig{Driver: "postgres", DSN: dsn, MaxOpenConns: 1, MaxIdleConns: 1})
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("random schema name: %v", err)
	}
	schema := "vlmig_" + hex.EncodeToString(buf)
	if _, err := admin.SQL().ExecContext(ctx, `CREATE SCHEMA "`+schema+`"`); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.SQL().ExecContext(context.Background(), `DROP SCHEMA IF EXISTS "`+schema+`" CASCADE`); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
	})

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()

	d, err := db.Open(ctx, config.DatabaseConfig{Driver: "postgres", DSN: u.String(), MaxOpenConns: 4, MaxIdleConns: 2})
	if err != nil {
		t.Fatalf("open scoped postgres: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.RunMigrations(ctx, d.SQL(), d.Dialect(), slog.Default()); err != nil {
		t.Fatalf("migrate postgres: %v", err)
	}
	return d
}

// copyAllTables mirrors the data phase of runMigrate: clear the target, copy
// every table in order, then normalize timestamps.
func copyAllTables(t *testing.T, src, dst *db.DB) {
	t.Helper()
	ctx := context.Background()
	if err := clearTarget(ctx, dst); err != nil {
		t.Fatalf("clearTarget: %v", err)
	}
	for _, table := range migrationOrder {
		if _, err := migrateTable(ctx, src, dst, table, false); err != nil {
			t.Fatalf("migrateTable %s: %v", table, err)
		}
	}
	if err := db.NormalizeEventTimestamps(ctx, dst.SQL(), dst.Dialect(), slog.Default()); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if err := db.NormalizeRetentionTimestamps(ctx, dst.SQL(), dst.Dialect(), slog.Default()); err != nil {
		t.Fatalf("normalize retention: %v", err)
	}
}

func TestMigrateTable_MultiBatchTimestampReformat(t *testing.T) {
	ctx := context.Background()
	src := openSQLiteFile(t, "ts-src.db")
	dst := openSQLiteFile(t, "ts-dst.db")

	const n = 160
	shapes := []string{
		"2026-01-02 03:04:05",
		"2026-01-02 03:04:05.123456+00",
		"2026-01-02T03:04:05Z",
		"2026-01-02T04:04:05+01:00",
	}
	for i := 0; i < n; i++ {
		if _, err := src.SQL().ExecContext(ctx,
			`INSERT INTO mcp_tool_calls (id, key_id, key_type, org_id, server_alias, tool_name, created_at)
			 VALUES (?, 'k', 'user_key', 'o', 'a', 't', ?)`,
			fmt.Sprintf("c-%03d", i), shapes[i%len(shapes)]); err != nil {
			t.Fatalf("insert call %d: %v", i, err)
		}
	}
	if got, err := migrateTable(ctx, src, dst, "mcp_tool_calls", false); err != nil || got != n {
		t.Fatalf("migrateTable = %d, %v; want %d, nil", got, err, n)
	}
	if got := scalar(t, dst.SQL(), "SELECT COUNT(*) FROM mcp_tool_calls WHERE created_at = '2026-01-02T03:04:05Z'"); got != fmt.Sprint(n) {
		t.Errorf("canonical rows = %s, want %d", got, n)
	}
}

func TestMigrateTable_NullHeavyAndSoftDeletedMCPServer(t *testing.T) {
	ctx := context.Background()
	src := openSQLiteFile(t, "null-src.db")
	dst := openSQLiteFile(t, "null-dst.db")

	seedTable(t, src.SQL(), "mcp_servers", true)
	if _, err := src.SQL().ExecContext(ctx,
		`INSERT INTO mcp_servers (id, name, alias, url, deleted_at) VALUES ('del-1', 'gone:deleted:del-1', 'gone:deleted:del-1', 'http://x', '2026-01-02T03:04:05Z')`); err != nil {
		t.Fatalf("insert soft-deleted server: %v", err)
	}
	if got, err := migrateTable(ctx, src, dst, "mcp_servers", false); err != nil || got != 2 {
		t.Fatalf("migrateTable = %d, %v; want 2, nil", got, err)
	}
	if got := scalar(t, dst.SQL(), "SELECT COUNT(*) FROM mcp_servers WHERE auth_token_enc IS NULL AND org_id IS NULL AND team_id IS NULL AND deleted_at IS NULL"); got != "1" {
		t.Errorf("rows with NULL columns preserved = %s, want 1", got)
	}
	if got := scalar(t, dst.SQL(), "SELECT name FROM mcp_servers WHERE id = 'del-1'"); got != "gone:deleted:del-1" {
		t.Errorf("soft-deleted name = %q, want tombstone suffix kept", got)
	}
	if got := scalar(t, dst.SQL(), "SELECT deleted_at FROM mcp_servers WHERE id = 'del-1'"); got != "2026-01-02T03:04:05Z" {
		t.Errorf("deleted_at = %q, want it kept", got)
	}
}

// prepareSQLitePair creates a migrated source and target database file, lets
// mutate adjust them, closes both, and returns their paths.
func prepareSQLitePair(t *testing.T, mutate func(src, dst *db.DB)) (srcPath, dstPath string) {
	t.Helper()
	dir := t.TempDir()
	srcPath = filepath.Join(dir, "src.db")
	dstPath = filepath.Join(dir, "dst.db")
	src := openSQLiteAt(t, srcPath)
	dst := openSQLiteAt(t, dstPath)
	seedTable(t, dst.SQL(), "users", false)
	if mutate != nil {
		mutate(src, dst)
	}
	if err := src.Close(); err != nil {
		t.Fatalf("close source: %v", err)
	}
	if err := dst.Close(); err != nil {
		t.Fatalf("close target: %v", err)
	}
	return srcPath, dstPath
}

// targetUsers counts the users row of a closed SQLite target.
func targetUsers(t *testing.T, path string) int {
	t.Helper()
	d, err := db.Open(context.Background(), config.DatabaseConfig{Driver: "sqlite", DSN: path})
	if err != nil {
		t.Fatalf("reopen target: %v", err)
	}
	n := rowCount(t, d.SQL(), "users")
	if err := d.Close(); err != nil {
		t.Errorf("close target: %v", err)
	}
	return n
}

func mustExec(t *testing.T, d *db.DB, query string) {
	t.Helper()
	if _, err := d.SQL().ExecContext(context.Background(), query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func TestMigrateDSNs_RefusesMismatchedSourceBeforeTouchingTarget(t *testing.T) {
	names, err := db.MigrationNames()
	if err != nil {
		t.Fatalf("MigrationNames: %v", err)
	}
	cases := map[string]string{
		"older": "DELETE FROM schema_migrations WHERE filename = '" + names[len(names)-1] + "'",
		"newer": "INSERT INTO schema_migrations (filename) VALUES ('9999_future.up.sql')",
	}
	for name, mutation := range cases {
		t.Run(name, func(t *testing.T) {
			src, dst := prepareSQLitePair(t, func(src, _ *db.DB) { mustExec(t, src, mutation) })
			err := migrateDSNs(context.Background(), src, dst, false, false)
			if err == nil || !strings.Contains(err.Error(), "source check failed") {
				t.Fatalf("migrateDSNs error = %v, want source check failure", err)
			}
			if got := targetUsers(t, dst); got != 1 {
				t.Errorf("target users = %d, want 1 (target must be untouched)", got)
			}
		})
	}
}

func TestMigrateDSNs_DryRunNeverCreatesTarget(t *testing.T) {
	src, _ := prepareSQLitePair(t, nil)
	target := filepath.Join(t.TempDir(), "never.db")
	if err := migrateDSNs(context.Background(), src, target, true, false); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("dry run left a target file behind (stat err = %v)", err)
	}
}

func TestMigrateDSNs_InstanceIDGuard(t *testing.T) {
	setID := "INSERT OR REPLACE INTO settings (key, value) VALUES ('instance_id', 'same-id')"
	src, dst := prepareSQLitePair(t, func(src, dst *db.DB) {
		mustExec(t, src, setID)
		mustExec(t, dst, setID)
	})
	err := migrateDSNs(context.Background(), src, dst, false, false)
	if err == nil || !strings.Contains(err.Error(), "same database as the source or a copy of it") {
		t.Fatalf("migrateDSNs error = %v, want instance id refusal", err)
	}
	if got := targetUsers(t, dst); got != 1 {
		t.Errorf("target users = %d, want 1 after refusal", got)
	}
	if err := migrateDSNs(context.Background(), src, dst, false, true); err != nil {
		t.Fatalf("migrateDSNs with force: %v", err)
	}
	if got := targetUsers(t, dst); got != 0 {
		t.Errorf("target users = %d, want 0 after forced overwrite with empty source", got)
	}
}

func TestMigrateDSNs_RefusesColumnDrift(t *testing.T) {
	src, dst := prepareSQLitePair(t, func(_, dst *db.DB) {
		mustExec(t, dst, "ALTER TABLE teams ADD COLUMN surprise TEXT")
	})
	err := migrateDSNs(context.Background(), src, dst, false, false)
	if err == nil || !strings.Contains(err.Error(), "column mismatch in teams") || !strings.Contains(err.Error(), "surprise") {
		t.Fatalf("migrateDSNs error = %v, want column mismatch naming teams and surprise", err)
	}
	if got := targetUsers(t, dst); got != 1 {
		t.Errorf("target users = %d, want 1 (nothing cleared)", got)
	}
}

func TestMigrateDSNs_RefusesHardLinkAndURIAlias(t *testing.T) {
	src, _ := prepareSQLitePair(t, nil)
	link := filepath.Join(t.TempDir(), "hard.db")
	if err := os.Link(src, link); err != nil {
		t.Skipf("hard links unsupported: %v", err)
	}
	for name, target := range map[string]string{
		"hard link": link,
		"file URI":  "file:" + src + "?cache=shared#frag",
	} {
		err := migrateDSNs(context.Background(), src, target, false, false)
		if err == nil || !strings.Contains(err.Error(), "same database") {
			t.Errorf("%s: migrateDSNs error = %v, want same database refusal", name, err)
		}
	}
}

func TestSameDatabase(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.db")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	link := filepath.Join(dir, "link.db")
	if err := os.Symlink(file, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	tests := []struct {
		name           string
		sd, ss, dd, ds string
		want           bool
	}{
		{"same path", "sqlite", file, "sqlite", file, true},
		{"symlink", "sqlite", file, "sqlite", link, true},
		{"unclean path", "sqlite", file, "sqlite", dir + "/./a.db", true},
		{"other file", "sqlite", file, "sqlite", filepath.Join(dir, "b.db"), false},
		{"pg same, other password", "postgres", "postgres://u:p1@Host/db", "postgres", "postgres://u:p2@host:5432/db", true},
		{"pg other db", "postgres", "postgres://u@h/db1", "postgres", "postgres://u@h/db2", false},
		{"pg other schema", "postgres", "postgres://u@h/db?search_path=a", "postgres", "postgres://u@h/db?search_path=b", false},
		{"different drivers", "sqlite", file, "postgres", "postgres://u@h/db", false},
	}
	for _, tc := range tests {
		if got := sameDatabase(tc.sd, tc.ss, tc.dd, tc.ds); got != tc.want {
			t.Errorf("%s: sameDatabase = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMigrateTable_ModelFallbackChainAcrossBatches(t *testing.T) {
	ctx := context.Background()
	src := openSQLiteFile(t, "chain-src.db")
	dst := openSQLiteFile(t, "chain-dst.db")

	// Each model falls back to the next one, and ids sort so that a child is
	// read before its target. 200 rows span several insert batches.
	const n = 200
	if _, err := src.SQL().ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatalf("disable fk: %v", err)
	}
	seedTable(t, src.SQL(), "users", false)
	seedTable(t, src.SQL(), "models", false)
	if _, err := migrateTable(ctx, src, dst, "users", false); err != nil {
		t.Fatalf("migrateTable users: %v", err)
	}
	if _, err := src.SQL().ExecContext(ctx, "UPDATE models SET fallback_model_id = NULL"); err != nil {
		t.Fatalf("clear fallback: %v", err)
	}
	for i := 0; i < n; i++ {
		if _, err := src.SQL().ExecContext(ctx,
			`INSERT INTO models (id, name, provider, base_url, created_at, updated_at, fallback_model_id)
			 SELECT ?, ?, provider, base_url, created_at, updated_at, ? FROM models WHERE id = 'models-1'`,
			fmt.Sprintf("m-%03d", i), fmt.Sprintf("chain-%03d", i), fmt.Sprintf("m-%03d", i+1)); err != nil {
			t.Fatalf("insert chain model %d: %v", i, err)
		}
	}
	if _, err := src.SQL().ExecContext(ctx, "UPDATE models SET fallback_model_id = NULL WHERE id = ?", fmt.Sprintf("m-%03d", n-1)); err != nil {
		t.Fatalf("end chain: %v", err)
	}
	if _, err := src.SQL().ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		t.Fatalf("enable fk: %v", err)
	}

	if _, err := migrateTable(ctx, src, dst, "models", false); err != nil {
		t.Fatalf("migrateTable models: %v", err)
	}
	if got := rowCount(t, dst.SQL(), "models"); got != n+1 {
		t.Fatalf("models rows = %d, want %d", got, n+1)
	}
	if got := scalar(t, dst.SQL(), "SELECT COUNT(*) FROM models WHERE fallback_model_id IS NOT NULL"); got != fmt.Sprint(n-1) {
		t.Errorf("fallback links = %s, want %d", got, n-1)
	}
	if got := scalar(t, dst.SQL(), "SELECT fallback_model_id FROM models WHERE id = 'm-000'"); got != "m-001" {
		t.Errorf("m-000 fallback = %q, want m-001", got)
	}
}

// TestMigrate_CanonicalizesRetentionColumns verifies the copy leaves
// audit_logs.timestamp and budget_alert_events.window_start canonical on the
// target, and resolves two spellings of the same alert window instead of
// failing on the UNIQUE key.
func TestMigrate_CanonicalizesRetentionColumns(t *testing.T) {
	ctx := context.Background()
	src := openSQLiteFile(t, "ret-src.db")
	dst := openSQLiteFile(t, "ret-dst.db")

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := src.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("seed %q: %v", query, err)
		}
	}
	exec(`INSERT INTO audit_logs (id, timestamp, action, resource_type) VALUES ('a1', '2026-01-02 03:04:05', 'x', 'r')`)
	alert := `INSERT INTO budget_alert_events (id, org_id, channel_id, scope, scope_id, metric, budget_window, window_start, threshold)
		VALUES (?, 'o', 'c', 's', 'sid', 'm', 'w', ?, 80)`
	exec(alert, "b-canonical", "2026-01-02T00:00:00Z")
	exec(alert, "b-legacy-dup", "2026-01-02 00:00:00")
	exec(`INSERT INTO budget_alert_events (id, org_id, channel_id, scope, scope_id, metric, budget_window, window_start, threshold)
		VALUES ('b-legacy', 'o', 'c', 's', 'sid', 'm', 'w', '2026-01-03 00:00:00', 80)`)

	for _, table := range []string{"audit_logs", "budget_alert_events"} {
		if _, err := migrateTable(ctx, src, dst, table, false); err != nil {
			t.Fatalf("migrateTable %s: %v", table, err)
		}
	}
	if err := db.NormalizeRetentionTimestamps(ctx, dst.SQL(), dst.Dialect(), slog.Default()); err != nil {
		t.Fatalf("NormalizeRetentionTimestamps: %v", err)
	}

	if got := scalar(t, dst.SQL(), "SELECT timestamp FROM audit_logs WHERE id = 'a1'"); got != "2026-01-02T03:04:05Z" {
		t.Errorf("audit timestamp = %q, want canonical", got)
	}
	if got := scalar(t, dst.SQL(), "SELECT COUNT(*) FROM budget_alert_events"); got != "2" {
		t.Errorf("budget alert rows = %s, want 2 (duplicate spelling removed)", got)
	}
	if got := scalar(t, dst.SQL(), "SELECT window_start FROM budget_alert_events WHERE id = 'b-legacy'"); got != "2026-01-03T00:00:00Z" {
		t.Errorf("legacy window_start = %q, want canonical", got)
	}
	if got := scalar(t, dst.SQL(), "SELECT COUNT(*) FROM budget_alert_events WHERE id = 'b-legacy-dup'"); got != "0" {
		t.Errorf("non-canonical duplicate still present")
	}
}
