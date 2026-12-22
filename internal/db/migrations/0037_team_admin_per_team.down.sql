-- Migration: 0037_team_admin_per_team.down.sql
-- Description: Reverses 0037_team_admin_per_team.up.sql. The original org-level
-- team_admin assignments cannot be reconstructed safely (team admins promoted
-- here are indistinguishable from ones that existed before), so nothing is undone.

SELECT 1;
