package db

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"sync"
)

// sqliteConnector applies the connection settings of VoidLLM to every SQLite
// connection the wrapped connector makes. The settings belong to a connection,
// not to the database or the pool, and database/sql replaces a connection at
// any time, for example after a running query was canceled.
//
// database/sql opens such a replacement on a goroutine that sql.DB.Close does
// not wait for. Close of the connector, which sql.DB.Close calls, waits for it,
// so that no connection touches the database files after the database is closed.
type sqliteConnector struct {
	driver.Connector

	mu     sync.Mutex
	closed bool
	// connecting counts the calls of Connect that are still running.
	connecting sync.WaitGroup
}

// errConnectorClosed is returned for a connection asked for, or finished, after
// the database was closed.
var errConnectorClosed = errors.New("sqlite: database is closed")

// Connect returns a connection with all settings applied. If one of them
// cannot be applied, also because ctx ends meanwhile, or if the connector is
// closed meanwhile, the connection is closed and the error is returned. The
// settings run after those of the DSN and win over them. The driver's
// connection is returned as it is, so database/sql keeps seeing every optional
// interface it implements.
func (c *sqliteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errConnectorClosed
	}
	c.connecting.Add(1)
	c.mu.Unlock()
	defer c.connecting.Done()

	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := applySQLiteSettings(ctx, conn); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return nil, errors.Join(errConnectorClosed, conn.Close())
	}
	return conn, nil
}

// Close makes later calls of Connect fail and waits for the running ones.
func (c *sqliteConnector) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.connecting.Wait()
	return nil
}

// applySQLiteSettings runs the connection pragmas on conn. busy_timeout comes
// first so that the statements after it wait for a lock.
func applySQLiteSettings(ctx context.Context, conn driver.Conn) error {
	execer, ok := conn.(driver.ExecerContext)
	if !ok {
		return fmt.Errorf("apply sqlite pragmas: connection %T cannot execute statements", conn)
	}
	pragmas := [...]string{
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := execer.ExecContext(ctx, p, nil); err != nil {
			return fmt.Errorf("apply sqlite pragma %q: %w", p, err)
		}
	}
	return nil
}

// WarnIfNotWAL logs a warning when the database is a SQLite file that is not in
// WAL mode. SQLite reports no error when it cannot switch to WAL, for example
// with nolock=1 in the DSN: it keeps the mode it had. Nothing is logged for
// in-memory databases, which have no WAL, and for other drivers.
func (db *DB) WarnIfNotWAL(ctx context.Context, log *slog.Logger) {
	if _, ok := db.dialect.(SQLiteDialect); !ok {
		return
	}
	var file, mode string
	err := db.sql.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&file)
	if err == nil && file != "" {
		err = db.sql.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode)
	}
	switch {
	case err != nil:
		log.LogAttrs(ctx, slog.LevelWarn, "sqlite: failed to read the journal mode",
			slog.String("error", err.Error()))
	case file != "" && mode != "wal":
		log.LogAttrs(ctx, slog.LevelWarn, "sqlite: the database could not be switched to WAL mode, check the options in database.dsn and the file system",
			slog.String("journal_mode", mode))
	}
}
