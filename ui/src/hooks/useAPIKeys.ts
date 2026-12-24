import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient, { ApiError } from '../api/client'
import { captureSession, SessionEndedError } from '../lib/session'
import { sameModels } from '../lib/utils'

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
    queryFn: ({ signal }) => apiClient<APIKeyResponse>(keyUrl(orgId, keyId), { signal }),
    enabled: !!orgId && !!keyId,
    // The read after a save must fail while offline, not wait with the form locked.
    networkMode: 'always',
  })
}

function keyUrl(orgId: string, keyId: string, suffix: '' | '/model-access' | '/rotate' = ''): string {
  return `/orgs/${orgId}/keys/${encodeURIComponent(keyId)}${suffix}`
}

interface ModelAccess {
  models: string[]
}

function getKeyModelAccess(orgId: string, keyId: string, signal?: AbortSignal) {
  return apiClient<ModelAccess>(keyUrl(orgId, keyId, '/model-access'), { signal })
}

function putKeyModelAccess(orgId: string, keyId: string, models: string[]) {
  return apiClient<ModelAccess>(keyUrl(orgId, keyId, '/model-access'), {
    method: 'PUT',
    body: JSON.stringify({ models }),
  })
}

/**
 * For a flow of several requests: the returned check throws once the session it
 * started with has ended, so that nothing more is sent under another one.
 */
function sessionGuard(): () => void {
  const ended = captureSession()
  return () => {
    if (ended()) throw new SessionEndedError()
  }
}

/** The key's own model allowlist; empty means no restriction. Org admins only. */
export function useKeyModelAccess(orgId: string, keyId: string, enabled: boolean) {
  return useQuery({
    queryKey: keyAccessQueryKey(orgId, keyId),
    queryFn: ({ signal }) => getKeyModelAccess(orgId, keyId, signal),
    enabled: enabled && !!orgId && !!keyId,
  })
}

/**
 * Replaces the allowlist, unless the stored one is no longer the list the edit
 * started from. The result is the list stored afterwards, and whether that is
 * somebody else's.
 */
export function useSetKeyModelAccess(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode: 'always',
    mutationFn: async ({ keyId, from, models }: { keyId: string; from: string[]; models: string[] }) => {
      const stillSignedIn = sessionGuard()
      const current = await getKeyModelAccess(orgId, keyId)
      if (!sameModels(current.models, from)) return { models: current.models, changedElsewhere: true }
      stillSignedIn()
      const written = await putKeyModelAccess(orgId, keyId, models)
      stillSignedIn()
      const fresh = await getKeyModelAccess(orgId, keyId).catch(() => written)
      stillSignedIn()
      // The write's response is what was sent, as the server names the models.
      return { models: fresh.models, changedElsewhere: !sameModels(fresh.models, written.models) }
    },
    onSuccess: async ({ models }, { keyId }) => {
      const queryKey = keyAccessQueryKey(orgId, keyId)
      // A refetch still under way may answer with the list from before.
      await queryClient.cancelQueries({ queryKey })
      queryClient.setQueryData(queryKey, { models })
    },
  })
}

/** How far the model restriction of a new key has come. */
export type Restriction =
  | { state: 'pending' | 'restricted' }
  /** unknown: no answer says whether the restriction was stored. */
  | { state: 'failed'; reason: string; unknown: boolean }

/** A new or rotated key, with the plaintext the server returns only once. */
export interface CreatedSecret {
  id: string
  key: string
  expiresAt?: string | null
  /** Set when a model restriction was asked for with the new key. */
  restriction?: Restriction
}

/**
 * Whether the server may have done what was asked although no answer says so: a
 * lost or late response, or a gateway that gave up waiting.
 */
export function outcomeUnknown(err: unknown): boolean {
  if (err instanceof SessionEndedError) return false
  return !(err instanceof ApiError) || err.status === 0 || [502, 503, 504].includes(err.status)
}

/**
 * Creates a key and then, when models are given, restricts it to them. The
 * plaintext goes to reveal only, as soon as the key exists and again once the
 * restriction has settled. Neither the mutation's result nor its variables hold
 * it, so it never enters the React Query cache.
 */
export function useCreateAPIKey(orgId: string, reveal: (secret: CreatedSecret) => void) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode: 'always',
    mutationFn: async ({ params, models }: { params: CreateAPIKeyParams; models?: string[] }) => {
      const stillSignedIn = sessionGuard()
      const { key, ...created } = await apiClient<APIKeyResponse>(`/orgs/${orgId}/keys`, {
        method: 'POST',
        body: JSON.stringify(params),
      })
      const secret: CreatedSecret = { id: created.id, key: key ?? '', expiresAt: created.expires_at }
      if (!models || models.length === 0) {
        reveal(secret)
        return { ...created, restriction: undefined }
      }
      reveal({ ...secret, restriction: { state: 'pending' } })
      let restriction: Restriction = { state: 'restricted' }
      try {
        stillSignedIn()
        await putKeyModelAccess(orgId, created.id, models)
      } catch (err) {
        const reason = err instanceof Error ? err.message : 'Unknown error'
        restriction = { state: 'failed', reason, unknown: outcomeUnknown(err) }
      }
      reveal({ ...secret, restriction })
      return { ...created, restriction }
    },
    // Also after a failure: the key may exist although no answer arrived.
    onSettled: () => {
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
    networkMode: 'always',
    mutationFn: (keyId: string) => apiClient<void>(keyUrl(orgId, keyId), { method: 'DELETE' }),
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
      apiClient<APIKeyResponse>(keyUrl(orgId, keyId), {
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
  new_key: { id: string; key?: string; expires_at?: string | null }
}

/** Rotates a key. As with creating, the plaintext goes to reveal only. */
export function useRotateAPIKey(orgId: string, reveal: (secret: CreatedSecret) => void) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode: 'always',
    mutationFn: async (keyId: string) => {
      const { new_key } = await apiClient<RotateKeyResponse>(keyUrl(orgId, keyId, '/rotate'), { method: 'POST' })
      reveal({ id: new_key.id, key: new_key.key ?? '', expiresAt: new_key.expires_at })
      return { id: new_key.id }
    },
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ['api-keys', orgId] })
      queryClient.invalidateQueries({ queryKey: ['teams', orgId] })
      queryClient.invalidateQueries({ queryKey: ['service-accounts', orgId] })
      queryClient.invalidateQueries({ queryKey: ['dashboard-stats'] })
    },
  })
}
