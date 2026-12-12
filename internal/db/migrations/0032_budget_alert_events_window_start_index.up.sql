-- Retention purges budget_alert_events by window_start. The existing indexes
-- lead with org_id, (status, next_attempt_at) or the UNIQUE key's channel_id,
-- so none of them can serve a plain window_start range scan.
CREATE INDEX IF NOT EXISTS idx_budget_alert_events_window_start
  ON budget_alert_events (window_start);
