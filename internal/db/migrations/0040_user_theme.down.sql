-- Migration: 0040_user_theme.down.sql
-- Description: Removes the theme column added in 0040_user_theme.up.sql.
-- SQLite: no-op. PostgreSQL:
-- ALTER TABLE users DROP COLUMN IF EXISTS theme;
-- Rows and all other columns are left untouched.

SELECT 1;
