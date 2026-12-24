import { useCallback } from 'react'
import { useMe } from '../../hooks/useMe'
import { useManagedMCPServers } from '../../hooks/useMCPServers'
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
  const { data: me, isError: meError, refetch: refetchMe } = useMe()
  const orgId = me?.org_id ?? ''
  const list = useManagedMCPServers(orgId, me !== undefined && (orgId !== '' || me.is_system_admin))
  const meFailed = meError && me === undefined

  return {
    servers: list.data,
    isLoading: me === undefined ? !meError : list.isLoading,
    /** True when there is nothing to show because a request failed. */
    isError: meFailed || (list.isError && list.data === undefined),
    refetch: () => {
      if (meFailed) void refetchMe()
      else void list.refetch()
    },
  }
}
