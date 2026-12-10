-- Migration: 0030_mcp_oauth_hardening.up.sql
-- Description: Cross-instance coordination for per-user MCP OAuth.
--
-- 1. mcp_user_tokens gains a version (incremented on every grant, refresh and
--    status change) and a refresh lease, so that only one instance at a time
--    calls the token endpoint for a (server, user) and a stale writer can
--    never overwrite or mark failed a newer grant.
-- 2. mcp_servers gains oauth_generation, incremented whenever a binding change
--    purges the server's OAuth state, so an authorization started before the
--    change can never complete after it.

ALTER TABLE mcp_user_tokens
    ADD COLUMN version INTEGER NOT NULL DEFAULT 0;

ALTER TABLE mcp_user_tokens
    ADD COLUMN refresh_lease_owner TEXT NOT NULL DEFAULT '';

ALTER TABLE mcp_user_tokens
    ADD COLUMN refresh_lease_until TEXT;

ALTER TABLE mcp_servers
    ADD COLUMN oauth_generation INTEGER NOT NULL DEFAULT 0;
