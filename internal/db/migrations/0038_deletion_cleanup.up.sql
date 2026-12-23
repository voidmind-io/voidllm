-- Migration: 0038_deletion_cleanup.up.sql
-- Description: Removes what earlier versions left behind when an organization,
-- team or user was deleted, and clears the stored credentials of deleted MCP
-- servers. The deletions are permanent.
-- A global server (no org, team or owner) never matches the first statement,
-- and nothing of a live organization, team or user is changed.
-- Every statement is safe to repeat.

-- Live servers whose org, team or owner is deleted are soft-deleted.
UPDATE mcp_servers
SET deleted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP, is_active = 0
WHERE deleted_at IS NULL
  AND (
      org_id IN (SELECT id FROM organizations WHERE deleted_at IS NOT NULL)
      OR team_id IN (SELECT id FROM teams WHERE deleted_at IS NOT NULL)
      OR owner_user_id IN (SELECT id FROM users WHERE deleted_at IS NOT NULL)
  );

-- No deleted server keeps a credential.
UPDATE mcp_servers
SET auth_token_enc = NULL, oauth_client_secret_enc = NULL
WHERE deleted_at IS NOT NULL
  AND (auth_token_enc IS NOT NULL OR oauth_client_secret_enc IS NOT NULL);

DELETE FROM mcp_user_tokens
WHERE server_id IN (SELECT id FROM mcp_servers WHERE deleted_at IS NOT NULL);

DELETE FROM mcp_oauth_states
WHERE server_id IN (SELECT id FROM mcp_servers WHERE deleted_at IS NOT NULL);

DELETE FROM mcp_oauth_clients
WHERE server_id IN (SELECT id FROM mcp_servers WHERE deleted_at IS NOT NULL);

DELETE FROM mcp_server_tools
WHERE server_id IN (SELECT id FROM mcp_servers WHERE deleted_at IS NOT NULL);

-- Sign-ins of deleted users on servers that stay.
DELETE FROM mcp_user_tokens
WHERE user_id IN (SELECT id FROM users WHERE deleted_at IS NOT NULL);

DELETE FROM mcp_oauth_states
WHERE user_id IN (SELECT id FROM users WHERE deleted_at IS NOT NULL);

-- SSO configurations (with their client secret) and alert channels (with their
-- destination and signing secret) of deleted organizations.
DELETE FROM org_sso_config
WHERE org_id IN (SELECT id FROM organizations WHERE deleted_at IS NOT NULL);

DELETE FROM budget_alert_channels
WHERE org_id IN (SELECT id FROM organizations WHERE deleted_at IS NOT NULL);

-- Pending sign-ins started from a deleted org, also those for global servers.
DELETE FROM mcp_oauth_states
WHERE org_id IN (SELECT id FROM organizations WHERE deleted_at IS NOT NULL);

-- PII policies of deleted orgs (org and team scope) and of deleted teams: their
-- settings, term lists and author are permanently removed. The empty rows stay,
-- soft-deleted and one version higher, because the policy cache orders its reads
-- by the sum of all policy versions. Rows that are already empty are left alone.
UPDATE pii_policies
SET policy = '{}', terms_encrypted = NULL, updated_by = NULL,
    deleted_at = COALESCE(deleted_at, CAST(CURRENT_TIMESTAMP AS TEXT)),
    version = version + 1
WHERE (org_id IN (SELECT id FROM organizations WHERE deleted_at IS NOT NULL)
       OR team_id IN (SELECT id FROM teams WHERE deleted_at IS NOT NULL))
  AND (deleted_at IS NULL OR policy <> '{}' OR terms_encrypted IS NOT NULL OR updated_by IS NOT NULL);
