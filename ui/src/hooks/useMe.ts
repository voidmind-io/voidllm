import { useQuery } from '@tanstack/react-query'
import apiClient from '../api/client'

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
  mcp_personal_servers_enabled?: boolean
}

export function useMe() {
  return useQuery({
    queryKey: ['me'],
    queryFn: ({ signal }) => apiClient<MeResponse>('/me', { signal }),
    staleTime: 5 * 60 * 1000,
  })
}
