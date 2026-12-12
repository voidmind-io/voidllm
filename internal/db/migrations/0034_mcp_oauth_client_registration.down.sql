-- Migration: 0034_mcp_oauth_client_registration.down.sql
-- Description: Reverses 0034_mcp_oauth_client_registration.up.sql.

ALTER TABLE mcp_servers DROP COLUMN oauth_client_registration;
