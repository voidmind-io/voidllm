-- Migration: 0029_mcp_tool_calls_personal.up.sql
-- Description: Marks MCP tool call events that went to a personal (user
-- scoped) server so usage reports can redact the server alias and tool name
-- of personal servers for everyone but the owner. 1 = personal server,
-- 0 = shared server. Existing rows predate personal servers and stay 0.

ALTER TABLE mcp_tool_calls ADD COLUMN server_personal INTEGER NOT NULL DEFAULT 0;
