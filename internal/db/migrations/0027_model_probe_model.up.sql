-- Migration: 0027_model_probe_model.up.sql
-- Description: Adds the columns of pattern model entries to models.
--
-- probe_model names the concrete model id used for functional health probes of
-- a pattern entry. An empty string means no functional probe.
--
-- match_prefix marks a model as a pattern entry (1) whose name ends with a
-- single "*" and serves every requested id with that prefix. 0 is an exact
-- name. Existing rows stay exact, including names that contain "*".
--
-- Stored as TEXT / INTEGER NOT NULL DEFAULT to mirror drop_params from
-- 0023_model_drop_params.up.sql and pii_filter from 0014. ALTER TABLE ADD
-- COLUMN with a NOT NULL DEFAULT is supported unchanged on SQLite and
-- PostgreSQL; existing rows backfill via the column default.

ALTER TABLE models ADD COLUMN probe_model TEXT NOT NULL DEFAULT '';

ALTER TABLE models ADD COLUMN match_prefix INTEGER NOT NULL DEFAULT 0;
