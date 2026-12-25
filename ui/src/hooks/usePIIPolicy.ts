// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient, { ApiError, apiStatus } from '../api/client'
import { resolveRange } from '../lib/timeRange'
import type { UsageRange } from '../lib/timeRange'
import { useLicense } from './useLicense'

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
  org_id: string
  /**
   * Whether the answering instance enforces exactly the stored state, of the
   * organization and for a team also of the team. False while it has not loaded
   * a change. It says nothing about the license: stored policies apply without one.
   */
  active: boolean
  /**
   * A stored policy that applies to this scope cannot be read. Requests that
   * need the filter are refused until it is replaced or removed.
   */
  unreadable?: boolean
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
  /** Left out while unreadable is set: no policy applies then. */
  effective?: PIIPolicyView
  /** Field path (e.g. "rules.names") to the level that fixes it. */
  locked_by: Record<string, 'global' | 'org'>
}

export interface PIIEffectiveResponse {
  /** As in PIIPolicyResponse, like unreadable and effective. */
  active: boolean
  unreadable?: boolean
  model_detection: boolean
  effective?: PIIPolicyView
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

/** How often to ask again while the instance does not enforce the stored state yet. */
const NOT_IN_FORCE_REFETCH_MS = 10_000

const untilInForce = (query: { state: { data?: { active: boolean } } }) =>
  query.state.data?.active === false ? NOT_IN_FORCE_REFETCH_MS : false

/**
 * Whether the license allows creating and changing policies and reading the
 * statistics. Stored policies apply, can be read and can be removed without it.
 * licensed is undefined until the license is known.
 */
export function usePIIGovernance() {
  const { data, isError, refetch } = useLicense()
  const licensed = data ? data.features?.includes('pii_governance') === true : undefined
  return { licensed, isError, refetch }
}

/** Stored, inherited and effective policy. Requires org admin (org) or team admin (team). */
export function usePIIPolicy(scope: PIIScope, id: string) {
  return useQuery({
    queryKey: policyKey(scope, id),
    queryFn: ({ signal }) =>
      apiClient<PIIPolicyResponse>(`${scopePath(scope, id)}/pii-policy`, { signal }),
    enabled: !!id,
    refetchInterval: untilInForce,
  })
}

/**
 * Effective policy only, readable by every member. A lookup asks each time it is
 * needed and does not poll: it is for a page that polls another policy query.
 */
export function useEffectivePIIPolicy(scope: PIIScope, id: string, { lookup = false } = {}) {
  return useQuery({
    queryKey: ['pii-policy', scope, id, 'effective'],
    queryFn: ({ signal }) =>
      apiClient<PIIEffectiveResponse>(`${scopePath(scope, id)}/pii-policy/effective`, { signal }),
    enabled: !!id,
    refetchInterval: lookup ? false : untilInForce,
    refetchOnMount: lookup ? 'always' : true,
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
    onError: (err) => {
      // The page's view of the organization policy is out of date.
      if (err instanceof ApiError && err.code === 'pii_policy_org_unreadable') {
        return queryClient.invalidateQueries({ queryKey: ['pii-policy'] })
      }
    },
  })
}

export function useDeletePIIPolicy(scope: PIIScope, id: string) {
  const queryClient = useQueryClient()
  return useMutation({
    // 202 instead of 204: removed, but the instance does not enforce that yet.
    mutationFn: async (revision: string) => {
      const status = await apiStatus(`${scopePath(scope, id)}/pii-policy`, {
        method: 'DELETE',
        headers: ifMatch(revision),
      })
      return { applied: status !== 202 }
    },
    onSuccess: async (_, revision) => {
      await queryClient.invalidateQueries({ queryKey: ['pii-policy'] })
      // A policy that could not be reloaded, or that no page is showing, is
      // still cached and would be shown as stored on the next visit.
      const queryKey = policyKey(scope, id)
      if (queryClient.getQueryData<PIIPolicyResponse>(queryKey)?.revision === revision) {
        await queryClient.resetQueries({ queryKey, exact: true })
      }
    },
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
