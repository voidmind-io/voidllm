import { useCallback } from 'react'
import { useMe } from '../../hooks/useMe'
import { isRefused, useManagedMCPServers } from '../../hooks/useMCPServers'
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
  const { data: me, isError: meError, fetchStatus: meFetch, refetch: refetchMe } = useMe()
  const orgId = me?.org_id ?? ''
  const enabled = me !== undefined && (orgId !== '' || me.is_system_admin)
  const teamRoles = (me?.teams ?? []).map((t) => `${t.team_id}:${t.role}`).sort()
  const viewer = [me?.role, me?.is_system_admin, ...teamRoles].join(' ')
  const list = useManagedMCPServers(orgId, viewer, enabled)
  const meFailed = meError && me === undefined
  const servers = Array.isArray(list.data) ? list.data : undefined

  return {
    servers,
    isLoading: me === undefined ? !meError : enabled && list.isPending,
    /** The first load waits for the connection to come back. */
    isPaused: me === undefined ? meFetch === 'paused' : enabled && list.isPending && list.fetchStatus === 'paused',
    /** True when there is nothing to show because a request failed. */
    isError: meFailed || (list.isError && servers === undefined),
    isRefused: isRefused(list.data),
    /** The rows are from before a request that failed. */
    isStale: servers !== undefined && (list.isError || list.fetchStatus === 'paused'),
    refetch: () => {
      // The role may be what changed.
      void refetchMe()
      if (!meFailed) void list.refetch()
    },
  }
}
