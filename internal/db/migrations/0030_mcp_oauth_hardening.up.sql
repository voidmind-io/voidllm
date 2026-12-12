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
-- 3. mcp_oauth_clients records the redirect URI a client was registered with,
--    so a registration is reused only for sign-ins that send that same URI.

ALTER TABLE mcp_user_tokens
    ADD COLUMN version INTEGER NOT NULL DEFAULT 0;

ALTER TABLE mcp_user_tokens
    ADD COLUMN refresh_lease_owner TEXT NOT NULL DEFAULT '';

ALTER TABLE mcp_user_tokens
    ADD COLUMN refresh_lease_until TEXT;

ALTER TABLE mcp_servers
    ADD COLUMN oauth_generation INTEGER NOT NULL DEFAULT 0;

ALTER TABLE mcp_oauth_clients
    ADD COLUMN redirect_uri TEXT NOT NULL DEFAULT '';

-- 4. mcp_servers records the redirect URI a sign-in sends, as of the last
--    discovery. An administrator who registered a client by hand registered
--    exactly this URI upstream; a sign-in refuses to send another one.
ALTER TABLE mcp_servers
    ADD COLUMN oauth_redirect_uri TEXT NOT NULL DEFAULT '';

-- 5. oauth_scopes_from_discovery records that the scopes of a server came from
--    the authorization server's metadata (1) and not from an administrator (0):
--    only discovered scopes are replaced when the server moves to another
--    provider.
ALTER TABLE mcp_servers
    ADD COLUMN oauth_scopes_from_discovery INTEGER NOT NULL DEFAULT 0;
