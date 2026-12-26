package db

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
)

// sqliteConnector applies the connection settings of VoidLLM to every SQLite
// connection the wrapped connector makes. The settings belong to a connection,
// not to the database or the pool, and database/sql replaces a connection at
// any time, for example after a running query was canceled.
type sqliteConnector struct {
	driver.Connector
}

// Connect returns a connection with all settings applied. If one of them
// cannot be applied, also because ctx ends meanwhile, the connection is closed
// and the error is returned. The settings run after those of the DSN and win
// over them. The driver's connection is returned as it is, so database/sql
// keeps seeing every optional interface it implements.
func (c sqliteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := applySQLiteSettings(ctx, conn); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return conn, nil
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
