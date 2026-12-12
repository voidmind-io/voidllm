-- Migration: 0034_mcp_oauth_client_registration.up.sql
-- Description: Per-server preference for how VoidLLM identifies itself to the
-- authorization server of an MCP server with per-user OAuth: 'auto' (client ID
-- metadata document when publicly reachable, otherwise dynamic registration),
-- 'cimd' or 'dcr'.

ALTER TABLE mcp_servers
    ADD COLUMN oauth_client_registration TEXT NOT NULL DEFAULT 'auto';
