-- Migration: 0040_user_theme.up.sql
-- Description: Add the nullable UI theme preference to users. NULL means the
-- user has never chosen a theme; the database accepts only dark, light or
-- system.

ALTER TABLE users ADD COLUMN theme TEXT
    CHECK (theme IN ('dark', 'light', 'system'));
