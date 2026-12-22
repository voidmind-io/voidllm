package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
)

// migrationOrder lists tables in foreign-key-safe order so that referenced
// tables are cleared and populated before the tables that reference them.
// Every table created by the schema migrations must appear here; the test in
// migrate_test.go fails when a table is missing or listed before a table it
// references. These names are hardcoded constants that match the schema
// exactly. They are never derived from user input, so direct string
// interpolation into SQL is safe.
var migrationOrder = []string{
	"settings",
	"users",
	"organizations",
	"org_memberships",
	"teams",
	"team_memberships",
	"service_accounts",
	"models",
	"model_deployments",
	"api_keys",
	"model_aliases",
	"org_model_access",
	"team_model_access",
	"key_model_access",
	"invite_tokens",
	"org_sso_config",
	"mcp_servers",
	"org_mcp_access",
	"team_mcp_access",
	"key_mcp_access",
	"mcp_tool_blocklist",
	"mcp_server_tools",
	"output_schemas",
	"mcp_user_tokens",
	"mcp_oauth_states",
	"mcp_oauth_clients",
	"budget_alert_channels",
	"budget_alert_events",
	"pii_policies",
	"audit_logs",
	"usage_events",
	"usage_hourly",
	"pii_usage_hourly",
	"mcp_tool_calls",
}

// selfReferencingColumns maps tables with a foreign key to their own primary
// key to that column. migrateTable copies these as NULL and restores them after
// every row is inserted.
var selfReferencingColumns = map[string]string{
	"models": "fallback_model_id",
}

// timestampColumns lists, per table, the TEXT timestamp columns that are
// reformatted into the canonical layout while copying, because source and
// target dialects render CURRENT_TIMESTAMP differently and readers parse
// these columns strictly.
var timestampColumns = map[string][]string{
	"usage_events":   {"created_at"},
	"mcp_tool_calls": {"created_at"},
	"output_schemas": {"inferred_at"},

	"mcp_user_tokens":   {"expires_at", "created_at", "updated_at", "refresh_lease_until"},
	"mcp_oauth_states":  {"created_at", "expires_at", "used_at"},
	"mcp_oauth_clients": {"created_at"},
}

// runMigrate is the entry point for the "migrate" subcommand. It validates
// the source, then opens the target, applies schema migrations to it, clears
// all target tables in reverse FK order and copies all rows from each table in
// migrationOrder. A --dry-run flag counts source rows without opening or
// writing the target at all.
func runMigrate(args []string) {
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	fromDSN := fs.String("from", "", "Source database DSN (e.g., /data/voidllm.db or postgres://...)")
	toDSN := fs.String("to", "", "Target database DSN")
	dryRun := fs.Bool("dry-run", false, "Count rows only, don't write")
	force := fs.Bool("force", false, "Overwrite a target that already holds the same instance id as the source")
	fs.Parse(args) //nolint:errcheck // ExitOnError handles the error

	if *fromDSN == "" || *toDSN == "" {
		fmt.Println("Usage: voidllm migrate --from <source-dsn> --to <target-dsn> [--dry-run] [--force]")
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  voidllm migrate --from /data/voidllm.db --to postgres://user:pass@host:5432/voidllm")
		fmt.Println("  voidllm migrate --from postgres://... --to /data/backup.db")
		fmt.Println("  voidllm migrate --from /data/voidllm.db --to /data/copy.db --dry-run")
		os.Exit(1)
	}

	if err := migrateDSNs(context.Background(), *fromDSN, *toDSN, *dryRun, *force); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

// sourceInfo carries what the source checks learned and the copy phase needs.
type sourceInfo struct {
	hasLicense bool
	instanceID string
	columns    map[string][]string
}

// migrateDSNs runs a complete migration between two DSNs. The source is
// opened and fully validated first; the target is opened only afterwards and,
// in dry-run mode, never. It prints progress to stdout and returns the first
// error.
func migrateDSNs(ctx context.Context, fromDSN, toDSN string, dryRun, force bool) error {
	srcDriver := detectDriver(fromDSN)
	dstDriver := detectDriver(toDSN)
	srcDSN := cleanDSN(fromDSN)
	dstDSN := cleanDSN(toDSN)

	fmt.Println("VoidLLM Database Migration")
	fmt.Printf("  Source: %s (%s)\n", redactDSN(srcDSN), srcDriver)
	fmt.Printf("  Target: %s (%s)\n", redactDSN(dstDSN), dstDriver)
	if dryRun {
		fmt.Println("  Mode:   DRY RUN (no writes)")
	}
	fmt.Println()

	if sameDatabase(srcDriver, srcDSN, dstDriver, dstDSN) {
		return errors.New("source and target are the same database; refusing to continue")
	}
	if srcDriver == "sqlite" {
		if path, ok := db.SQLiteFilePath(srcDSN); ok {
			if _, err := os.Stat(path); err != nil {
				return fmt.Errorf("failed to open source: %w", err)
			}
		}
	}

	srcDB, err := db.Open(ctx, config.DatabaseConfig{Driver: srcDriver, DSN: srcDSN})
	if err != nil {
		return fmt.Errorf("failed to open source: %w", err)
	}
	defer srcDB.Close()

	info, err := checkSource(ctx, srcDB)
	if err != nil {
		return fmt.Errorf("source check failed: %w", err)
	}

	if dryRun {
		return copyTables(ctx, srcDB, nil, true)
	}

	dstDB, err := db.Open(ctx, config.DatabaseConfig{Driver: dstDriver, DSN: dstDSN})
	if err != nil {
		return fmt.Errorf("failed to open target: %w", err)
	}
	defer dstDB.Close()

	fmt.Print("Running schema migrations on target... ")
	if err := db.RunMigrations(ctx, dstDB.SQL(), dstDB.Dialect(), slog.Default()); err != nil {
		return fmt.Errorf("failed: %w", err)
	}
	fmt.Println("done")

	if err := checkTarget(ctx, dstDB, info, force); err != nil {
		return fmt.Errorf("target check failed: %w", err)
	}

	fmt.Print("Clearing target tables... ")
	if err := clearTarget(ctx, dstDB); err != nil {
		return fmt.Errorf("failed: %w", err)
	}
	fmt.Println("done")

	if err := copyTables(ctx, srcDB, dstDB, false); err != nil {
		return err
	}

	fmt.Println()
	fmt.Println("All encrypted columns (upstream keys, MCP tokens and OAuth secrets, alert URLs and")
	fmt.Println("signing secrets) were copied as stored. The new instance must use the same encryption")
	fmt.Println("key: settings.encryption_key from the YAML, or VOIDLLM_ENCRYPTION_KEY when that is unset.")
	if info.hasLicense {
		fmt.Println("The settings table, including the cached licence and the instance id, was copied too.")
		fmt.Println("Stop the old instance before starting one on the new database.")
	}
	fmt.Printf("To switch, set database.driver to %q and database.dsn to the target DSN in your config.\n", dstDriver)
	return nil
}

// checkSource runs every read-only check against the source and collects what
// the copy needs: schema ledger, countable tables, licence and instance id,
// and the column set of every table.
func checkSource(ctx context.Context, src *db.DB) (*sourceInfo, error) {
	if err := checkSourceSchema(ctx, src); err != nil {
		return nil, err
	}
	if err := checkSourceRows(ctx, src); err != nil {
		return nil, err
	}
	info := &sourceInfo{columns: make(map[string][]string, len(migrationOrder))}
	var err error
	if info.hasLicense, err = sourceHasLicense(ctx, src); err != nil {
		return nil, err
	}
	if info.instanceID, err = settingValue(ctx, src, "instance_id"); err != nil {
		return nil, err
	}
	for _, table := range migrationOrder {
		cols, err := tableColumns(ctx, src, table)
		if err != nil {
			return nil, fmt.Errorf("read source columns of %s: %w", table, err)
		}
		info.columns[table] = cols
	}
	return info, nil
}

// checkTarget runs after the target schema is migrated and before anything is
// deleted. It refuses a target whose column sets differ from the source, and a
// target that already holds the source's instance id (the same database
// reached through another name, or a copy of it) unless force is set.
func checkTarget(ctx context.Context, dst *db.DB, info *sourceInfo, force bool) error {
	for _, table := range migrationOrder {
		cols, err := tableColumns(ctx, dst, table)
		if err != nil {
			return fmt.Errorf("read target columns of %s: %w", table, err)
		}
		if missing, extra := diffColumns(info.columns[table], cols); len(missing) > 0 || len(extra) > 0 {
			return fmt.Errorf("column mismatch in %s: missing in target [%s], not in source [%s]",
				table, strings.Join(missing, ", "), strings.Join(extra, ", "))
		}
	}
	if force || info.instanceID == "" {
		return nil
	}
	id, err := settingValue(ctx, dst, "instance_id")
	if err != nil {
		return err
	}
	if id == info.instanceID {
		return errors.New("target appears to be the same database as the source or a copy of it (same instance id); pass --force to overwrite it")
	}
	return nil
}

// copyTables copies every table in migrationOrder (or only counts them when
// dryRun is set; dst may then be nil) and normalizes timestamps on the target.
func copyTables(ctx context.Context, srcDB, dstDB *db.DB, dryRun bool) error {
	fmt.Println("Migrating data:")
	totalRows := 0
	start := time.Now()

	for _, table := range migrationOrder {
		count, err := migrateTable(ctx, srcDB, dstDB, table, dryRun)
		if err != nil {
			fmt.Fprintln(os.Stderr, "\nMigration aborted. Fix the issue and re-run.")
			fmt.Fprintln(os.Stderr, "Completed tables are committed. Failed table was rolled back.")
			return fmt.Errorf("table %s failed: %w", table, err)
		}
		fmt.Printf("  %-20s %s rows %s\n", table, formatCount(count), checkmark(dryRun))
		totalRows += count
	}
	elapsed := time.Since(start)

	if dryRun {
		fmt.Printf("\nMigration %s. %s total rows %s in %v.\n",
			modeLabel(true), formatCount(totalRows), actionLabel(true), elapsed.Round(time.Millisecond))
		return nil
	}

	// Safety net: re-run the same normalization RunMigrations applies on
	// startup, in case any timestamp survived the per-row reformatting above in
	// a non-canonical shape.
	fmt.Print("Normalizing timestamps on target... ")
	if err := db.NormalizeEventTimestamps(ctx, dstDB.SQL(), dstDB.Dialect(), slog.Default()); err != nil {
		return fmt.Errorf("failed: %w", err)
	}
	// The retention columns (audit_logs.timestamp, budget_alert_events.
	// window_start) are copied as-is and canonicalized here, where a collision
	// of two spellings of the same alert window can be resolved.
	if err := db.NormalizeRetentionTimestamps(ctx, dstDB.SQL(), dstDB.Dialect(), slog.Default()); err != nil {
		return fmt.Errorf("failed: %w", err)
	}
	fmt.Println("done")

	fmt.Printf("\nMigration %s. %s total rows %s in %v.\n",
		modeLabel(false), formatCount(totalRows), actionLabel(false), elapsed.Round(time.Millisecond))
	return nil
}

// tableColumns returns the sorted column names of table.
func tableColumns(ctx context.Context, d *db.DB, table string) (_ []string, err error) {
	rows, err := d.SQL().QueryContext(ctx, "SELECT * FROM "+table+" LIMIT 0")
	if err != nil {
		return nil, err
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close columns query: %w", cerr))
		}
	}()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	slices.Sort(cols)
	return cols, nil
}

// diffColumns returns the columns present in want but not in got, and the
// columns present in got but not in want.
func diffColumns(want, got []string) (missing, extra []string) {
	for _, c := range want {
		if !slices.Contains(got, c) {
			missing = append(missing, c)
		}
	}
	for _, c := range got {
		if !slices.Contains(want, c) {
			extra = append(extra, c)
		}
	}
	return missing, extra
}

// settingValue returns the value stored under key in the settings table, or ""
// when the key is absent.
func settingValue(ctx context.Context, d *db.DB, key string) (string, error) {
	var v string
	err := d.SQL().QueryRowContext(ctx, "SELECT value FROM settings WHERE key = "+d.Dialect().Placeholder(1), key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read setting %s: %w", key, err)
	}
	return v, nil
}

// clearTarget deletes every row from every migrated table in a single
// transaction, children before parents, so a failure leaves the target
// untouched.
func clearTarget(ctx context.Context, dst *db.DB) error {
	tx, err := dst.SQL().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // superseded by Commit on the success path
	for i := len(migrationOrder) - 1; i >= 0; i-- {
		table := migrationOrder[i]
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// checkSourceSchema verifies that the source database has exactly the schema
// migrations this binary knows. A source that is older or newer cannot be
// copied column for column into a target migrated by this binary.
func checkSourceSchema(ctx context.Context, src *db.DB) (err error) {
	expected, err := db.MigrationNames()
	if err != nil {
		return err
	}
	rows, err := src.SQL().QueryContext(ctx, "SELECT filename FROM schema_migrations")
	if err != nil {
		return fmt.Errorf("read source schema_migrations (is this a VoidLLM database?): %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close schema_migrations query: %w", cerr))
		}
	}()
	var applied []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("scan schema_migrations: %w", err)
		}
		applied = append(applied, name)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read source schema_migrations: %w", err)
	}
	var unknown, missing []string
	for _, n := range applied {
		if !slices.Contains(expected, n) {
			unknown = append(unknown, n)
		}
	}
	for _, n := range expected {
		if !slices.Contains(applied, n) {
			missing = append(missing, n)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("the source schema is newer than this binary (unknown migrations: %s); use the VoidLLM version that created the source", strings.Join(unknown, ", "))
	}
	if len(missing) > 0 {
		return fmt.Errorf("the source schema is older than this binary (missing migrations: %s); start the source instance once with this VoidLLM version so it migrates itself, then re-run", strings.Join(missing, ", "))
	}
	return nil
}

// checkSourceRows counts the rows of every migrated table in the source. A
// failing count means the source does not match the expected schema.
func checkSourceRows(ctx context.Context, src *db.DB) error {
	for _, table := range migrationOrder {
		var n int
		if err := src.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
			return fmt.Errorf("count source %s: %w", table, err)
		}
	}
	return nil
}

// sourceHasLicense reports whether the source settings table holds a cached
// licence.
func sourceHasLicense(ctx context.Context, src *db.DB) (bool, error) {
	var n int
	if err := src.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM settings WHERE key = 'license_jwt' AND value <> ''").Scan(&n); err != nil {
		return false, fmt.Errorf("read source settings: %w", err)
	}
	return n > 0, nil
}

// sameDatabase reports whether two driver and DSN pairs address the same
// database. SQLite DSNs are reduced to their file path (file: URIs, query and
// fragment handled like the startup preflight) and compared by absolute,
// symlink-resolved path and by os.SameFile, which also catches hard links.
// PostgreSQL DSNs are compared by host, port, database name and search_path.
func sameDatabase(srcDriver, srcDSN, dstDriver, dstDSN string) bool {
	if srcDriver != dstDriver {
		return false
	}
	if srcDriver == "sqlite" {
		srcPath, srcOK := db.SQLiteFilePath(srcDSN)
		dstPath, dstOK := db.SQLiteFilePath(dstDSN)
		if !srcOK || !dstOK {
			return false
		}
		if canonicalPath(srcPath) == canonicalPath(dstPath) {
			return true
		}
		srcInfo, srcErr := os.Stat(srcPath)
		dstInfo, dstErr := os.Stat(dstPath)
		return srcErr == nil && dstErr == nil && os.SameFile(srcInfo, dstInfo)
	}
	return postgresIdentity(srcDSN) == postgresIdentity(dstDSN)
}

// canonicalPath returns the absolute path of p with symlinks resolved when the
// file exists.
func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

// postgresIdentity reduces a PostgreSQL URL to the parts that select a
// database: host, port, database name and search_path. Credentials are
// ignored. An unparsable DSN is returned unchanged.
func postgresIdentity(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return dsn
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	return strings.ToLower(u.Hostname()) + ":" + port + u.Path + "?" + u.Query().Get("search_path")
}

// maxSQLiteParams is the default SQLITE_MAX_VARIABLE_NUMBER limit.
const maxSQLiteParams = 999

// batchRows returns the number of rows per INSERT batch, capped so the total
// parameter count stays within SQLite's limit of 999 variables.
func batchRows(columnCount int) int {
	b := maxSQLiteParams / columnCount
	if b < 1 {
		b = 1
	}
	return b
}

// migrateTable copies all rows for table from src to dst inside a single
// transaction using batched multi-row INSERT statements. When dryRun is true
// it only counts source rows without writing to dst. It returns the number of
// rows counted or copied. On error it returns the number of rows successfully
// inserted before the failure; the transaction is rolled back automatically
// via the deferred call.
//
// The columns listed in timestampColumns are reformatted into the canonical
// UTC timestamp shape (db.FormatTimestamp) as each row is copied, since source and target may use different dialects with different
// CURRENT_TIMESTAMP text renderings. A value that cannot be parsed is copied
// unchanged and counted; runMigrate prints a warning with the count once
// copying finishes, and the caller runs db.NormalizeEventTimestamps on the
// target afterward as a safety net.
func migrateTable(ctx context.Context, src, dst *db.DB, table string, dryRun bool) (int, error) {
	// Table names come from the hardcoded migrationOrder slice, not user input.
	var count int
	if err := src.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil {
		return 0, fmt.Errorf("count source: %w", err)
	}

	if count == 0 || dryRun {
		return count, nil
	}

	// Probe column names by requesting an empty result set.
	probe, err := src.SQL().QueryContext(ctx, "SELECT * FROM "+table+" LIMIT 0")
	if err != nil {
		return 0, fmt.Errorf("probe columns: %w", err)
	}
	columns, err := probe.Columns()
	_ = probe.Close() // LIMIT 0 result set; close error is irrelevant
	if err != nil {
		return 0, fmt.Errorf("get columns: %w", err)
	}

	batchSize := batchRows(len(columns))

	var tsIdx []int
	for i, c := range columns {
		if slices.Contains(timestampColumns[table], c) {
			tsIdx = append(tsIdx, i)
		}
	}
	unparseableTimestamps := 0

	// Self-referencing foreign keys are inserted as NULL and restored once all
	// rows exist, so row order and batch boundaries never matter.
	selfRefIdx, idIdx := -1, -1
	if selfCol, ok := selfReferencingColumns[table]; ok {
		for i, c := range columns {
			switch c {
			case selfCol:
				selfRefIdx = i
			case "id":
				idIdx = i
			}
		}
	}
	type selfRef struct{ id, target any }
	var selfRefs []selfRef

	tx, err := dst.SQL().BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // superseded by Commit on the success path

	rows, err := src.SQL().QueryContext(ctx, "SELECT * FROM "+table)
	if err != nil {
		return 0, fmt.Errorf("read source: %w", err)
	}
	defer rows.Close()

	// Allocate scan buffers once and reuse them for every row.
	values := make([]any, len(columns))
	ptrs := make([]any, len(columns))
	for i := range values {
		ptrs[i] = &values[i]
	}

	batch := make([]any, 0, batchSize*len(columns))
	batchCount := 0
	inserted := 0

	flush := func() error {
		if batchCount == 0 {
			return nil
		}
		stmt := buildBatchInsert(table, columns, batchCount, dst.Dialect())
		if _, execErr := tx.ExecContext(ctx, stmt, batch...); execErr != nil {
			return execErr
		}
		inserted += batchCount
		batch = batch[:0]
		batchCount = 0
		return nil
	}

	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return inserted, fmt.Errorf("scan row %d: %w", inserted, err)
		}
		// Copy the scanned values; the ptrs slice points into values which is
		// overwritten on each Scan call.
		rowCopy := make([]any, len(columns))
		copy(rowCopy, values)

		if selfRefIdx >= 0 && idIdx >= 0 && rowCopy[selfRefIdx] != nil {
			selfRefs = append(selfRefs, selfRef{id: rowCopy[idIdx], target: rowCopy[selfRefIdx]})
			rowCopy[selfRefIdx] = nil
		}

		for _, idx := range tsIdx {
			if raw, ok := rowCopy[idx].(string); ok {
				if t, parseErr := db.ParseStoredTimestamp(raw); parseErr == nil {
					rowCopy[idx] = db.FormatTimestamp(t)
				} else {
					unparseableTimestamps++
				}
			}
		}

		batch = append(batch, rowCopy...)
		batchCount++

		if batchCount >= batchSize {
			if err := flush(); err != nil {
				return inserted, fmt.Errorf("batch insert at row %d: %w", inserted, err)
			}
		}
	}

	if err := rows.Err(); err != nil {
		return inserted, fmt.Errorf("rows iteration: %w", err)
	}

	if err := flush(); err != nil {
		return inserted, fmt.Errorf("final batch: %w", err)
	}

	if len(selfRefs) > 0 {
		upd := "UPDATE " + table + " SET " + selfReferencingColumns[table] + " = " +
			dst.Dialect().Placeholder(1) + " WHERE id = " + dst.Dialect().Placeholder(2)
		for _, r := range selfRefs {
			if _, err := tx.ExecContext(ctx, upd, r.target, r.id); err != nil {
				return inserted, fmt.Errorf("restore %s.%s: %w", table, selfReferencingColumns[table], err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return inserted, fmt.Errorf("commit: %w", err)
	}

	if unparseableTimestamps > 0 {
		fmt.Printf("  warning: %s timestamps could not be reformatted for %d value(s); copied as-is\n",
			table, unparseableTimestamps)
	}

	return inserted, nil
}

// buildBatchInsert constructs a multi-row INSERT statement of the form:
//
//	INSERT INTO t (c1, c2) VALUES ($1, $2), ($3, $4), ...
//
// Placeholders are generated using dialect for rowCount rows each with
// len(columns) columns. Column and table names come from the hardcoded
// migrationOrder slice and probed schema — never from user input.
func buildBatchInsert(table string, columns []string, rowCount int, dialect db.Dialect) string {
	var sb strings.Builder
	sb.Grow(len(table)*2 + len(columns)*10 + rowCount*(len(columns)*5+3) + 50)
	sb.WriteString("INSERT INTO ")
	sb.WriteString(table)
	sb.WriteString(" (")
	quoted := make([]string, len(columns))
	for i, c := range columns {
		quoted[i] = `"` + c + `"`
	}
	sb.WriteString(strings.Join(quoted, ", "))
	sb.WriteString(") VALUES ")

	argN := 1
	for r := 0; r < rowCount; r++ {
		if r > 0 {
			sb.WriteString(", ")
		}
		sb.WriteByte('(')
		for c := 0; c < len(columns); c++ {
			if c > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(dialect.Placeholder(argN))
			argN++
		}
		sb.WriteByte(')')
	}
	return sb.String()
}

// redactDSN replaces the password in a DSN URL with "***" before printing.
// Non-URL DSNs (e.g., SQLite file paths) are returned unchanged.
func redactDSN(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil || u.User == nil {
		return dsn
	}
	if _, hasPass := u.User.Password(); hasPass {
		u.User = url.UserPassword(u.User.Username(), "***")
	}
	return u.String()
}

// detectDriver infers the database driver from the DSN string.
// A postgres:// or postgresql:// prefix indicates PostgreSQL; everything else
// is treated as SQLite (file path or sqlite:// URI).
func detectDriver(dsn string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		return "postgres"
	}
	return "sqlite"
}

// cleanDSN normalises the DSN for use with the Go database drivers.
// The SQLite driver expects a plain file path; strip any sqlite:// URI prefix.
// PostgreSQL DSNs (postgres://...) are passed through unchanged — pgx understands them.
func cleanDSN(dsn string) string {
	// Strip the longer prefix first to avoid leaving a leading slash when the
	// input is "sqlite:///path" (three slashes = absolute path).
	if after, ok := strings.CutPrefix(dsn, "sqlite:///"); ok {
		return "/" + after
	}
	dsn, _ = strings.CutPrefix(dsn, "sqlite://")
	return dsn
}

// formatCount formats n with comma separators for readability (e.g. 1,234,567).
func formatCount(n int) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	var result []byte
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			result = append(result, ',')
		}
		result = append(result, byte(c))
	}
	return string(result)
}

// checkmark returns a short status suffix for the per-table progress line.
func checkmark(dryRun bool) string {
	if dryRun {
		return "(counted)"
	}
	return "✓"
}

// modeLabel returns the completion label used in the summary line.
func modeLabel(dryRun bool) string {
	if dryRun {
		return "dry run complete"
	}
	return "complete"
}

// actionLabel returns the verb used in the summary line.
func actionLabel(dryRun bool) string {
	if dryRun {
		return "counted"
	}
	return "copied"
}
