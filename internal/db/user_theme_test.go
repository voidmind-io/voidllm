package db

import (
	"context"
	"errors"
	"testing"
)

func TestUpdateUserTheme(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		user := mustCreateUser(t, d, CreateUserParams{
			Email:       "theme-roundtrip@example.com",
			DisplayName: "Theme Roundtrip",
		})
		if user.Theme != nil {
			t.Fatalf("new user theme = %q, want NULL", *user.Theme)
		}

		for _, theme := range []string{"dark", "light", "system"} {
			want := theme
			if err := d.UpdateUserTheme(ctx, user.ID, &want); err != nil {
				t.Fatalf("UpdateUserTheme(%q): %v", theme, err)
			}
			got, err := d.GetUser(ctx, user.ID)
			if err != nil {
				t.Fatalf("GetUser: %v", err)
			}
			if got.Theme == nil || *got.Theme != theme {
				t.Fatalf("GetUser theme = %v, want %q", got.Theme, theme)
			}

			users, err := d.ListUsers(ctx, "", 100, false)
			if err != nil {
				t.Fatalf("ListUsers: %v", err)
			}
			found := false
			for i := range users {
				if users[i].ID == user.ID {
					found = true
					if users[i].Theme == nil || *users[i].Theme != theme {
						t.Fatalf("ListUsers theme = %v, want %q", users[i].Theme, theme)
					}
				}
			}
			if !found {
				t.Fatal("ListUsers did not return the updated user")
			}
		}

		if err := d.UpdateUserTheme(ctx, user.ID, nil); err != nil {
			t.Fatalf("UpdateUserTheme(nil): %v", err)
		}
		got, err := d.GetUser(ctx, user.ID)
		if err != nil {
			t.Fatalf("GetUser after clear: %v", err)
		}
		if got.Theme != nil {
			t.Fatalf("theme after clear = %q, want NULL", *got.Theme)
		}
	})
}

func TestUpdateUserTheme_NotFound(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		theme := "dark"

		t.Run("unknown user", func(t *testing.T) {
			err := d.UpdateUserTheme(ctx, "missing-user", &theme)
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("UpdateUserTheme(unknown) error = %v, want ErrNotFound", err)
			}
		})

		t.Run("deleted user", func(t *testing.T) {
			user := mustCreateUser(t, d, CreateUserParams{
				Email:       "theme-deleted@example.com",
				DisplayName: "Theme Deleted",
			})
			if err := d.DeleteUser(ctx, user.ID); err != nil {
				t.Fatalf("DeleteUser: %v", err)
			}
			err := d.UpdateUserTheme(ctx, user.ID, &theme)
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("UpdateUserTheme(deleted) error = %v, want ErrNotFound", err)
			}
		})
	})
}

func TestUpdateUserTheme_RejectsInvalidTheme(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		user := mustCreateUser(t, d, CreateUserParams{
			Email:       "theme-constraint@example.com",
			DisplayName: "Theme Constraint",
		})
		p := d.dialect.Placeholder

		if _, err := d.sql.ExecContext(ctx,
			"UPDATE users SET theme = "+p(1)+" WHERE id = "+p(2), "sepia", user.ID); err == nil {
			t.Fatal("database accepted theme 'sepia', want CHECK constraint error")
		}
		got, err := d.GetUser(ctx, user.ID)
		if err != nil {
			t.Fatalf("GetUser: %v", err)
		}
		if got.Theme != nil {
			t.Fatalf("theme after rejected write = %q, want NULL", *got.Theme)
		}

		dark := "dark"
		if err := d.UpdateUserTheme(ctx, user.ID, &dark); err != nil {
			t.Fatalf("UpdateUserTheme(dark): %v", err)
		}
		if _, err := d.sql.ExecContext(ctx,
			"UPDATE users SET theme = "+p(1)+" WHERE id = "+p(2), "sepia", user.ID); err == nil {
			t.Fatal("database accepted theme 'sepia' over an existing preference")
		}
		got, err = d.GetUser(ctx, user.ID)
		if err != nil {
			t.Fatalf("GetUser after rejected overwrite: %v", err)
		}
		if got.Theme == nil || *got.Theme != dark {
			t.Fatalf("theme after rejected overwrite = %v, want %q", got.Theme, dark)
		}
	})
}
