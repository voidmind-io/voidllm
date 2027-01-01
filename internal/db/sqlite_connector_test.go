package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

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

// rowHook runs for every row of a query that calls the SQL function
// voidllm_test_row. Only the test with the canceled query sets it.
var rowHook atomic.Pointer[func(row int64)]

// The driver reads its functions while it opens a connection, so they are
// registered before any test runs.
func init() {
	sqlite.MustRegisterScalarFunction("voidllm_test_row", 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			row, ok := args[0].(int64)
			if !ok {
				return nil, fmt.Errorf("voidllm_test_row: argument is %T", args[0])
			}
			if hook := rowHook.Load(); hook != nil {
				(*hook)(row)
			}
			return int64(1), nil
		})
}

func markConnection(t *testing.T, d *DB) {
	t.Helper()
	execSQL(t, d, "CREATE TEMP TABLE IF NOT EXISTS connection_marker (x INTEGER)")
}

// connectionReplaced reports whether the marked connection is gone. A temporary
// table lives only as long as its connection.
func connectionReplaced(t *testing.T, d *DB) bool {
	t.Helper()
	return queryValue[int](t, d, "SELECT COUNT(*) FROM sqlite_temp_master WHERE name = 'connection_marker'") == 0
}

// dropConnection makes database/sql discard the connection, so that the next
// statement gets a new one.
func dropConnection(t *testing.T, d *DB) {
	t.Helper()
	markConnection(t, d)

	conn, err := d.SQL().Conn(context.Background())
	if err != nil {
		t.Fatalf("Conn(): %v", err)
	}
	if err := conn.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("Raw() error = %v, want %v", err, driver.ErrBadConn)
	}
	// Raw has closed the connection already.
	if err := conn.Close(); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("Close() error = %v, want %v", err, sql.ErrConnDone)
	}

	if !connectionReplaced(t, d) {
		t.Fatal("the connection was not replaced")
	}
}

// The real case: a query is canceled while it runs and database/sql replaces
// the connection. The query cancels itself, so it is running for certain.
// Whether the driver discards the connection depends on how the interrupt and
// the end of the statement interleave, so it is repeated until it did.
func TestOpen_SQLiteSettingsAfterCanceledQuery(t *testing.T) {
	t.Parallel()

	d := openSQLiteAt(t, filepath.Join(t.TempDir(), "voidllm.db"))
	if got := readSQLiteSettings(t, d); got != wantSQLiteSettings {
		t.Fatalf("settings after Open = %+v, want %+v", got, wantSQLiteSettings)
	}

	const endless = `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c)
		SELECT COUNT(*) FROM c WHERE voidllm_test_row(x)`
	defer rowHook.Store(nil)
	for attempt := 1; ; attempt++ {
		markConnection(t, d)

		ctx, cancel := context.WithCancel(context.Background())
		hook := func(row int64) {
			if row == 100 {
				cancel()
			}
		}
		rowHook.Store(&hook)
		var n int
		err := d.SQL().QueryRowContext(ctx, endless).Scan(&n)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled query error = %v, want %v", err, context.Canceled)
		}

		if connectionReplaced(t, d) {
			t.Logf("connection replaced by cancellation %d", attempt)
			break
		}
		if attempt == 1000 {
			t.Fatalf("%d canceled queries did not replace the connection", attempt)
		}
	}

	if got := readSQLiteSettings(t, d); got != wantSQLiteSettings {
		t.Errorf("settings after canceled query = %+v, want %+v", got, wantSQLiteSettings)
	}
}

func TestOpen_SQLiteForeignKeysEnforcedOnNewConnection(t *testing.T) {
	t.Parallel()

	d := openSQLiteAt(t, filepath.Join(t.TempDir(), "voidllm.db"))
	execSQL(t, d, "CREATE TABLE parent (id INTEGER PRIMARY KEY)")
	execSQL(t, d, "CREATE TABLE child (parent_id INTEGER NOT NULL REFERENCES parent(id))")

	dropConnection(t, d)

	_, err := d.SQL().ExecContext(context.Background(), "INSERT INTO child (parent_id) VALUES (1)")
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Errorf("insert of an orphan row error = %v, want a foreign key violation", err)
	}
}

func TestOpen_SQLiteSettingsAfterManyReplacedConnections(t *testing.T) {
	t.Parallel()

	d := openSQLiteAt(t, filepath.Join(t.TempDir(), "voidllm.db"))
	for i := range 10 {
		dropConnection(t, d)
		if got := readSQLiteSettings(t, d); got != wantSQLiteSettings {
			t.Fatalf("settings on connection %d = %+v, want %+v", i+1, got, wantSQLiteSettings)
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
	dropConnection(t, d)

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
	dropConnection(t, d)
	check("on a new connection")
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
	// beforeExec runs before each statement of a connection. An error fails the
	// statement.
	beforeExec func(query string) error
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
	beforeExec func(query string) error
	closed     int
}

func (c *recordingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.beforeExec != nil {
		if err := c.beforeExec(query); err != nil {
			return nil, err
		}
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
			rec := &recordingConnector{Connector: base, beforeExec: func(query string) error {
				if query == tc.cancelAt {
					cancel()
				}
				return nil
			}}

			conn, err := (&sqliteConnector{Connector: rec}).Connect(ctx)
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

func TestSQLiteConnector_PoolRecoversAfterFailedSetup(t *testing.T) {
	t.Parallel()

	base, err := sqlite.NewConnector(filepath.Join(t.TempDir(), "voidllm.db"))
	if err != nil {
		t.Fatalf("NewConnector(): %v", err)
	}
	errSetup := errors.New("setup failed")
	failNext := true
	rec := &recordingConnector{Connector: base, beforeExec: func(query string) error {
		if failNext && query == "PRAGMA journal_mode = WAL;" {
			failNext = false
			return errSetup
		}
		return nil
	}}
	sqlDB := sql.OpenDB(&sqliteConnector{Connector: rec})
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("Close(): %v", err)
		}
	})
	// With one connection a failed setup that kept its place in the pool would
	// leave no room for another.
	sqlDB.SetMaxOpenConns(1)
	d := &DB{sql: sqlDB, dialect: SQLiteDialect{}}

	failsOnceThenRecovers := func(when string) {
		t.Helper()
		if err := sqlDB.PingContext(context.Background()); !errors.Is(err, errSetup) {
			t.Fatalf("%s: PingContext() error = %v, want %v", when, err, errSetup)
		}
		if got := readSQLiteSettings(t, d); got != wantSQLiteSettings {
			t.Errorf("%s: settings = %+v, want %+v", when, got, wantSQLiteSettings)
		}
	}
	failsOnceThenRecovers("first connection")

	conn, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("Conn(): %v", err)
	}
	failNext = true
	if err := conn.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("Raw() error = %v, want %v", err, driver.ErrBadConn)
	}
	failsOnceThenRecovers("replacement connection")

	// Two failed setups and one dropped connection are closed, one is in use.
	closed := 0
	for _, c := range rec.made {
		closed += c.closed
	}
	if len(rec.made) != 4 || closed != 3 {
		t.Errorf("connections made = %d, closed = %d, want 4 and 3", len(rec.made), closed)
	}
}

// gatedConnector holds every Connect until gate is closed.
type gatedConnector struct {
	driver.Connector
	gate <-chan struct{}
}

func (c gatedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	<-c.gate
	return c.Connector.Connect(ctx)
}

// database/sql does not wait for a connection it is still opening when the
// database is closed. The connector must, or that connection creates the -wal
// and -shm files after Close returned.
func TestSQLiteConnector_CloseWaitsForRunningConnect(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "voidllm.db")
	synctest.Test(t, func(t *testing.T) {
		base, err := sqlite.NewConnector(path)
		if err != nil {
			t.Fatalf("NewConnector(): %v", err)
		}
		rec := &recordingConnector{Connector: base}
		gate := make(chan struct{})
		connector := &sqliteConnector{Connector: gatedConnector{Connector: rec, gate: gate}}

		var (
			conn       driver.Conn
			connectErr error
			closeErr   error
			closed     bool
		)
		go func() { conn, connectErr = connector.Connect(context.Background()) }()
		synctest.Wait()
		go func() {
			closeErr = connector.Close()
			closed = true
		}()
		synctest.Wait()
		if closed {
			t.Error("Close() returned while a Connect was running")
		}

		close(gate)
		synctest.Wait()
		if !closed || closeErr != nil {
			t.Errorf("Close() returned = %t, error = %v, want it to return without error", closed, closeErr)
		}
		if conn != nil || !errors.Is(connectErr, errConnectorClosed) {
			t.Errorf("Connect() = %v, %v, want no connection and %v", conn, connectErr, errConnectorClosed)
		}
		if len(rec.made) != 1 || rec.made[0].closed != 1 {
			t.Errorf("want one connection, closed once; made %d", len(rec.made))
		}
	})
}

// sql.DB.Close must close the connector, so that nothing is opened afterwards.
func TestSQLiteConnector_ClosedWithTheDatabase(t *testing.T) {
	t.Parallel()

	base, err := sqlite.NewConnector(filepath.Join(t.TempDir(), "voidllm.db"))
	if err != nil {
		t.Fatalf("NewConnector(): %v", err)
	}
	rec := &recordingConnector{Connector: base}
	connector := &sqliteConnector{Connector: rec}
	if err := sql.OpenDB(connector).Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}

	conn, err := connector.Connect(context.Background())
	if conn != nil || !errors.Is(err, errConnectorClosed) {
		t.Errorf("Connect() = %v, %v, want no connection and %v", conn, err, errConnectorClosed)
	}
	if len(rec.made) != 0 {
		t.Errorf("connections made after Close = %d, want 0", len(rec.made))
	}
}
