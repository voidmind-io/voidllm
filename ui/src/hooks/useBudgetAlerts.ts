// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'

export type BudgetAlertKind = 'webhook' | 'slack' | 'teams'
export type BudgetAlertScope = 'org' | 'team' | 'user' | 'key'

export interface BudgetAlertChannel {
  id: string
  name: string
  kind: BudgetAlertKind
  url_hint: string
  has_signing_secret: boolean
  thresholds: number[]
  scopes: string[]
  enabled: boolean
  created_at: string
  updated_at: string
}

/** Channel returned from create/rotate; signing_secret is shown exactly once. */
export interface BudgetAlertChannelWithSecret extends BudgetAlertChannel {
  signing_secret?: string
}

export interface CreateBudgetAlertParams {
  name: string
  kind: BudgetAlertKind
  url: string
  thresholds?: number[]
  scopes?: string[]
  enabled?: boolean
}

export interface UpdateBudgetAlertParams {
  name?: string
  /** Omit or leave empty to keep the stored URL. */
  url?: string
  thresholds?: number[]
  scopes?: string[]
  enabled?: boolean
  rotate_signing_secret?: boolean
}

/**
 * Outcome of a test delivery. error is coarse on purpose: "" when ok,
 * "http_error" when the destination answered with status_code, and
 * "unreachable" for anything else.
 */
export interface BudgetAlertTestResult {
  ok: boolean
  status_code: number
  error: string
}

export interface BudgetAlertEvent {
  id: string
  channel_id: string
  channel_name: string
  scope: string
  scope_id: string
  scope_name: string
  metric: string
  window: string
  threshold: number
  status: string
  attempts: number
  last_error_code: string
  created_at: string
  sent_at: string | null
}

const channelsKey = (orgId: string) => ['budget-alerts', orgId] as const
const eventsKey = (orgId: string) => ['budget-alert-events', orgId] as const

/** List the org's budget alert channels. */
export function useBudgetAlerts(orgId: string, options?: { enabled?: boolean }) {
  return useQuery({
    queryKey: channelsKey(orgId),
    queryFn: ({ signal }) =>
      apiClient<{ data: BudgetAlertChannel[] }>(`/orgs/${orgId}/budget-alerts`, { signal }),
    enabled: !!orgId && (options?.enabled ?? true),
    retry: false,
  })
}

/** Recent alert delivery events for the org. */
export function useBudgetAlertEvents(orgId: string, limit = 50, options?: { enabled?: boolean }) {
  return useQuery({
    queryKey: [...eventsKey(orgId), limit],
    queryFn: ({ signal }) =>
      apiClient<{ data: BudgetAlertEvent[] }>(
        `/orgs/${orgId}/budget-alerts/events?limit=${limit}`,
        { signal },
      ),
    enabled: !!orgId && (options?.enabled ?? true),
    retry: false,
  })
}

/** Create a channel. The response carries signing_secret once for webhooks. */
export function useCreateBudgetAlert(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (params: CreateBudgetAlertParams) =>
      apiClient<BudgetAlertChannelWithSecret>(`/orgs/${orgId}/budget-alerts`, {
        method: 'POST',
        body: JSON.stringify(params),
      }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: channelsKey(orgId) }),
  })
}

/** Update a channel (PATCH). */
export function useUpdateBudgetAlert(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ id, ...params }: UpdateBudgetAlertParams & { id: string }) =>
      apiClient<BudgetAlertChannelWithSecret>(`/orgs/${orgId}/budget-alerts/${id}`, {
        method: 'PATCH',
        body: JSON.stringify(params),
      }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: channelsKey(orgId) }),
  })
}

/** Delete a channel. */
export function useDeleteBudgetAlert(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (id: string) =>
      apiClient<void>(`/orgs/${orgId}/budget-alerts/${id}`, { method: 'DELETE' }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: channelsKey(orgId) })
      void queryClient.invalidateQueries({ queryKey: eventsKey(orgId) })
    },
  })
}

/** Send a test notification through a channel. */
export function useTestBudgetAlert(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (id: string) =>
      apiClient<BudgetAlertTestResult>(`/orgs/${orgId}/budget-alerts/${id}/test`, {
        method: 'POST',
      }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: eventsKey(orgId) }),
  })
}
