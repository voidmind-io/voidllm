import type { MeResponse } from '../hooks/useMe'

/** True when the user may view organization-wide data (org_admin or system_admin). */
export function isOrgAdmin(me: Pick<MeResponse, 'role' | 'is_system_admin'> | undefined): boolean {
  if (!me) return false
  return me.role === 'org_admin' || me.role === 'system_admin' || me.is_system_admin === true
}

type TeamActor = Pick<MeResponse, 'role' | 'is_system_admin' | 'teams'>

/** True when the user has a team_admin membership in at least one team. */
export function adminsAnyTeam(me: Pick<MeResponse, 'teams'> | undefined): boolean {
  return me?.teams?.some((t) => t.role === 'team_admin') === true
}

/** True when the user may manage the given team: org admin, system admin, or team_admin of that team. */
export function isTeamAdminOf(me: TeamActor | undefined, teamId: string): boolean {
  if (!me) return false
  if (isOrgAdmin(me)) return true
  return me.teams?.some((t) => t.team_id === teamId && t.role === 'team_admin') === true
}
