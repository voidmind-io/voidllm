-- Migration: 0036_pii_governance.up.sql
-- Description: PII governance. pii_policies holds per-org and per-team PII
-- policy documents (changeable at runtime); pii_usage_hourly holds hourly
-- detection counts per PII type (counts only, never any content).
--
-- The migration runner applies one dialect-neutral file to both SQLite and
-- PostgreSQL, so timestamps are TEXT with CURRENT_TIMESTAMP (canonical RFC3339
-- UTC text written by the application), matching 0025_budget_alerts.up.sql.


-- =============================================================================
-- 1. PII POLICIES
-- =============================================================================
-- scope 'org': team_id is NULL and the row is the org-wide policy.
-- scope 'team': team_id is set and the row tightens the org policy for one team.
-- policy: JSON document with every setting EXCEPT the term lists.
-- terms_encrypted: AES-256-GCM encrypted JSON of the always_mask / never_mask
-- term lists (they can contain customer names), same scheme as
-- models.api_key_encrypted. NULL when the policy has no terms.
-- version: incremented on every write, part of the engine span-cache key.

CREATE TABLE pii_policies (
    id               TEXT PRIMARY KEY,
    scope            TEXT NOT NULL,
    org_id           TEXT NOT NULL REFERENCES organizations(id),
    team_id          TEXT REFERENCES teams(id),
    policy           TEXT NOT NULL DEFAULT '{}',
    terms_encrypted  TEXT,
    version          INTEGER NOT NULL DEFAULT 1,
    created_at       TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at       TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_by       TEXT REFERENCES users(id),
    deleted_at       TEXT,
    CHECK (scope IN ('org', 'team')),
    CHECK ((scope = 'org' AND team_id IS NULL) OR (scope = 'team' AND team_id IS NOT NULL))
);

-- At most one live org-scope policy per org
CREATE UNIQUE INDEX idx_pii_policies_org
    ON pii_policies (org_id)
    WHERE scope = 'org' AND deleted_at IS NULL;

-- At most one live policy per team
CREATE UNIQUE INDEX idx_pii_policies_team
    ON pii_policies (team_id)
    WHERE scope = 'team' AND deleted_at IS NULL;


-- =============================================================================
-- 2. PII USAGE HOURLY
-- =============================================================================
-- Hourly detection counts per org + team + model + PII type. Counts only.
-- Same conventions as usage_hourly: team_id defaults to '' (not NULL) so the
-- composite primary key can serve as the upsert conflict target, and
-- bucket_hour has the same text format as usage_hourly.bucket_hour.
-- Upsert: INSERT ... ON CONFLICT (org_id, team_id, model_name, pii_type,
-- bucket_hour) DO UPDATE SET detection_count = pii_usage_hourly.detection_count
-- + excluded.detection_count.
-- pii_type: engine type name, e.g. EMAIL, IBAN, NAME.

CREATE TABLE pii_usage_hourly (
    org_id           TEXT NOT NULL,
    team_id          TEXT NOT NULL DEFAULT '',
    model_name       TEXT NOT NULL,
    pii_type         TEXT NOT NULL,
    bucket_hour      TEXT NOT NULL,
    detection_count  INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (org_id, team_id, model_name, pii_type, bucket_hour)
);

-- Stats queries per org in a time range, and retention purge by hour
CREATE INDEX idx_pii_usage_hourly_org ON pii_usage_hourly (org_id, bucket_hour);
CREATE INDEX idx_pii_usage_hourly_hour ON pii_usage_hourly (bucket_hour);
