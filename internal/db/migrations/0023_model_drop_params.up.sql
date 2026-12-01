-- Migration: 0023_model_drop_params.up.sql
-- Description: Adds a drop_params column to models so an operator can list
-- request parameters that VoidLLM removes from the request body before
-- forwarding it to the upstream provider (e.g. "temperature,top_p" for
-- upstreams that reject those parameters).
--
-- drop_params is a comma-separated list of top-level request parameter names.
-- An empty string means no parameters are dropped. Parsing and validation of
-- the list live in Go, not in the schema.
--
-- Stored as TEXT NOT NULL DEFAULT '' to mirror region / bedrock_model_id from
-- 0020_bedrock_fields.up.sql.
--
-- ALTER TABLE ADD COLUMN with a NOT NULL DEFAULT is supported unchanged on
-- both SQLite (modernc.org/sqlite ships 3.45+) and all PostgreSQL versions,
-- following the precedent in 0020_bedrock_fields.up.sql. Existing rows
-- backfill to '' via the column default.

ALTER TABLE models ADD COLUMN drop_params TEXT NOT NULL DEFAULT '';
