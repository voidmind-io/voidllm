-- Migration: 0030_mcp_oauth_hardening.down.sql
-- Description: Reverses 0030_mcp_oauth_hardening.up.sql.

ALTER TABLE mcp_servers DROP COLUMN oauth_scopes_from_discovery;

ALTER TABLE mcp_servers DROP COLUMN oauth_redirect_uri;

ALTER TABLE mcp_oauth_clients DROP COLUMN redirect_uri;

ALTER TABLE mcp_servers DROP COLUMN oauth_generation;

ALTER TABLE mcp_user_tokens DROP COLUMN refresh_lease_until;

ALTER TABLE mcp_user_tokens DROP COLUMN refresh_lease_owner;

ALTER TABLE mcp_user_tokens DROP COLUMN version;
