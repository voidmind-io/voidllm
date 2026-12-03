-- Migration: 0027_model_probe_model.up.sql
-- Description: Adds a probe_model column to models. It names the concrete
-- model id used for functional health probes of a pattern entry (a model
-- whose name ends with "*"). An empty string means no functional probe.
--
-- Stored as TEXT NOT NULL DEFAULT '' to mirror drop_params from
-- 0023_model_drop_params.up.sql. ALTER TABLE ADD COLUMN with a NOT NULL
-- DEFAULT is supported unchanged on SQLite and PostgreSQL; existing rows
-- backfill to '' via the column default.

ALTER TABLE models ADD COLUMN probe_model TEXT NOT NULL DEFAULT '';
