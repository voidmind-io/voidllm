-- Migration: 0026_tokens_per_minute.up.sql
-- Description: Adds a tokens-per-minute limit to organizations, teams,
-- api_keys and org_memberships, next to the existing requests-per-minute
-- limits. 0 = unlimited. BIGINT is used because INTEGER is 32 bit on
-- PostgreSQL.
--
-- ALTER TABLE ADD COLUMN follows the precedent in 0022_cost_limits.up.sql and
-- is supported unchanged on both SQLite and PostgreSQL.

ALTER TABLE organizations
    ADD COLUMN tokens_per_minute BIGINT NOT NULL DEFAULT 0;

ALTER TABLE teams
    ADD COLUMN tokens_per_minute BIGINT NOT NULL DEFAULT 0;

ALTER TABLE api_keys
    ADD COLUMN tokens_per_minute BIGINT NOT NULL DEFAULT 0;

ALTER TABLE org_memberships
    ADD COLUMN tokens_per_minute BIGINT NOT NULL DEFAULT 0;
