-- Migration: 0024_api_key_budget_lineage.down.sql
-- Description: Reverses 0024_api_key_budget_lineage.up.sql.
-- ALTER TABLE DROP COLUMN requires SQLite 3.35+ (modernc.org/sqlite ships
-- 3.45+) and is standard on all supported PostgreSQL versions, following the
-- precedent in 0023_model_drop_params.down.sql.

ALTER TABLE api_keys DROP COLUMN budget_key_id;
