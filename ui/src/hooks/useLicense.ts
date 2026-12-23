import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'

export interface LicenseInfo {
  edition: string        // "community", "enterprise", "dev" (Pro keys carry "enterprise")
  plan?: string          // "community", "pro", "enterprise", "dev"; use this for the tier
  valid: boolean         // true if license is currently active
  features: string[]     // ["audit_logs", "otel_tracing", ...]
  entitled_features?: string[] // features the license grants, including plan-implied ones; prefer over features
  expires_at?: string    // RFC3339, omitted for community
  max_orgs: number       // -1 = unlimited
  max_teams: number      // -1 = unlimited
  customer_id?: string   // only visible to admins
  instance_id?: string   // anonymous instance ID, used to link trial requests to this instance
  fallback_max_depth: number // 0 = fallback disabled
  trial?: boolean            // true if the active license is a trial
  days_left?: number         // whole days remaining (rounded; derive display text from expires_at)
  expired?: boolean          // true if a license has expired
  expired_trial?: boolean    // true if the expired license was a trial
  restart_required?: boolean // true if a restart is needed to finish a license change
  redis_configured?: boolean // true if Redis is enabled in the server config
  redis_active?: boolean // true if this instance is connected to Redis
  redis_status?: 'disabled' | 'active' | 'unlicensed' | 'unreachable' | 'config_error'
  redis_restart_required?: boolean // true if Redis was skipped for lack of a license that has since been added
  restart_required_for?: string[] // configured and now licensed, not running until a restart; system admins only
  pii_ner?: PIINERStatus // system admins only, absent when name detection is off
}

/** Where name detection runs and whether it can be used. */
export interface PIINERStatus {
  mode: 'managed' | 'sidecar' | 'remote'
  state: 'ready' | 'license_required' | 'helper_license_required' | 'unavailable'
}

/** The detection container comes and goes on its own, so its state is polled until it is ready. */
const PII_NER_REFETCH_MS = 10_000

export interface ActivateLicenseResult {
  restart_required_for?: string[]
}

export function useLicense({ pollPiiNer = false }: { pollPiiNer?: boolean } = {}) {
  return useQuery({
    queryKey: ['license'],
    queryFn: ({ signal }) => apiClient<LicenseInfo>('/license', { signal }),
    staleTime: 5 * 60 * 1000, // 5 min — license doesn't change often
    refetchInterval: (query) => {
      const ner = query.state.data?.pii_ner
      if (!pollPiiNer || ner === undefined || ner.mode === 'managed' || ner.state === 'ready') return false
      return PII_NER_REFETCH_MS
    },
  })
}

export function useActivateLicense() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (key: string) =>
      apiClient<ActivateLicenseResult>('/settings/license', {
        method: 'PUT',
        body: JSON.stringify({ key }),
      }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['license'] }),
  })
}

/** True when the license allows per-user OAuth on shared servers (the cost_reports feature, carried by every Pro license). */
export function useSharedOAuthUserAllowed(): boolean {
  const { data: license } = useLicense()
  return license?.features?.includes('cost_reports') === true
}
