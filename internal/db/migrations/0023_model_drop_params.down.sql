-- Migration: 0023_model_drop_params.down.sql
-- Description: Reverses 0023_model_drop_params.up.sql.
-- ALTER TABLE DROP COLUMN requires SQLite 3.35+ (modernc.org/sqlite ships
-- 3.45+) and is standard on all supported PostgreSQL versions, following the
-- precedent in 0020_bedrock_fields.down.sql.

ALTER TABLE models DROP COLUMN drop_params;
