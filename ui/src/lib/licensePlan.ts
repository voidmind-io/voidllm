import type { LicenseInfo } from '../hooks/useLicense'

export type LicensePlan = 'community' | 'pro' | 'enterprise' | 'dev'

const MS_MINUTE = 60 * 1000
const MS_HOUR = 60 * MS_MINUTE
const MS_DAY = 24 * MS_HOUR

/**
 * Returns the customer-facing plan of a license. Pro keys carry the edition
 * "enterprise", so the plan claim is authoritative. Servers that predate the
 * plan field fall back to the edition.
 */
export function licensePlan(license: Pick<LicenseInfo, 'plan' | 'edition'>): LicensePlan {
  const raw = license.plan ?? license.edition
  if (raw === 'pro' || raw === 'enterprise' || raw === 'dev') return raw
  return 'community'
}

/** Returns the display label of a plan, with a trial suffix for trial licenses. */
export function planLabel(plan: LicensePlan, trial = false): string {
  switch (plan) {
    case 'pro':
      return trial ? 'Pro (Trial)' : 'Pro'
    case 'enterprise':
      return trial ? 'Enterprise (Trial)' : 'Enterprise'
    case 'dev':
      return 'Dev'
    default:
      return 'Community'
  }
}

function pad(n: number): string {
  return String(n).padStart(2, '0')
}

/** Number of local midnights between two dates, unaffected by the length of the days. */
function calendarDaysBetween(from: Date, to: Date): number {
  const day = (d: Date) => Date.UTC(d.getFullYear(), d.getMonth(), d.getDate())
  return Math.round((day(to) - day(from)) / MS_DAY)
}

/**
 * Describes the time left until expiresAt: "expires in N days" from one day on,
 * "expires today at HH:MM" or "expires tomorrow at HH:MM" (local time, by calendar date) under 24 hours, "expires in N minutes"
 * under one hour and "expired" once the time has passed.
 */
export function formatTimeLeft(expiresAt: string, now: Date = new Date()): string {
  const expiry = new Date(expiresAt)
  const left = expiry.getTime() - now.getTime()
  if (left <= 0) return 'expired'
  if (left >= MS_DAY) {
    const days = Math.floor(left / MS_DAY)
    return `expires in ${days} ${days === 1 ? 'day' : 'days'}`
  }
  if (left >= MS_HOUR) {
    const days = calendarDaysBetween(now, expiry)
    // Two days only happens when a daylight saving change shortens a day.
    const day = days === 0 ? 'today' : days === 1 ? 'tomorrow' : `in ${days} days`
    return `expires ${day} at ${pad(expiry.getHours())}:${pad(expiry.getMinutes())}`
  }
  const minutes = Math.max(1, Math.ceil(left / MS_MINUTE))
  return `expires in ${minutes} ${minutes === 1 ? 'minute' : 'minutes'}`
}
