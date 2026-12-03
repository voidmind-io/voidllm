-- Migration: 0027_model_probe_model.down.sql
-- Description: Reverses 0027_model_probe_model.up.sql.
-- ALTER TABLE DROP COLUMN requires SQLite 3.35+ (modernc.org/sqlite ships
-- 3.45+) and is standard on all supported PostgreSQL versions.

ALTER TABLE models DROP COLUMN match_prefix;

ALTER TABLE models DROP COLUMN probe_model;
