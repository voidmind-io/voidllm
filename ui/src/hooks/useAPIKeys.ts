import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'

export interface APIKeyResponse {
  id: string
  key?: string
  key_hint: string
  key_type: string
  name: string
  org_id: string
  team_id: string | null
  user_id: string | null
  service_account_id: string | null
  daily_token_limit: number
  monthly_token_limit: number
  daily_cost_limit?: string
  monthly_cost_limit?: string
  requests_per_minute: number
  tokens_per_minute: number
  requests_per_day: number
  expires_at: string | null
  last_used_at: string | null
  created_by: string
  created_at: string
  updated_at: string
}

export interface KeysSummary {
  total: number
  active: number
  expiring_soon: number
}

export interface PaginatedKeys {
  data: APIKeyResponse[]
  summary?: KeysSummary
  has_more: boolean
  next_cursor?: string
}

export interface CreateAPIKeyParams {
  name: string
  key_type: string
  team_id?: string
  user_id?: string
  service_account_id?: string
  expires_at?: string
  daily_token_limit?: number
  monthly_token_limit?: number
  daily_cost_limit?: string
  monthly_cost_limit?: string
  requests_per_minute?: number
  tokens_per_minute?: number
  requests_per_day?: number
}

export function useAPIKeys(orgId: string, cursor?: string, opts?: { summary?: boolean }) {
  const summary = opts?.summary ?? false
  const params = new URLSearchParams({ limit: '20' })
  if (cursor) params.set('cursor', cursor)
  if (summary) params.set('summary', 'true')
  return useQuery({
    queryKey: ['api-keys', orgId, cursor, summary],
    queryFn: ({ signal }) => apiClient<PaginatedKeys>(`/orgs/${orgId}/keys?${params}`, { signal }),
    enabled: !!orgId,
  })
}

export function apiKeyQueryKey(orgId: string, keyId: string) {
  return ['api-keys', orgId, 'detail', keyId] as const
}

function keyAccessQueryKey(orgId: string, keyId: string) {
  return ['api-keys', orgId, 'model-access', keyId] as const
}

/** One key, read by its id. Visibility is decided by the backend. */
export function useAPIKey(orgId: string, keyId: string) {
  return useQuery({
    queryKey: apiKeyQueryKey(orgId, keyId),
    queryFn: ({ signal }) => apiClient<APIKeyResponse>(`/orgs/${orgId}/keys/${encodeURIComponent(keyId)}`, { signal }),
    enabled: !!orgId && !!keyId,
  })
}

/** The key's own model allowlist; empty means no restriction. Org admins only. */
export function useKeyModelAccess(orgId: string, keyId: string, enabled: boolean) {
  return useQuery({
    queryKey: keyAccessQueryKey(orgId, keyId),
    queryFn: ({ signal }) =>
      apiClient<{ models: string[] }>(`/orgs/${orgId}/keys/${encodeURIComponent(keyId)}/model-access`, { signal }),
    enabled: enabled && !!orgId && !!keyId,
  })
}

function putKeyModelAccess(orgId: string, keyId: string, models: string[]) {
  return apiClient<{ models: string[] }>(`/orgs/${orgId}/keys/${encodeURIComponent(keyId)}/model-access`, {
    method: 'PUT',
    body: JSON.stringify({ models }),
  })
}

export function useSetKeyModelAccess(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode: 'always',
    mutationFn: ({ keyId, models }: { keyId: string; models: string[] }) => putKeyModelAccess(orgId, keyId, models),
    onSuccess: (data, { keyId }) => queryClient.setQueryData(keyAccessQueryKey(orgId, keyId), data),
  })
}

/** A new or rotated key, with the plaintext the server returns only once. */
export interface CreatedSecret {
  id: string
  key: string
  /** Why the requested model restriction was not saved; the key is then unrestricted. */
  restrictError?: string
}

/**
 * Creates a key and then, when models are given, restricts it to them. The
 * plaintext goes to reveal only: neither the mutation's result nor its
 * variables hold it, so it never enters the React Query cache.
 */
export function useCreateAPIKey(orgId: string, reveal: (secret: CreatedSecret) => void) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode: 'always',
    mutationFn: async ({ params, models }: { params: CreateAPIKeyParams; models?: string[] }) => {
      const { key, ...created } = await apiClient<APIKeyResponse>(`/orgs/${orgId}/keys`, {
        method: 'POST',
        body: JSON.stringify(params),
      })
      let restrictError: string | undefined
      if (models && models.length > 0) {
        try {
          await putKeyModelAccess(orgId, created.id, models)
        } catch (err) {
          restrictError = err instanceof Error ? err.message : 'Unknown error'
        }
      }
      reveal({ id: created.id, key: key ?? '', restrictError })
      return { ...created, restrictError }
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['api-keys', orgId] })
      queryClient.invalidateQueries({ queryKey: ['teams', orgId] })
      queryClient.invalidateQueries({ queryKey: ['service-accounts', orgId] })
      queryClient.invalidateQueries({ queryKey: ['dashboard-stats'] })
      queryClient.invalidateQueries({ queryKey: ['budget-status'] })
    },
  })
}

export function useDeleteAPIKey(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (keyId: string) =>
      apiClient<void>(`/orgs/${orgId}/keys/${keyId}`, { method: 'DELETE' }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['api-keys', orgId] })
      queryClient.invalidateQueries({ queryKey: ['teams', orgId] })
      queryClient.invalidateQueries({ queryKey: ['service-accounts', orgId] })
      queryClient.invalidateQueries({ queryKey: ['dashboard-stats'] })
      queryClient.invalidateQueries({ queryKey: ['budget-status'] })
    },
  })
}

export function useUpdateAPIKey(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode: 'always',
    mutationFn: ({ keyId, params }: { keyId: string; params: Record<string, unknown> }) =>
      apiClient<APIKeyResponse>(`/orgs/${orgId}/keys/${keyId}`, {
        method: 'PATCH',
        body: JSON.stringify(params),
      }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['api-keys', orgId] })
      queryClient.invalidateQueries({ queryKey: ['teams', orgId] })
      queryClient.invalidateQueries({ queryKey: ['service-accounts', orgId] })
      queryClient.invalidateQueries({ queryKey: ['dashboard-stats'] })
      queryClient.invalidateQueries({ queryKey: ['budget-status'] })
    },
  })
}

interface RotateKeyResponse {
  new_key: { id: string; key?: string }
}

/** Rotates a key. As with creating, the plaintext goes to reveal only. */
export function useRotateAPIKey(orgId: string, reveal: (secret: CreatedSecret) => void) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode: 'always',
    mutationFn: async (keyId: string) => {
      const { new_key } = await apiClient<RotateKeyResponse>(`/orgs/${orgId}/keys/${keyId}/rotate`, { method: 'POST' })
      reveal({ id: new_key.id, key: new_key.key ?? '' })
      return { id: new_key.id }
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['api-keys', orgId] })
      queryClient.invalidateQueries({ queryKey: ['teams', orgId] })
      queryClient.invalidateQueries({ queryKey: ['service-accounts', orgId] })
      queryClient.invalidateQueries({ queryKey: ['dashboard-stats'] })
    },
  })
}
