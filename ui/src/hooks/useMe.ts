import { useCallback, useSyncExternalStore } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { QueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'
import type { ThemePreference } from '../lib/theme'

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
  /** Stored UI theme preference; null until the user chooses one. */
  theme?: ThemePreference | null
  /** Whether the caller's org lets members add personal MCP servers. Always read from /me, never from the login response. */
  mcp_personal_servers_enabled: boolean
  /** Teams the caller belongs to with the role in each team. */
  teams?: MeTeam[]
}

const meQuery = {
  queryKey: ['me'],
  queryFn: ({ signal }: { signal: AbortSignal }) => apiClient<MeResponse>('/me', { signal }),
}

export function useMe({ refetchOnMount, enabled = true }: { refetchOnMount?: 'always'; enabled?: boolean } = {}) {
  return useQuery({
    ...meQuery,
    staleTime: 5 * 60 * 1000,
    refetchOnMount,
    enabled,
  })
}

/** /me as the server has it now, for a decision that must not rest on a cached answer. */
export async function fetchMe(queryClient: QueryClient): Promise<MeResponse> {
  // A request already under way may answer with what was true before this call.
  await queryClient.cancelQueries({ queryKey: meQuery.queryKey })
  // Offline it must fail rather than wait.
  return queryClient.fetchQuery({ ...meQuery, staleTime: 0, retry: false, networkMode: 'always' })
}

/** How often /me has been read, so that one can wait for a read after a given moment. */
export function meReadCount(queryClient: QueryClient): number {
  return queryClient.getQueryState(meQuery.queryKey)?.dataUpdateCount ?? 0
}

/** meReadCount, rendering again after every successful read, whoever asked for it. */
export function useMeReadCount(): number {
  const queryClient = useQueryClient()
  const subscribe = useCallback((changed: () => void) => queryClient.getQueryCache().subscribe(changed), [queryClient])
  return useSyncExternalStore(subscribe, () => meReadCount(queryClient))
}
