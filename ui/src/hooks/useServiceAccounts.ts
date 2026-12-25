import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'
import { fetchAllPages } from '../api/allPages'

export interface ServiceAccountResponse {
  id: string
  name: string
  org_id: string
  team_id?: string | null
  created_by: string
  created_at: string
  updated_at: string
  key_count: number
}

export interface ServiceAccountsSummary {
  total: number
  org_scoped: number
  team_scoped: number
}

interface PaginatedServiceAccounts {
  data: ServiceAccountResponse[]
  summary?: ServiceAccountsSummary
  has_more: boolean
  next_cursor?: string
}

export interface CreateServiceAccountParams {
  name: string
  team_id?: string
}

export function useServiceAccounts(orgId: string, cursor?: string, opts?: { summary?: boolean }) {
  const summary = opts?.summary ?? false
  const params = new URLSearchParams({ limit: '20' })
  if (cursor) params.set('cursor', cursor)
  if (summary) params.set('summary', 'true')
  return useQuery({
    queryKey: ['service-accounts', orgId, cursor, summary],
    queryFn: ({ signal }) =>
      apiClient<PaginatedServiceAccounts>(`/orgs/${orgId}/service-accounts?${params}`, { signal }),
    enabled: !!orgId,
  })
}

/** Every service account of the organization, for pickers. */
export function useAllServiceAccounts(orgId: string) {
  return useQuery({
    queryKey: ['service-accounts', orgId, 'all'],
    queryFn: async ({ signal }) => ({
      data: await fetchAllPages<ServiceAccountResponse>(`/orgs/${orgId}/service-accounts`, signal),
    }),
    enabled: !!orgId,
  })
}

export function useCreateServiceAccount(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (params: CreateServiceAccountParams) =>
      apiClient<ServiceAccountResponse>(`/orgs/${orgId}/service-accounts`, {
        method: 'POST',
        body: JSON.stringify(params),
      }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['service-accounts', orgId] })
    },
  })
}

export function useDeleteServiceAccount(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (saId: string) =>
      apiClient<void>(`/orgs/${orgId}/service-accounts/${saId}`, { method: 'DELETE' }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['service-accounts', orgId] })
    },
  })
}

export function useUpdateServiceAccount(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ saId, name }: { saId: string; name: string }) =>
      apiClient<ServiceAccountResponse>(`/orgs/${orgId}/service-accounts/${saId}`, {
        method: 'PATCH',
        body: JSON.stringify({ name }),
      }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['service-accounts', orgId] })
    },
  })
}
