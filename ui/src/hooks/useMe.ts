import { useQuery } from '@tanstack/react-query'
import apiClient from '../api/client'

/** The caller's role inside one team. */
export type TeamRole = 'team_admin' | 'member'

/** One team membership of the caller, as returned by /me. */
export interface MeTeam {
  team_id: string
  name: string
  role: TeamRole
}

export interface MeResponse {
  id: string
  email: string
  display_name: string
  role: string
  org_id?: string
  is_system_admin: boolean
  /** ISO 4217 code used for cost limits and budgets, e.g. "USD". */
  currency?: string
  /** Whether the caller's org lets members add personal MCP servers. Always read from /me, never from the login response. */
  mcp_personal_servers_enabled: boolean
  /** Teams the caller belongs to with the role in each team. */
  teams?: MeTeam[]
}

export function useMe() {
  return useQuery({
    queryKey: ['me'],
    queryFn: ({ signal }) => apiClient<MeResponse>('/me', { signal }),
    staleTime: 5 * 60 * 1000,
  })
}
