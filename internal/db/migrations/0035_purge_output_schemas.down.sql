-- Migration: 0035_purge_output_schemas.down.sql
-- Description: Reverses 0035_purge_output_schemas.up.sql. The purged rows were
-- an inferred cache and are not restorable; clearing the table again keeps the
-- down migration idempotent.

DELETE FROM output_schemas;
