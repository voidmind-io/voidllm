package dbtest_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/dbtest"
)

// stringRows returns the result of a query whose rows are one string each.
func stringRows(t *testing.T, d *db.DB, query string) []string {
	t.Helper()
	rows, err := d.SQL().QueryContext(context.Background(), query)
	if err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close rows: %v", err)
		}
	}()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

func TestOpen_CopiesAreIndependent(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	first := dbtest.Open(t)
	second := dbtest.Open(t)

	if _, err := first.CreateOrg(ctx, db.CreateOrgParams{Name: "Org", Slug: "org"}); err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}
	const count = "SELECT CAST(COUNT(*) AS TEXT) FROM organizations"
	for name, tc := range map[string]struct {
		d    *db.DB
		want string
	}{
		"written copy": {first, "1"},
		"other copy":   {second, "0"},
		"later copy":   {dbtest.Open(t), "0"},
	} {
		if got := stringRows(t, tc.d, count); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%s: organizations = %v, want %s", name, got, tc.want)
		}
	}
}

func TestOpen_MatchesFreshlyMigratedDatabase(t *testing.T) {
	t.Parallel()

	fresh, err := db.OpenAndMigrate(context.Background(),
		config.DatabaseConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "fresh.db")},
		slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("OpenAndMigrate: %v", err)
	}
	t.Cleanup(func() {
		if err := fresh.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	copied := dbtest.Open(t)

	tests := []struct {
		name  string
		query string
	}{
		{
			name:  "schema",
			query: "SELECT type || ' ' || name || ' ' || tbl_name || ' ' || COALESCE(sql, '') FROM sqlite_master ORDER BY type, name",
		},
		{
			// applied_at is the time of the migration run.
			name:  "applied migrations",
			query: "SELECT filename FROM schema_migrations ORDER BY filename",
		},
		{name: "journal mode", query: "PRAGMA journal_mode"},
		{name: "foreign keys", query: "SELECT CAST(foreign_keys AS TEXT) FROM pragma_foreign_keys"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			want := stringRows(t, fresh, tc.query)
			got := stringRows(t, copied, tc.query)
			if len(want) == 0 {
				t.Fatalf("freshly migrated database returned no rows")
			}
			if !slices.Equal(got, want) {
				t.Errorf("copy = %q\nfresh = %q", got, want)
			}
		})
	}

	names, err := db.MigrationNames()
	if err != nil {
		t.Fatalf("MigrationNames: %v", err)
	}
	if got := stringRows(t, copied, "SELECT filename FROM schema_migrations ORDER BY filename"); !slices.Equal(got, names) {
		t.Errorf("applied migrations of the copy = %q, want %q", got, names)
	}
}

// The migrations must not insert rows: every copy would carry the same ids.
func TestOpen_TablesAreEmpty(t *testing.T) {
	t.Parallel()

	d := dbtest.Open(t)
	tables := stringRows(t, d,
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name != 'schema_migrations' AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\' ORDER BY name")
	if len(tables) == 0 {
		t.Fatal("no tables")
	}
	for _, table := range tables {
		got := stringRows(t, d, "SELECT CAST(COUNT(*) AS TEXT) FROM "+table)
		if !slices.Equal(got, []string{"0"}) {
			t.Errorf("%s holds %v rows, want 0", table, got)
		}
	}
}

// A connection that is opened late, as database/sql does for one it dropped,
// must not create the database again after it was removed.
func TestOpen_LateConnectionCreatesNoFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	d := dbtest.Open(t)
	var file string
	if err := d.SQL().QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&file); err != nil {
		t.Fatalf("database file: %v", err)
	}
	// Drop the pooled connection, so the next query opens a new one.
	d.SQL().SetMaxIdleConns(0)
	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := os.Mkdir(filepath.Dir(file), 0o700); err != nil {
		t.Fatalf("recreate directory: %v", err)
	}
	if err := d.SQL().PingContext(ctx); err == nil {
		t.Error("a new connection opened the removed database")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("the database file was created again: %v", err)
	}
}
