import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import type { NetworkMode } from '@tanstack/react-query'
import apiClient from '../api/client'

export interface OrgResponse {
  id: string
  name: string
  slug: string
  timezone: string | null
  daily_token_limit: number
  monthly_token_limit: number
  /** Decimal string, "0.00" = unlimited. */
  daily_cost_limit?: string
  monthly_cost_limit?: string
  requests_per_minute: number
  tokens_per_minute: number
  requests_per_day: number
  /** Whether members may create personal MCP servers. */
  mcp_personal_servers_enabled: boolean
  created_at: string
  updated_at: string
}

export interface UpdateOrgParams {
  name?: string
  slug?: string
  daily_token_limit?: number
  monthly_token_limit?: number
  /** Decimal string, "0" = unlimited. */
  daily_cost_limit?: string
  monthly_cost_limit?: string
  requests_per_minute?: number
  tokens_per_minute?: number
  requests_per_day?: number
  mcp_personal_servers_enabled?: boolean
}

export function useOrg(orgId: string, opts?: { enabled?: boolean }) {
  return useQuery({
    queryKey: ['org', orgId],
    queryFn: ({ signal }) => apiClient<OrgResponse>(`/orgs/${orgId}`, { signal }),
    enabled: !!orgId && (opts?.enabled ?? true),
    staleTime: 5 * 60 * 1000,
  })
}

export function useUpdateOrg(orgId: string, { networkMode }: { networkMode?: NetworkMode } = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: (params: UpdateOrgParams) =>
      apiClient<OrgResponse>(`/orgs/${orgId}`, {
        method: 'PATCH',
        body: JSON.stringify(params),
      }),
    onSuccess: (data) => {
      queryClient.setQueryData(['org', orgId], data)
      queryClient.invalidateQueries({ queryKey: ['budget-status'] })
      queryClient.invalidateQueries({ queryKey: ['me'] })
    },
  })
}
