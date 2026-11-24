import { useQuery } from '@tanstack/react-query'
import apiClient from '../api/client'

export interface DashboardStats {
  scope: 'org' | 'team' | 'user'
  active_keys: number
  total_teams?: number
  total_members?: number
  requests_24h: number
  tokens_24h: number
  cost_estimate_24h: number
  models_healthy: number
  models_unhealthy: number
  models_degraded: number
  models_unknown: number
}

export function useDashboardStats() {
  return useQuery({
    queryKey: ['dashboard-stats'],
    queryFn: ({ signal }) => apiClient<DashboardStats>('/dashboard/stats', { signal }),
    refetchInterval: 60_000,
    refetchIntervalInBackground: false,
  })
}
