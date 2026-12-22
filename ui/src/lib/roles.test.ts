import { describe, it, expect } from 'vitest'
import { isOrgAdmin, isTeamAdminOf, adminsAnyTeam } from './roles'

describe('isOrgAdmin', () => {
  it('accepts org_admin, system_admin role and is_system_admin flag', () => {
    expect(isOrgAdmin({ role: 'org_admin', is_system_admin: false })).toBe(true)
    expect(isOrgAdmin({ role: 'system_admin', is_system_admin: false })).toBe(true)
    expect(isOrgAdmin({ role: 'member', is_system_admin: true })).toBe(true)
  })

  it('rejects members and undefined', () => {
    expect(isOrgAdmin({ role: 'member', is_system_admin: false })).toBe(false)
    expect(isOrgAdmin({ role: 'team_admin', is_system_admin: false })).toBe(false)
    expect(isOrgAdmin(undefined)).toBe(false)
  })
})

const teams = [
  { team_id: 't1', name: 'One', role: 'team_admin' as const },
  { team_id: 't2', name: 'Two', role: 'member' as const },
]

describe('isTeamAdminOf', () => {
  it('is true for the team where the user is team_admin only', () => {
    const me = { role: 'member', is_system_admin: false, teams }
    expect(isTeamAdminOf(me, 't1')).toBe(true)
    expect(isTeamAdminOf(me, 't2')).toBe(false)
    expect(isTeamAdminOf(me, 't3')).toBe(false)
  })

  it('is true for org and system admins on any team', () => {
    expect(isTeamAdminOf({ role: 'org_admin', is_system_admin: false }, 'x')).toBe(true)
    expect(isTeamAdminOf({ role: 'member', is_system_admin: true }, 'x')).toBe(true)
  })

  it('ignores a legacy org-level team_admin role and undefined', () => {
    expect(isTeamAdminOf({ role: 'team_admin', is_system_admin: false, teams: [] }, 't1')).toBe(false)
    expect(isTeamAdminOf(undefined, 't1')).toBe(false)
  })
})

describe('adminsAnyTeam', () => {
  it('detects any team_admin entry', () => {
    expect(adminsAnyTeam({ teams })).toBe(true)
    expect(adminsAnyTeam({ teams: [teams[1]] })).toBe(false)
    expect(adminsAnyTeam({ teams: [] })).toBe(false)
    expect(adminsAnyTeam({})).toBe(false)
    expect(adminsAnyTeam(undefined)).toBe(false)
  })
})
