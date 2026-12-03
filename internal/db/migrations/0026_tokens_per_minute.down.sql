-- Migration: 0026_tokens_per_minute.down.sql
-- Description: Reverses 0026_tokens_per_minute.up.sql.
-- ALTER TABLE DROP COLUMN requires SQLite 3.35+ (modernc.org/sqlite ships
-- 3.45+) and is standard on all supported PostgreSQL versions.

ALTER TABLE org_memberships DROP COLUMN tokens_per_minute;

ALTER TABLE api_keys DROP COLUMN tokens_per_minute;

ALTER TABLE teams DROP COLUMN tokens_per_minute;

ALTER TABLE organizations DROP COLUMN tokens_per_minute;
