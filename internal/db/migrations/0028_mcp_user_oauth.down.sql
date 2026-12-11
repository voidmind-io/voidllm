-- Migration: 0028_mcp_user_oauth.down.sql
-- Description: Reverses 0028_mcp_user_oauth.up.sql.
-- ALTER TABLE DROP COLUMN requires SQLite 3.35+ (modernc.org/sqlite ships
-- 3.45+) and is standard on all supported PostgreSQL versions, following the
-- precedent in 0011_model_fallback_chains.down.sql. Indexes covering a column
-- are dropped before the column. Personal (owner_user_id) servers are deleted
-- first so that restoring the old alias index cannot hit a uniqueness
-- violation and no personal server leaks into the shared scopes.

DROP TABLE IF EXISTS mcp_oauth_clients;

DROP TABLE IF EXISTS mcp_oauth_states;

DROP TABLE IF EXISTS mcp_user_tokens;

ALTER TABLE organizations DROP COLUMN mcp_personal_servers_enabled;

DELETE FROM org_mcp_access WHERE server_id IN (SELECT id FROM mcp_servers WHERE owner_user_id IS NOT NULL);
DELETE FROM team_mcp_access WHERE server_id IN (SELECT id FROM mcp_servers WHERE owner_user_id IS NOT NULL);
DELETE FROM key_mcp_access WHERE server_id IN (SELECT id FROM mcp_servers WHERE owner_user_id IS NOT NULL);
DELETE FROM mcp_tool_blocklist WHERE server_id IN (SELECT id FROM mcp_servers WHERE owner_user_id IS NOT NULL);
DELETE FROM output_schemas WHERE server_id IN (SELECT id FROM mcp_servers WHERE owner_user_id IS NOT NULL);
DELETE FROM mcp_server_tools WHERE server_id IN (SELECT id FROM mcp_servers WHERE owner_user_id IS NOT NULL);
DELETE FROM mcp_servers WHERE owner_user_id IS NOT NULL;

DROP INDEX IF EXISTS idx_mcp_servers_owner;

DROP INDEX idx_mcp_servers_alias_scope;

CREATE UNIQUE INDEX idx_mcp_servers_alias_scope
    ON mcp_servers (coalesce(org_id, ''), coalesce(team_id, ''), alias)
    WHERE deleted_at IS NULL;

ALTER TABLE mcp_servers DROP COLUMN oauth_revocation_endpoint;

ALTER TABLE mcp_servers DROP COLUMN oauth_resource;

ALTER TABLE mcp_servers DROP COLUMN oauth_authorization_endpoint;

ALTER TABLE mcp_servers DROP COLUMN oauth_issuer;

ALTER TABLE mcp_servers DROP COLUMN oauth_client_mode;

ALTER TABLE mcp_servers DROP COLUMN owner_user_id;
