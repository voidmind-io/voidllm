import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'
import { fetchAllPages } from '../api/allPages'

export interface OrgListItem {
  id: string
  name: string
  slug: string
  timezone: string | null
  daily_token_limit: number
  monthly_token_limit: number
  requests_per_minute: number
  tokens_per_minute: number
  requests_per_day: number
  member_count: number
  team_count: number
  created_at: string
  updated_at: string
}

export interface OrgsSummary {
  total: number
  members: number
  teams: number
}

interface PaginatedOrgs {
  data: OrgListItem[]
  summary?: OrgsSummary
  has_more: boolean
  next_cursor?: string
}

export interface CreateOrgParams {
  name: string
  slug: string
}

export function useOrgs(cursor?: string, opts?: { summary?: boolean }) {
  const summary = opts?.summary ?? false
  const params = new URLSearchParams({ limit: '20' })
  if (cursor) params.set('cursor', cursor)
  if (summary) params.set('summary', 'true')
  return useQuery({
    queryKey: ['orgs', cursor, summary],
    queryFn: ({ signal }) => apiClient<PaginatedOrgs>(`/orgs?${params}`, { signal }),
  })
}

/** Every organization, for pickers and lists without paging. */
export function useAllOrgs() {
  return useQuery({
    queryKey: ['orgs', 'all'],
    queryFn: async ({ signal }) => ({ data: await fetchAllPages<OrgListItem>('/orgs', signal) }),
  })
}

export function useCreateOrg() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (params: CreateOrgParams) =>
      apiClient<OrgListItem>('/orgs', {
        method: 'POST',
        body: JSON.stringify(params),
      }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['orgs'] }),
  })
}

export function useDeleteOrg() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (orgId: string) =>
      apiClient<void>(`/orgs/${orgId}`, { method: 'DELETE' }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['orgs'] }),
  })
}
