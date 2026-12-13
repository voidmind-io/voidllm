import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'

export interface LicenseInfo {
  edition: string        // "community", "pro", "enterprise"
  valid: boolean         // true if license is currently active
  features: string[]     // ["audit_logs", "otel_tracing", ...]
  entitled_features?: string[] // features the license grants, including plan-implied ones; prefer over features
  expires_at?: string    // RFC3339, omitted for community
  max_orgs: number       // -1 = unlimited
  max_teams: number      // -1 = unlimited
  customer_id?: string   // only visible to admins
  fallback_max_depth: number // 0 = fallback disabled
  trial?: boolean            // true if the active license is a trial
  days_left?: number         // whole days remaining on a trial
  expired?: boolean          // true if a license has expired
  expired_trial?: boolean    // true if the expired license was a trial
  restart_required?: boolean // true if a restart is needed to finish a license change
  redis_configured?: boolean // true if Redis is enabled in the server config
  redis_active?: boolean // true if this instance is connected to Redis
  redis_status?: 'disabled' | 'active' | 'unlicensed' | 'unreachable' | 'config_error'
  redis_restart_required?: boolean // true if Redis was skipped for lack of a license that has since been added
}

export interface RequestTrialInput {
  email: string
  company?: string
  consent_trial: true
  consent_marketing: boolean
}

export interface RequestTrialResponse {
  status: string // "check_inbox"
}

export function useLicense() {
  return useQuery({
    queryKey: ['license'],
    queryFn: ({ signal }) => apiClient<LicenseInfo>('/license', { signal }),
    staleTime: 5 * 60 * 1000, // 5 min — license doesn't change often
  })
}

export function useActivateLicense() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (key: string) =>
      apiClient('/settings/license', {
        method: 'PUT',
        body: JSON.stringify({ key }),
      }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['license'] }),
  })
}

export function useRequestTrial() {
  return useMutation({
    mutationFn: (input: RequestTrialInput) =>
      apiClient<RequestTrialResponse>('/license/trial', {
        method: 'POST',
        body: JSON.stringify(input),
      }),
  })
}

/** True when the license allows per-user OAuth on shared servers (the cost_reports feature, carried by every Pro license). */
export function useSharedOAuthUserAllowed(): boolean {
  const { data: license } = useLicense()
  return license?.features?.includes('cost_reports') === true
}
