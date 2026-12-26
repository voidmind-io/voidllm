package db

import (
	"context"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/voidmind-io/voidllm/internal/config"
)

// sqliteSettingValues are the values of the four connection pragmas.
type sqliteSettingValues struct {
	foreignKeys int
	journalMode string
	synchronous int
	busyTimeout int
}

// wantSQLiteSettings: synchronous 1 is NORMAL.
var wantSQLiteSettings = sqliteSettingValues{foreignKeys: 1, journalMode: "wal", synchronous: 1, busyTimeout: 5000}

func openSQLiteAt(t *testing.T, dsn string) *DB {
	t.Helper()
	d, err := Open(context.Background(), config.DatabaseConfig{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Errorf("Close(): %v", err)
		}
	})
	return d
}

func queryValue[T any](t *testing.T, d *DB, query string) T {
	t.Helper()
	var v T
	if err := d.SQL().QueryRowContext(context.Background(), query).Scan(&v); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

func readSQLiteSettings(t *testing.T, d *DB) sqliteSettingValues {
	t.Helper()
	return sqliteSettingValues{
		foreignKeys: queryValue[int](t, d, "PRAGMA foreign_keys"),
		journalMode: queryValue[string](t, d, "PRAGMA journal_mode"),
		synchronous: queryValue[int](t, d, "PRAGMA synchronous"),
		busyTimeout: queryValue[int](t, d, "PRAGMA busy_timeout"),
	}
}

func execSQL(t *testing.T, d *DB, query string) {
	t.Helper()
	if _, err := d.SQL().ExecContext(context.Background(), query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// replaceConnection cancels a running query until database/sql has replaced
// the connection. A temporary table marks the connection, it is gone with it.
// An attempt whose deadline passes before the query runs replaces nothing and
// is repeated.
func replaceConnection(t *testing.T, d *DB) {
	t.Helper()
	const endless = `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT COUNT(*) FROM c`
	for range 10 {
		execSQL(t, d, "CREATE TEMP TABLE IF NOT EXISTS connection_marker (x INTEGER)")

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		var n int
		err := d.SQL().QueryRowContext(ctx, endless).Scan(&n)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("endless query error = %v, want %v", err, context.DeadlineExceeded)
		}

		if queryValue[int](t, d, "SELECT COUNT(*) FROM sqlite_temp_master WHERE name = 'connection_marker'") == 0 {
			return
		}
	}
	t.Fatal("the connection was not replaced by canceling a running query")
}

func TestOpen_SQLiteSettingsAfterCanceledQuery(t *testing.T) {
	t.Parallel()

	d := openSQLiteAt(t, filepath.Join(t.TempDir(), "voidllm.db"))
	if got := readSQLiteSettings(t, d); got != wantSQLiteSettings {
		t.Fatalf("settings after Open = %+v, want %+v", got, wantSQLiteSettings)
	}

	replaceConnection(t, d)

	if got := readSQLiteSettings(t, d); got != wantSQLiteSettings {
		t.Errorf("settings after canceled query = %+v, want %+v", got, wantSQLiteSettings)
	}
}

func TestOpen_SQLiteForeignKeysEnforcedAfterCanceledQuery(t *testing.T) {
	t.Parallel()

	d := openSQLiteAt(t, filepath.Join(t.TempDir(), "voidllm.db"))
	execSQL(t, d, "CREATE TABLE parent (id INTEGER PRIMARY KEY)")
	execSQL(t, d, "CREATE TABLE child (parent_id INTEGER NOT NULL REFERENCES parent(id))")

	replaceConnection(t, d)

	_, err := d.SQL().ExecContext(context.Background(), "INSERT INTO child (parent_id) VALUES (1)")
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Errorf("insert of an orphan row error = %v, want a foreign key violation", err)
	}
}

func TestOpen_SQLiteSettingsAfterManyCanceledQueries(t *testing.T) {
	t.Parallel()

	d := openSQLiteAt(t, filepath.Join(t.TempDir(), "voidllm.db"))
	for i := range 10 {
		replaceConnection(t, d)
		if got := readSQLiteSettings(t, d); got != wantSQLiteSettings {
			t.Fatalf("settings after cancellation %d = %+v, want %+v", i+1, got, wantSQLiteSettings)
		}
	}
	if n := d.SQL().Stats().OpenConnections; n != 1 {
		t.Errorf("open connections = %d, want 1", n)
	}
}

// WAL mode is stored in the database file, so this guards the reopening of a
// database that is in it already, by a new connection and by a new pool.
func TestOpen_SQLiteStaysInWALMode(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "voidllm.db")
	first, err := Open(context.Background(), config.DatabaseConfig{Driver: "sqlite", DSN: path})
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	execSQL(t, first, "CREATE TABLE kept (x INTEGER)")
	if err := first.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}

	d := openSQLiteAt(t, path)
	replaceConnection(t, d)

	if got := queryValue[string](t, d, "PRAGMA journal_mode"); got != "wal" {
		t.Errorf("journal_mode = %q, want wal", got)
	}
}

func TestOpen_SQLiteSettingsWinOverDSNPragmas(t *testing.T) {
	t.Parallel()

	dsn := "file:" + filepath.Join(t.TempDir(), "voidllm.db") +
		"?_pragma=busy_timeout(1)&_pragma=foreign_keys(0)&_pragma=synchronous(2)&_pragma=cache_size(-1234)"
	d := openSQLiteAt(t, dsn)

	check := func(when string) {
		t.Helper()
		if got := readSQLiteSettings(t, d); got != wantSQLiteSettings {
			t.Errorf("%s: settings = %+v, want %+v", when, got, wantSQLiteSettings)
		}
		if got := queryValue[int](t, d, "PRAGMA cache_size"); got != -1234 {
			t.Errorf("%s: cache_size = %d, want the -1234 of the DSN", when, got)
		}
	}
	check("after Open")
	replaceConnection(t, d)
	check("after canceled query")
}

// A read-only database that is not in WAL mode cannot be switched to it.
func TestOpen_SQLitePragmaCannotBeApplied(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "voidllm.db")
	createRollbackJournalDatabase(t, path)

	d, err := Open(context.Background(), config.DatabaseConfig{Driver: "sqlite", DSN: "file:" + path + "?mode=ro"})
	if err == nil {
		_ = d.Close()
		t.Fatal("Open() error = nil, want the journal_mode pragma to fail")
	}
	if !strings.Contains(err.Error(), "PRAGMA journal_mode = WAL;") {
		t.Errorf("Open() error = %v, want it to name the pragma", err)
	}
}

func createRollbackJournalDatabase(t *testing.T, path string) {
	t.Helper()
	connector, err := sqlite.NewConnector(path)
	if err != nil {
		t.Fatalf("NewConnector(): %v", err)
	}
	conn, err := connector.Connect(context.Background())
	if err != nil {
		t.Fatalf("Connect(): %v", err)
	}
	execer, ok := conn.(driver.ExecerContext)
	if !ok {
		t.Fatalf("connection %T has no ExecContext", conn)
	}
	if _, err := execer.ExecContext(context.Background(), "CREATE TABLE t (x INTEGER)", nil); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
}

// recordingConnector hands out the driver's connections wrapped, to see whether
// they are closed.
type recordingConnector struct {
	driver.Connector
	// beforeExec runs before each statement of a connection.
	beforeExec func(query string)
	made       []*recordingConn
}

func (c *recordingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	execer, ok := conn.(driver.ExecerContext)
	if !ok {
		return nil, errors.Join(errors.New("connection has no ExecContext"), conn.Close())
	}
	rc := &recordingConn{Conn: conn, execer: execer, beforeExec: c.beforeExec}
	c.made = append(c.made, rc)
	return rc, nil
}

type recordingConn struct {
	driver.Conn
	execer     driver.ExecerContext
	beforeExec func(query string)
	closed     int
}

func (c *recordingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.beforeExec != nil {
		c.beforeExec(query)
	}
	return c.execer.ExecContext(ctx, query, args)
}

func (c *recordingConn) Close() error {
	c.closed++
	return c.Conn.Close()
}

func TestSQLiteConnector_ClosesConnectionThatIsNotSetUp(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// dsn builds the DSN from the path of a database in rollback journal mode.
		dsn      func(path string) string
		cancelAt string
		wantIn   string
		wantErr  error
	}{
		{
			name:   "pragma fails",
			dsn:    func(path string) string { return "file:" + path + "?mode=ro" },
			wantIn: "PRAGMA journal_mode = WAL;",
		},
		{
			name:     "context canceled between the pragmas",
			dsn:      func(path string) string { return path },
			cancelAt: "PRAGMA journal_mode = WAL;",
			wantIn:   "PRAGMA journal_mode = WAL;",
			wantErr:  context.Canceled,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "voidllm.db")
			createRollbackJournalDatabase(t, path)
			base, err := sqlite.NewConnector(tc.dsn(path))
			if err != nil {
				t.Fatalf("NewConnector(): %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rec := &recordingConnector{Connector: base, beforeExec: func(query string) {
				if query == tc.cancelAt {
					cancel()
				}
			}}

			conn, err := sqliteConnector{rec}.Connect(ctx)
			if conn != nil || err == nil {
				t.Fatalf("Connect() = %v, %v, want no connection and an error", conn, err)
			}
			if !strings.Contains(err.Error(), tc.wantIn) {
				t.Errorf("Connect() error = %v, want it to contain %q", err, tc.wantIn)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("Connect() error = %v, want %v", err, tc.wantErr)
			}
			if len(rec.made) != 1 || rec.made[0].closed != 1 {
				t.Errorf("want one connection, closed once; made %d", len(rec.made))
			}
		})
	}
}
