-- Migration: 0029_mcp_tool_calls_personal.down.sql
-- Description: Reverses 0029_mcp_tool_calls_personal.up.sql.
-- ALTER TABLE DROP COLUMN requires SQLite 3.35+ (modernc.org/sqlite ships
-- 3.45+) and is standard on all supported PostgreSQL versions.

ALTER TABLE mcp_tool_calls DROP COLUMN server_personal;
