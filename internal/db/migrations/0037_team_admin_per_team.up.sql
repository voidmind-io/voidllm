-- Migration: 0037_team_admin_per_team.up.sql
-- Description: Team admin rights now come only from team_memberships.role.
-- The org-level role 'team_admin' in org_memberships.role is retired. Users
-- who held it keep their admin rights by becoming team_admin in every team of
-- that org they already belong to, then drop to 'member' at org level.
-- org_memberships and team_memberships have no deleted_at; teams and
-- organizations do, and rows of soft-deleted teams or organizations are left alone.

UPDATE team_memberships
SET role = 'team_admin'
WHERE role <> 'team_admin'
  AND team_id IN (
      SELECT t.id
      FROM teams t
      WHERE t.deleted_at IS NULL
        AND EXISTS (
            SELECT 1
            FROM organizations o
            WHERE o.id = t.org_id
              AND o.deleted_at IS NULL
        )
        AND EXISTS (
            SELECT 1
            FROM org_memberships om
            WHERE om.org_id = t.org_id
              AND om.user_id = team_memberships.user_id
              AND om.role = 'team_admin'
        )
  );

UPDATE org_memberships
SET role = 'member'
WHERE role = 'team_admin';
