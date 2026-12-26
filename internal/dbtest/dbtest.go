// Package dbtest provides migrated SQLite databases for the tests of packages
// that use internal/db. The migrations run once per process, every caller gets
// its own copy of the result.
//
// It must only be imported from _test.go files. The tests of internal/db cannot
// import it and use internal/dbtemplate directly.
package dbtest

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/dbtemplate"
)

var migrated = dbtemplate.New(func(path string) error {
	d, err := db.OpenAndMigrate(context.Background(),
		config.DatabaseConfig{Driver: "sqlite", DSN: path}, slog.New(slog.DiscardHandler))
	if err != nil {
		return err
	}
	if err := d.Close(); err != nil {
		return fmt.Errorf("close database: %w", err)
	}
	return nil
})

// Write puts a migrated database file at path, which must not exist yet.
func Write(tb testing.TB, path string) {
	tb.Helper()
	if err := migrated.Copy(path); err != nil {
		tb.Fatalf("dbtest: %v", err)
	}
}

// Open returns a migrated database of its own, opened through db.Open in
// tb.TempDir and closed when the test ends. db.Open fixes the pool settings of
// SQLite (one connection), so there is nothing to configure.
//
// The database is opened with mode=rw, so that no connection ever creates the
// file. The driver drops a connection whose query was canceled, and database/sql
// opens the replacement in the background, even after Close. Without the mode
// that late connection could recreate the file while the temporary directory of
// the test was being removed, which failed the test.
func Open(tb testing.TB) *db.DB {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "voidllm.db")
	Write(tb, path)
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=rw"}
	d, err := db.Open(context.Background(), config.DatabaseConfig{Driver: "sqlite", DSN: dsn.String()})
	if err != nil {
		tb.Fatalf("dbtest: open: %v", err)
	}
	tb.Cleanup(func() {
		if err := d.Close(); err != nil {
			tb.Errorf("dbtest: close: %v", err)
		}
	})
	return d
}
