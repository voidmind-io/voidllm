-- Migration: 0031_functional_probe.down.sql
-- Description: Reverses 0031_functional_probe.up.sql.
-- ALTER TABLE DROP COLUMN requires SQLite 3.35+ (modernc.org/sqlite ships
-- 3.45+) and is standard on all supported PostgreSQL versions.

ALTER TABLE model_deployments DROP COLUMN functional_probe;

ALTER TABLE models DROP COLUMN functional_probe;
