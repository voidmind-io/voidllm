import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import type { NetworkMode } from '@tanstack/react-query'
import apiClient from '../api/client'
import { invalidateMCPViewerQueries } from './useMCPServers'

export interface TeamResponse {
  id: string
  org_id: string
  name: string
  slug: string
  member_count: number
  key_count: number
  daily_token_limit: number
  monthly_token_limit: number
  daily_cost_limit?: string
  monthly_cost_limit?: string
  requests_per_minute: number
  tokens_per_minute: number
  requests_per_day: number
  created_at: string
  updated_at: string
}

export interface TeamsSummary {
  total: number
  members: number
  keys: number
}

interface PaginatedTeams {
  data: TeamResponse[]
  summary?: TeamsSummary
  has_more: boolean
  next_cursor?: string
}

export interface CreateTeamParams {
  name: string
  slug: string
  daily_token_limit?: number
  monthly_token_limit?: number
  daily_cost_limit?: string
  monthly_cost_limit?: string
  requests_per_minute?: number
  tokens_per_minute?: number
  requests_per_day?: number
}

export function useTeam(orgId: string, teamId: string) {
  return useQuery({
    queryKey: ['teams', orgId, 'detail', teamId],
    queryFn: ({ signal }) => apiClient<TeamResponse>(`/orgs/${orgId}/teams/${teamId}`, { signal }),
    enabled: !!orgId && !!teamId,
  })
}

export function useUpdateTeam(orgId: string, teamId: string, { networkMode }: { networkMode?: NetworkMode } = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: (params: Partial<CreateTeamParams>) =>
      apiClient<TeamResponse>(`/orgs/${orgId}/teams/${teamId}`, {
        method: 'PATCH',
        body: JSON.stringify(params),
      }),
    onSuccess: (updated, params) => {
      // The name appears in the MCP server list, partly taken from /me.
      if (params.name !== undefined) {
        queryClient.invalidateQueries({ queryKey: ['mcp-servers'] })
        queryClient.invalidateQueries({ queryKey: ['me'] })
      }
      queryClient.setQueryData(['teams', orgId, 'detail', teamId], updated)
      queryClient.invalidateQueries({ queryKey: ['budget-status'] })
      queryClient.invalidateQueries({ queryKey: ['teams', orgId] })
    },
  })
}

export function useTeams(orgId: string, cursor?: string, opts?: { summary?: boolean }) {
  const summary = opts?.summary ?? false
  const params = new URLSearchParams({ limit: '20' })
  if (cursor) params.set('cursor', cursor)
  if (summary) params.set('summary', 'true')
  return useQuery({
    queryKey: ['teams', orgId, cursor, summary],
    queryFn: ({ signal }) => apiClient<PaginatedTeams>(`/orgs/${orgId}/teams?${params}`, { signal }),
    enabled: !!orgId,
  })
}

/** Upper bound of pages read for the names, so a broken cursor cannot loop forever. */
const TEAM_NAME_PAGES = 20

/**
 * Names of all teams of the organization by team id, read page by page. This
 * is the only query with this key, so every page reads the same shape from it.
 */
export function useTeamNames(orgId: string, enabled: boolean) {
  return useQuery({
    queryKey: ['teams', orgId, 'names'],
    queryFn: async ({ signal }) => {
      const names: Record<string, string> = {}
      let cursor = ''
      for (let page = 0; page < TEAM_NAME_PAGES; page++) {
        const params = new URLSearchParams({ limit: '100' })
        if (cursor) params.set('cursor', cursor)
        let res: PaginatedTeams
        try {
          res = await apiClient<PaginatedTeams>(`/orgs/${orgId}/teams?${params}`, { signal })
        } catch (err) {
          // A later page that fails does not take the names already read.
          if (page === 0 || signal.aborted) throw err
          break
        }
        for (const team of res.data) names[team.id] = team.name
        if (!res.has_more || !res.next_cursor) break
        cursor = res.next_cursor
      }
      return names
    },
    enabled: enabled && !!orgId,
    staleTime: 60_000,
  })
}

export function useCreateTeam(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (params: CreateTeamParams) =>
      apiClient<TeamResponse>(`/orgs/${orgId}/teams`, {
        method: 'POST',
        body: JSON.stringify(params),
      }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['teams', orgId] })
      queryClient.invalidateQueries({ queryKey: ['dashboard-stats'] })
    },
  })
}

export function useDeleteTeam(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (teamId: string) =>
      apiClient<void>(`/orgs/${orgId}/teams/${teamId}`, { method: 'DELETE' }),
    onSuccess: () => {
      // Its servers and memberships are deleted with it.
      invalidateMCPViewerQueries(queryClient)
      queryClient.invalidateQueries({ queryKey: ['teams', orgId] })
      queryClient.invalidateQueries({ queryKey: ['dashboard-stats'] })
    },
  })
}
