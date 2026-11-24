import { useQuery } from '@tanstack/react-query'
import apiClient from '../api/client'

export type BudgetScope = 'org' | 'team' | 'user' | 'key'
export type BudgetMetric = 'tokens' | 'cost'
export type BudgetWindow = 'daily' | 'monthly'

export interface BudgetEntry {
  scope: BudgetScope
  scope_id: string
  name: string
  metric: BudgetMetric
  window: BudgetWindow
  /** Tokens: integer string. Cost: decimal string. */
  limit: string
  used: string
  /** Percent of the limit used, 0-100+ (e.g. 12.5). */
  percent: number
  resets_at: string
}

export interface BudgetStatus {
  currency: string
  cost_enforced: boolean
  unpriced_models: string[]
  budgets: BudgetEntry[]
  warnings: BudgetEntry[]
}

export function useBudgetStatus(opts?: { enabled?: boolean }) {
  return useQuery({
    queryKey: ['budget-status'],
    queryFn: ({ signal }) => apiClient<BudgetStatus>('/budgets/status', { signal }),
    enabled: opts?.enabled ?? true,
    refetchInterval: 60_000,
    refetchIntervalInBackground: false,
  })
}

/**
 * Unpriced model names only. Fetched once per 5 minutes with no polling, for forms that
 * need the "count as 0" note but not live budget numbers.
 */
export function useUnpricedModels(): string[] {
  const { data } = useQuery({
    queryKey: ['budget-status'],
    queryFn: ({ signal }) => apiClient<BudgetStatus>('/budgets/status', { signal }),
    staleTime: 5 * 60 * 1000,
  })
  return Array.isArray(data?.unpriced_models) ? data.unpriced_models : []
}
