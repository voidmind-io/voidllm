-- Migration: 0040_user_theme.down.sql
-- Description: Removes the theme column added in 0040_user_theme.up.sql.
-- Rows and all other columns are left untouched.

ALTER TABLE users DROP COLUMN theme;
