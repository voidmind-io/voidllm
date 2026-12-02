-- Migration: 0025_budget_alerts.down.sql
-- Description: Reverses 0025_budget_alerts.up.sql. Dropping a table also drops
-- its indexes.

DROP TABLE IF EXISTS budget_alert_events;
DROP TABLE IF EXISTS budget_alert_channels;
