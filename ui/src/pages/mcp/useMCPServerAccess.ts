import { useCallback, useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import apiClient from '../../api/client'
import { useMe } from '../../hooks/useMe'
import { useMyMCPServers } from '../../hooks/useMCPOAuth'
import { useOrgMCPServers } from '../../hooks/useMCPServers'
import type { MCPServerResponse } from '../../hooks/useMCPServers'
import { adminsAnyTeam, isOrgAdmin as hasOrgAdminRole, isTeamAdminOf } from '../../lib/roles'

/** What the caller may do with MCP servers, by role and ownership. */
export function useMCPServerRights() {
  const { data: me, isError, refetch } = useMe()
  const orgId = me?.org_id ?? ''
  const isSystemAdmin = me?.is_system_admin === true
  const isOrgAdmin = hasOrgAdminRole(me)
  const isTeamAdmin = isOrgAdmin || adminsAnyTeam(me)
  const personalEnabled = me?.mcp_personal_servers_enabled === true
  const canCreate = isTeamAdmin || (personalEnabled && orgId !== '')

  // Whether the caller may manage a server: by role for shared scopes, as the
  // owner for a personal server.
  const manages = useCallback(
    (row: MCPServerResponse): boolean =>
      (row.scope === 'global' && isSystemAdmin) ||
      (row.scope === 'org' && isOrgAdmin) ||
      (row.scope === 'team' && !!row.team_id && isTeamAdminOf(me, row.team_id)) ||
      (row.scope === 'user' && row.owner_user_id !== undefined && row.owner_user_id === me?.id),
    [me, isSystemAdmin, isOrgAdmin],
  )

  return {
    me,
    meError: isError,
    refetchMe: refetch,
    orgId,
    isSystemAdmin,
    isOrgAdmin,
    isTeamAdmin,
    personalEnabled,
    canCreate,
    manages,
  }
}

/** yaml and built-in servers cannot be edited, toggled or deleted through the Admin API. */
export function isStoredThroughApi(server: MCPServerResponse): boolean {
  return server.source !== 'yaml' && server.source !== 'builtin'
}

/** The servers the list shows to the caller. */
export function useVisibleMCPServers() {
  const { data: me } = useMe()
  const orgId = me?.org_id ?? ''
  const isSystemAdmin = me?.is_system_admin === true

  // System admins without an org use the global list; everyone else uses the org-scoped
  // list which returns global + org + team servers visible to the caller.
  const useGlobal = isSystemAdmin && !orgId
  const global = useQuery({
    queryKey: ['mcp-servers'],
    queryFn: ({ signal }) => apiClient<MCPServerResponse[]>('/mcp-servers', { signal }),
    enabled: useGlobal,
  })
  const org = useOrgMCPServers(orgId)

  // The org list leaves out the caller's deactivated personal servers; the
  // personal list has them, so merge by id and let it win.
  const { data: myServers } = useMyMCPServers()
  const base = useGlobal ? global : org
  const baseServers = base.data
  const servers = useMemo(() => {
    if (baseServers === undefined) return undefined
    const mine = Array.isArray(myServers) ? myServers : []
    if (mine.length === 0) return baseServers
    const byId = new Map(baseServers.map((x) => [x.id, x]))
    for (const x of mine) byId.set(x.id, x)
    return Array.from(byId.values())
  }, [baseServers, myServers])

  return {
    servers,
    isLoading: base.isLoading,
    isFetching: base.isFetching,
    isError: base.isError,
    refetch: base.refetch,
  }
}
