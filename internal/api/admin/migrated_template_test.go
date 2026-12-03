package admin_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
)

// sqliteSnapshotter is the part of the SQLite driver connection that copies a
// whole database in and out as bytes.
type sqliteSnapshotter interface {
	Serialize() ([]byte, error)
	Deserialize([]byte) error
}

var (
	migratedTemplateOnce sync.Once
	migratedTemplate     []byte
	migratedTemplateErr  error
)

// buildMigratedTemplate runs every migration once on a scratch in-memory
// database and returns its bytes.
func buildMigratedTemplate() ([]byte, error) {
	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver:          "sqlite",
		DSN:             "file:admin_template?mode=memory&cache=private",
		MaxOpenConns:    1,
		MaxIdleConns:    1,
		ConnMaxLifetime: time.Hour,
	})
	if err != nil {
		return nil, fmt.Errorf("open template db: %w", err)
	}
	defer database.Close() //nolint:errcheck // scratch database

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := db.RunMigrations(ctx, database.SQL(), db.SQLiteDialect{}, log); err != nil {
		return nil, fmt.Errorf("migrate template db: %w", err)
	}
	conn, err := database.SQL().Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("template conn: %w", err)
	}
	defer conn.Close() //nolint:errcheck // scratch connection

	var buf []byte
	err = conn.Raw(func(driverConn any) error {
		s, ok := driverConn.(sqliteSnapshotter)
		if !ok {
			return fmt.Errorf("sqlite driver connection %T cannot serialize", driverConn)
		}
		var serr error
		buf, serr = s.Serialize()
		return serr
	})
	if err != nil {
		return nil, fmt.Errorf("serialize template db: %w", err)
	}
	return buf, nil
}

// migrateTestDB brings the empty in-memory SQLite database behind sqlDB to
// the fully migrated schema. Running all migrations costs about half a second
// per database with the race detector, so they run once per test binary and
// every later call loads the resulting bytes into the connection instead. The
// pool must hold a single connection, as all test databases here do.
func migrateTestDB(ctx context.Context, sqlDB *sql.DB) error {
	migratedTemplateOnce.Do(func() {
		migratedTemplate, migratedTemplateErr = buildMigratedTemplate()
	})
	if migratedTemplateErr != nil {
		return migratedTemplateErr
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("test db conn: %w", err)
	}
	defer conn.Close() //nolint:errcheck // returns the connection to the pool
	return conn.Raw(func(driverConn any) error {
		s, ok := driverConn.(sqliteSnapshotter)
		if !ok {
			return fmt.Errorf("sqlite driver connection %T cannot deserialize", driverConn)
		}
		return s.Deserialize(migratedTemplate)
	})
}
