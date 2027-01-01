package db

import (
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestMigration0040_UserTheme(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	sqlDB := openTestDB(t, "file:TestMigration0040?mode=memory&cache=private")
	if err := RunMigrations(ctx, sqlDB, SQLiteDialect{}, slog.Default()); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}

	d := openMigratedDB(t)
	user := mustCreateUser(t, d, CreateUserParams{
		Email:       "mig0040@example.com",
		DisplayName: "Migration 0040",
	})
	sqlDB = d.SQL()

	var hasTheme int
	if err := sqlDB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM pragma_table_info('users') WHERE name = 'theme'",
	).Scan(&hasTheme); err != nil {
		t.Fatalf("pragma_table_info: %v", err)
	}
	if hasTheme != 1 {
		t.Fatalf("users.theme column count = %d, want 1", hasTheme)
	}

	if _, err := sqlDB.ExecContext(ctx,
		"UPDATE users SET theme = 'sepia' WHERE id = ?", user.ID,
	); err == nil || !strings.Contains(strings.ToUpper(err.Error()), "CONSTRAINT") {
		t.Fatalf("invalid theme error = %v, want CHECK constraint failure", err)
	}

	down, err := migrationsFS.ReadFile("migrations/0040_user_theme.down.sql")
	if err != nil {
		t.Fatalf("read down migration: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("sqlite down migration: %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM pragma_table_info('users') WHERE name = 'theme'",
	).Scan(&hasTheme); err != nil {
		t.Fatalf("pragma_table_info after down migration: %v", err)
	}
	if hasTheme != 0 {
		t.Fatalf("users.theme column count after down migration = %d, want 0", hasTheme)
	}
	var rows int
	if err := sqlDB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM users WHERE email = ?", user.Email,
	).Scan(&rows); err != nil {
		t.Fatalf("count users after down migration: %v", err)
	}
	if rows != 1 {
		t.Fatalf("user rows after down migration = %d, want 1", rows)
	}
}
