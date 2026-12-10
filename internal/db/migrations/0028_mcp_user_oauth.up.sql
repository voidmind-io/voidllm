-- Migration: 0028_mcp_user_oauth.up.sql
-- Description: Personal MCP servers and per-user OAuth login.
--
-- 1. mcp_servers gains a personal scope (owner_user_id, together with the
--    owner's org_id and team_id NULL) and the OAuth authorization-code client
--    fields. The scope-aware alias unique index is rebuilt to include
--    owner_user_id so two users may each own a personal server with the same
--    alias.
-- 2. mcp_user_tokens stores one encrypted token set per (server, user). The
--    binding_* columns record the server configuration the tokens were issued
--    for; tokens are unusable once the server's binding changes.
-- 3. mcp_oauth_states holds single-use authorization state (hashed state,
--    encrypted PKCE verifier) in the database so it is multi-instance safe.
-- 4. organizations gains the mcp_personal_servers_enabled switch.
-- 5. mcp_oauth_clients stores clients obtained via dynamic client
--    registration (RFC 7591), one per (server, authorization server issuer).
--
-- Enum-like TEXT columns carry no CHECK constraint (see
-- 0019_mcp_protocol_version.up.sql); allowed values are validated in Go.
-- All ADD COLUMN statements are NOT NULL DEFAULT or nullable, which both
-- SQLite (modernc.org/sqlite ships 3.45+) and PostgreSQL accept unchanged.
-- Timestamps are TEXT (canonical RFC3339 UTC); ids are UUIDv7 set by Go.


-- =============================================================================
-- 1. MCP SERVERS
-- =============================================================================
-- owner_user_id: NULL for global/org/team servers; set for personal servers.
-- oauth_client_mode: '' | 'cimd' | 'dcr' | 'manual'.
-- oauth_resource: RFC 8707 resource indicator sent in authorization/token requests.
-- owner_user_id deliberately has no inline REFERENCES users(id): SQLite cannot
-- DROP COLUMN a column used in a foreign key, which would break the down
-- migration. Referential integrity is enforced in Go.

ALTER TABLE mcp_servers
    ADD COLUMN owner_user_id TEXT;

ALTER TABLE mcp_servers
    ADD COLUMN oauth_client_mode TEXT NOT NULL DEFAULT '';

ALTER TABLE mcp_servers
    ADD COLUMN oauth_issuer TEXT NOT NULL DEFAULT '';

ALTER TABLE mcp_servers
    ADD COLUMN oauth_authorization_endpoint TEXT NOT NULL DEFAULT '';

ALTER TABLE mcp_servers
    ADD COLUMN oauth_resource TEXT NOT NULL DEFAULT '';

ALTER TABLE mcp_servers
    ADD COLUMN oauth_revocation_endpoint TEXT NOT NULL DEFAULT '';

-- Rebuild the alias uniqueness index with the owner dimension. NULLs are
-- mapped to '' via coalesce so they compare equal.
DROP INDEX idx_mcp_servers_alias_scope;

CREATE UNIQUE INDEX idx_mcp_servers_alias_scope
    ON mcp_servers (coalesce(org_id, ''), coalesce(team_id, ''), coalesce(owner_user_id, ''), alias)
    WHERE deleted_at IS NULL;

-- "List my personal servers" and offboarding lookups. Partial: most rows are
-- not personal.
CREATE INDEX idx_mcp_servers_owner
    ON mcp_servers (owner_user_id)
    WHERE owner_user_id IS NOT NULL AND deleted_at IS NULL;


-- =============================================================================
-- 2. MCP USER TOKENS
-- =============================================================================
-- access_token_enc / refresh_token_enc are AES-256-GCM encrypted with AAD
-- 'mcp_user_token:<server_id>:<user_id>'.
-- status: 'connected' | 'refresh_failed'.
-- expires_at: canonical RFC3339 UTC; NULL when the token response carried no expiry.

CREATE TABLE mcp_user_tokens (
    id                  TEXT PRIMARY KEY,
    server_id           TEXT NOT NULL REFERENCES mcp_servers(id) ON DELETE CASCADE,
    user_id             TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    access_token_enc    TEXT NOT NULL,
    refresh_token_enc   TEXT,
    token_type          TEXT NOT NULL DEFAULT 'Bearer',
    scopes              TEXT NOT NULL DEFAULT '',
    expires_at          TEXT,
    binding_issuer      TEXT NOT NULL DEFAULT '',
    binding_token_url   TEXT NOT NULL DEFAULT '',
    binding_client_id   TEXT NOT NULL DEFAULT '',
    binding_resource    TEXT NOT NULL DEFAULT '',
    binding_server_url  TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'connected',
    created_at          TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,

    UNIQUE (server_id, user_id)
);

-- "Connected accounts" listing per user. (server_id, user_id) is already
-- covered by the UNIQUE constraint.
CREATE INDEX idx_mcp_user_tokens_user
    ON mcp_user_tokens (user_id);


-- =============================================================================
-- 3. MCP OAUTH STATES
-- =============================================================================
-- state_hash: SHA-256 hex of the opaque state value; the raw state is never
-- stored. code_verifier_enc: AES-256-GCM encrypted PKCE verifier.
-- redirect_path: UI path to return to after the callback. used_at is set on
-- first use (single use). Expired/used rows are purged periodically.

CREATE TABLE mcp_oauth_states (
    id                TEXT PRIMARY KEY,
    state_hash        TEXT NOT NULL UNIQUE,
    server_id         TEXT NOT NULL REFERENCES mcp_servers(id) ON DELETE CASCADE,
    user_id           TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    org_id            TEXT NOT NULL,
    code_verifier_enc TEXT NOT NULL,
    redirect_path     TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at        TEXT NOT NULL,
    used_at           TEXT
);

-- Periodic cleanup of expired states
CREATE INDEX idx_mcp_oauth_states_expires
    ON mcp_oauth_states (expires_at);


-- =============================================================================
-- 4. ORGANIZATIONS
-- =============================================================================
-- 1 = members may create personal MCP servers (default), 0 = disabled.
-- No CHECK constraint, mirroring models.match_prefix (0027): a column used in
-- a CHECK cannot be dropped on SQLite.

ALTER TABLE organizations
    ADD COLUMN mcp_personal_servers_enabled INTEGER NOT NULL DEFAULT 1;


-- =============================================================================
-- 5. MCP OAUTH CLIENTS
-- =============================================================================
-- Clients registered via DCR, one per MCP server and authorization server.
-- client_secret_enc / registration_access_token_enc are AES-256-GCM encrypted;
-- NULL for public clients / servers that issue no registration access token.

CREATE TABLE mcp_oauth_clients (
    id                            TEXT PRIMARY KEY,
    server_id                     TEXT NOT NULL REFERENCES mcp_servers(id) ON DELETE CASCADE,
    issuer                        TEXT NOT NULL,
    client_id                     TEXT NOT NULL,
    client_secret_enc             TEXT,
    registration_access_token_enc TEXT,
    created_at                    TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,

    UNIQUE (server_id, issuer)
);
