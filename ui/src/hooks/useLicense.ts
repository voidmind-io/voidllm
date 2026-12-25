import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'

/** One product feature as the server reports it in the catalog. */
export interface LicenseFeature {
  id: string
  name: string
  plan: string           // lowest plan with the feature: "community", "pro", "enterprise"
  included: boolean
  state?: string         // "active", "not_configured", "restart_required", "stops_on_restart" (not included, still running), "not_included"; absent when unknown
}

export interface LicenseInfo {
  edition: string        // "community", "enterprise", "dev" (Pro keys carry "enterprise")
  plan?: string          // "community", "pro", "enterprise", "dev"; use this for the tier
  valid: boolean         // true if license is currently active
  features: string[]     // ["audit_logs", "otel_tracing", ...]
  entitled_features?: string[] // features the license grants, including plan-implied ones; prefer over features
  expires_at?: string    // RFC3339, omitted for community
  expires_in_seconds?: number // time left by the server clock, only with an expiry; 0 or less once ended
  received_at?: number   // set by useLicense: performance.now() when the answer arrived
  ended_answers?: number // set by useLicense: answers in a row that had ended without being marked expired
  max_orgs: number       // -1 = unlimited
  max_teams: number      // -1 = unlimited
  customer_id?: string   // only visible to admins
  instance_id?: string   // anonymous instance ID, used to link trial requests to this instance
  fallback_max_depth: number // 0 = fallback disabled
  trial?: boolean            // true if the active license is a trial
  days_left?: number         // whole days remaining (rounded; derive display text from expires_at)
  expired?: boolean          // true if a license has expired
  expired_trial?: boolean    // true if the expired license was a trial
  trial_used?: boolean       // true if a trial has ever ended on this installation, also after a restart
  restart_required?: boolean // true if a restart is needed to finish a license change
  redis_configured?: boolean // true if Redis is enabled in the server config
  redis_active?: boolean // true if this instance is connected to Redis
  redis_status?: 'disabled' | 'active' | 'unlicensed' | 'unreachable' | 'config_error'
  redis_restart_required?: boolean // true if Redis was skipped for lack of a license that has since been added
  restart_required_for?: string[] // configured and now licensed, not running until a restart; system admins only
  pii_ner?: PIINERStatus // system admins only, absent when name detection is off
  feature_catalog?: LicenseFeature[] // every product feature, community to enterprise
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

/** Retry delays while the time is up and the server still reports the license as valid. */
const EXPIRY_RETRY_SOON_MS = 5_000
const EXPIRY_RETRY_MS = 60_000
/** How often to ask again for an ended license the server has not yet marked as expired. */
const ENDED_RETRIES = 5
/** Longest delay a browser timer accepts. */
const MAX_TIMER_MS = 2 ** 31 - 1

/**
 * The License page announces the end of a paid license from this much time
 * left. The heartbeat renews a short-term key once less than 7 days are left,
 * and it may be up to two days until it runs. GET /license does not say whether
 * a key is renewed that way, so four days is chosen so that a normal renewal is
 * over by then. It does not prove that a renewal failed.
 */
export const END_NOTICE_MS = 4 * 24 * 60 * 60 * 1000

/**
 * Milliseconds left at the monotonic time `at`, counted from the duration the
 * server sent, so the client's wall clock has no say. Null without an expiry.
 */
export function licenseRemainingMs(license: LicenseInfo | undefined, at: number): number | null {
  if (typeof license?.expires_in_seconds !== 'number') return null
  return license.expires_in_seconds * 1000 - Math.max(0, at - (license.received_at ?? at))
}

/**
 * Time until the license should be asked for again because of its expiry: when
 * its time is up, then until the server reports it as ended, then a few times
 * more until the server marks it as expired. False when there is nothing to
 * wait for.
 */
function expiryRefetchDelay(license: LicenseInfo | undefined): number | false {
  if (license === undefined || license.expired === true) return false
  if (license.valid === false) {
    return (license.ended_answers ?? 0) <= ENDED_RETRIES ? EXPIRY_RETRY_MS : false
  }
  const left = licenseRemainingMs(license, performance.now())
  if (left === null) return false
  if (left > 0) return Math.min(left, MAX_TIMER_MS)
  return -left < EXPIRY_RETRY_MS ? EXPIRY_RETRY_SOON_MS : EXPIRY_RETRY_MS
}

/**
 * Time until a paid license should be asked for again because its end has come
 * close: the key may have been renewed since the last answer. False once an
 * answer was read that close to the end, and after a request made since then
 * has failed, so that neither repeats it.
 */
function endNoticeRefetchDelay(
  license: LicenseInfo | undefined,
  dataUpdatedAt: number,
  errorUpdatedAt: number,
): number | false {
  if (license === undefined || license.trial === true || license.valid === false) return false
  if (typeof license.expires_in_seconds !== 'number') return false
  const untilNear = license.expires_in_seconds * 1000 - END_NOTICE_MS
  if (untilNear < 0 || errorUpdatedAt > dataUpdatedAt + untilNear) return false
  const left = licenseRemainingMs(license, performance.now()) ?? 0
  // A second past the mark, so that the answer is below it.
  return Math.min(Math.max(0, left - END_NOTICE_MS) + 1000, MAX_TIMER_MS)
}

/** Whether the license's time is up and the server has not reported it as ended yet. */
function awaitsEnd(license: LicenseInfo | undefined): boolean {
  if (license === undefined || license.expired === true || license.valid === false) return false
  const left = licenseRemainingMs(license, performance.now())
  return left !== null && left <= 0
}

function piiNerRefetchDelay(license: LicenseInfo | undefined): number | false {
  const ner = license?.pii_ner
  if (ner === undefined || ner.mode === 'managed' || ner.state === 'ready') return false
  return PII_NER_REFETCH_MS
}

/**
 * The license. watchLive refetches what changes on its own: the expiry, a
 * renewal shortly before it and the detection container. A hidden tab skips the timed requests, so returning to
 * it (or to the network) after the time is up asks again although the cached
 * answer still counts as fresh.
 */
export function useLicense({ watchLive = false }: { watchLive?: boolean } = {}) {
  const queryClient = useQueryClient()
  // true is the default: refetch only when the data is stale.
  const onReturn = (query: { state: { data?: LicenseInfo } }) =>
    watchLive && awaitsEnd(query.state.data) ? 'always' : true
  return useQuery({
    queryKey: ['license'],
    queryFn: async ({ signal }): Promise<LicenseInfo> => {
      const license = await apiClient<LicenseInfo>('/license', { signal })
      const previous = queryClient.getQueryData<LicenseInfo>(['license'])
      const ended = license.valid === false && license.expired !== true
      return {
        ...license,
        received_at: performance.now(),
        ended_answers: ended ? (previous?.ended_answers ?? 0) + 1 : 0,
      }
    },
    staleTime: 5 * 60 * 1000, // 5 min — license doesn't change often
    refetchOnWindowFocus: onReturn,
    refetchOnReconnect: onReturn,
    refetchInterval: (query) => {
      if (!watchLive) return false
      const { data, dataUpdatedAt, errorUpdatedAt } = query.state
      const delays = [
        expiryRefetchDelay(data),
        endNoticeRefetchDelay(data, dataUpdatedAt, errorUpdatedAt),
        piiNerRefetchDelay(data),
      ]
        .filter((d): d is number => d !== false)
      return delays.length > 0 ? Math.min(...delays) : false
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
