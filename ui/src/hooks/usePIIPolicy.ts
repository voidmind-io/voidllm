import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'
import { resolveRange } from '../lib/timeRange'
import type { UsageRange } from '../lib/timeRange'

export type PIIScope = 'org' | 'team'
export type PIITermType = 'NAME' | 'ORG' | 'LOCATION' | 'CUSTOM'
export type PIIRuleKey = 'checksums' | 'german_ids' | 'names' | 'ip_addresses'

export interface PIITerm {
  term: string
  type: PIITermType
}

/** Stored policy document. An absent field is inherited, which differs from false. */
export interface PIIPolicy {
  enabled?: boolean
  rules?: Partial<Record<PIIRuleKey, boolean>>
  always_mask?: PIITerm[]
  never_mask?: string[]
  ner?: {
    min_score?: number
    common_word_min_score?: number
    context_rule?: boolean
  }
}

/** Resolved policy. The term lists are present only for callers who may read them. */
export interface PIIPolicyView {
  enabled: boolean
  rules: Record<PIIRuleKey, boolean>
  always_mask?: PIITerm[]
  always_mask_count: number
  never_mask?: string[]
  never_mask_count: number
  ner: { min_score: number; common_word_min_score: number; context_rule: boolean }
}

export interface PIIPolicyResponse {
  scope: PIIScope
  /** False without the pii_governance license feature: stored policies are not applied. */
  active: boolean
  configured: boolean
  version: number
  /** Opaque token of the stored state, sent back in If-Match on writes. */
  revision: string
  /** Whether model based name recognition is set up on this instance. */
  model_detection: boolean
  updated_at?: string
  updated_by?: string
  policy: PIIPolicy
  inherited: PIIPolicyView
  effective: PIIPolicyView
  /** Field path (e.g. "rules.names") to the level that fixes it. */
  locked_by: Record<string, 'global' | 'org'>
}

export interface PIIEffectiveResponse {
  active: boolean
  model_detection: boolean
  effective: PIIPolicyView
}

export interface PIIStatsResponse {
  from: string
  to: string
  group_by: 'type' | 'team' | 'model'
  total: number
  totals: { key: string; count: number }[]
  daily: { day: string; type: string; count: number }[]
}

const scopePath = (scope: PIIScope, id: string) => `/${scope === 'org' ? 'orgs' : 'teams'}/${id}`

const policyKey = (scope: PIIScope, id: string) => ['pii-policy', scope, id] as const

/** Stored, inherited and effective policy. Requires org admin (org) or team admin (team). */
export function usePIIPolicy(scope: PIIScope, id: string) {
  return useQuery({
    queryKey: policyKey(scope, id),
    queryFn: ({ signal }) =>
      apiClient<PIIPolicyResponse>(`${scopePath(scope, id)}/pii-policy`, { signal }),
    enabled: !!id,
  })
}

/** Effective policy only, readable by every member. */
export function useEffectivePIIPolicy(scope: PIIScope, id: string) {
  return useQuery({
    queryKey: ['pii-policy', scope, id, 'effective'],
    queryFn: ({ signal }) =>
      apiClient<PIIEffectiveResponse>(`${scopePath(scope, id)}/pii-policy/effective`, { signal }),
    enabled: !!id,
  })
}

const ifMatch = (revision: string) => ({ 'If-Match': `"${revision}"` })

/** Replaces the whole policy document, if it is still at the given revision. */
export function useSavePIIPolicy(scope: PIIScope, id: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ policy, revision }: { policy: PIIPolicy; revision: string }) =>
      apiClient<PIIPolicyResponse>(`${scopePath(scope, id)}/pii-policy`, {
        method: 'PUT',
        headers: ifMatch(revision),
        body: JSON.stringify(policy),
      }),
    onSuccess: (saved) => {
      queryClient.setQueryData(policyKey(scope, id), saved)
      // Teams inherit from their org, so every cached policy may be stale.
      return queryClient.invalidateQueries({ queryKey: ['pii-policy'] })
    },
  })
}

export function useDeletePIIPolicy(scope: PIIScope, id: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (revision: string) =>
      apiClient<void>(`${scopePath(scope, id)}/pii-policy`, {
        method: 'DELETE',
        headers: ifMatch(revision),
      }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['pii-policy'] }),
  })
}

/** Replacement counts for a range. The server never stores the replaced values. */
export function usePIIStats(
  scope: PIIScope,
  id: string,
  range: UsageRange,
  groupBy: 'type' | 'team' | 'model',
) {
  return useQuery({
    queryKey: ['pii-stats', scope, id, range, groupBy],
    queryFn: ({ signal }) => {
      const { from, to } = resolveRange(range)
      const query = new URLSearchParams({ from, to, group_by: groupBy })
      return apiClient<PIIStatsResponse>(`${scopePath(scope, id)}/pii/stats?${query.toString()}`, {
        signal,
      })
    },
    enabled: !!id,
    staleTime: 60_000,
  })
}

/** Bounds the pagination so a misbehaving cursor cannot loop forever. */
const MAX_TEAM_PAGES = 50

/** Team id to name for the org's teams, to label statistics groups. */
export function useTeamNames(orgId: string, enabled: boolean) {
  return useQuery({
    queryKey: ['teams', orgId, 'names'],
    queryFn: async ({ signal }) => {
      const names: Record<string, string> = {}
      let cursor: string | undefined
      for (let i = 0; i < MAX_TEAM_PAGES; i++) {
        const params = new URLSearchParams({ limit: '100' })
        if (cursor) params.set('cursor', cursor)
        const page = await apiClient<{
          data: { id: string; name: string }[]
          has_more: boolean
          next_cursor?: string
        }>(`/orgs/${orgId}/teams?${params.toString()}`, { signal })
        for (const team of page.data) names[team.id] = team.name
        cursor = page.has_more ? page.next_cursor : undefined
        if (!cursor) break
      }
      return names
    },
    enabled: enabled && !!orgId,
    staleTime: 60_000,
  })
}
