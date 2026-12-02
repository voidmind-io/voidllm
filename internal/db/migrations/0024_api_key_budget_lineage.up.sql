-- Migration: 0024_api_key_budget_lineage.up.sql
-- Description: Adds budget_key_id to api_keys so a rotated key shares the
-- daily and monthly token and cost budget of the key it replaced. Budget
-- counters are keyed by this ID instead of the key's own ID.
--
-- NULL means the key's budget is keyed by its own id, which is the case for
-- every existing key and for every key that was never created by a rotation.
-- A key created by a rotation stores the root of its lineage, so a chain of
-- rotations all point at the first key. The column is deliberately not a
-- foreign key: the root key may be soft-deleted or purged while its
-- successors live on, and usage_events.key_id is not a foreign key either.
--
-- ALTER TABLE ADD COLUMN with a nullable column and no default is supported
-- unchanged on both SQLite (modernc.org/sqlite ships 3.45+) and all
-- PostgreSQL versions, following the precedent in 0022_cost_limits.up.sql.

ALTER TABLE api_keys ADD COLUMN budget_key_id TEXT;
