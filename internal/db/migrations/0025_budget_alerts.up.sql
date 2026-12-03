-- Migration: 0025_budget_alerts.up.sql
-- Description: Budget alerting. budget_alert_channels holds per-org delivery
-- targets (generic webhook, Slack, Microsoft Teams); budget_alert_events is the
-- dedupe ledger and delivery history for fired alerts.
--
-- The migration runner applies one dialect-neutral file to both SQLite and
-- PostgreSQL, so timestamps are TEXT with CURRENT_TIMESTAMP and booleans are
-- INTEGER with a CHECK, matching 0004_mcp_gateway.up.sql.


-- =============================================================================
-- 1. BUDGET ALERT CHANNELS
-- =============================================================================
-- url_enc and signing_secret_enc are AES-256-GCM encrypted via
-- VOIDLLM_ENCRYPTION_KEY (Slack/Teams URLs embed secrets). signing_secret_enc
-- is '' for kinds that do not sign (slack, teams).
-- thresholds: JSON array of integer percentages, e.g. [80,100].
-- scopes: JSON array subset of org/team/user/key; '[]' means all scopes.

CREATE TABLE budget_alert_channels (
    id                  TEXT PRIMARY KEY,
    org_id              TEXT NOT NULL REFERENCES organizations(id),
    name                TEXT NOT NULL,
    kind                TEXT NOT NULL,                      -- 'webhook' | 'slack' | 'teams'
    url_enc             TEXT NOT NULL,
    signing_secret_enc  TEXT NOT NULL DEFAULT '',
    thresholds          TEXT NOT NULL DEFAULT '[80,100]',
    scopes              TEXT NOT NULL DEFAULT '[]',
    enabled             INTEGER NOT NULL DEFAULT 1,
    created_at          TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at          TEXT,
    CHECK (kind IN ('webhook', 'slack', 'teams')),
    CHECK (enabled IN (0, 1))
);

-- Admin listing and evaluator lookup of an org's active channels
CREATE INDEX idx_budget_alert_channels_org
    ON budget_alert_channels (org_id)
    WHERE deleted_at IS NULL;


-- =============================================================================
-- 2. BUDGET ALERT EVENTS
-- =============================================================================
-- One row per (channel, subject, metric, window instance, threshold). The
-- UNIQUE constraint is the dedupe claim: INSERT ... ON CONFLICT DO NOTHING,
-- and only the inserter sends. Denormalized, no foreign keys (survives
-- channel deletion, same philosophy as usage_events).
-- metric: 'tokens' | 'cost'; budget_window: 'daily' | 'monthly'
-- (named budget_window because WINDOW is a reserved word in PostgreSQL).
-- scope_name: display name of the scope when the alert fired, for the history view.
-- status: 'pending' | 'sent' | 'failed' | 'cancelled'
-- last_error_code: static error code only, never upstream response text.
-- Outbox: the claim inserts the event as pending with its metadata-only
-- payload (JSON, no secrets) and next_attempt_at. Any instance may lease a due
-- pending row (lease_until/lease_owner) and deliver it; an expired lease can be
-- taken over, so a crashed instance never strands an alert. All timestamps are
-- canonical RFC3339 UTC text, so they compare as strings.

CREATE TABLE budget_alert_events (
    id               TEXT PRIMARY KEY,
    org_id           TEXT NOT NULL,
    channel_id       TEXT NOT NULL,
    scope            TEXT NOT NULL,
    scope_id         TEXT NOT NULL,
    scope_name       TEXT NOT NULL DEFAULT '',
    metric           TEXT NOT NULL,
    budget_window    TEXT NOT NULL,
    window_start     TEXT NOT NULL,
    threshold        INTEGER NOT NULL,
    status           TEXT NOT NULL DEFAULT 'pending',
    attempts         INTEGER NOT NULL DEFAULT 0,
    last_error_code  TEXT NOT NULL DEFAULT '',
    payload          TEXT NOT NULL DEFAULT '',
    next_attempt_at  TEXT NOT NULL DEFAULT '',
    lease_until      TEXT,
    lease_owner      TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    sent_at          TEXT,

    UNIQUE (channel_id, scope, scope_id, metric, budget_window, window_start, threshold)
);

-- History listing per org, newest first, and retention purge by created_at
CREATE INDEX idx_budget_alert_events_org
    ON budget_alert_events (org_id, created_at);

-- Dispatcher lookup of due pending events
CREATE INDEX idx_budget_alert_events_due
    ON budget_alert_events (status, next_attempt_at);
