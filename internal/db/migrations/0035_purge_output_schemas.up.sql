-- Migration: 0035_purge_output_schemas.up.sql
-- Description: Output schemas are inferred caches. Those stored before Code
-- Mode unwrapped tool results describe the JSON-RPC envelope instead of the
-- tool's own result, so they are dropped and inferred again from the next call.

DELETE FROM output_schemas;
