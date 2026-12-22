/**
 * The period of a data protection report, as kept in its URL: a preset
 * (?range=30d) or two UTC days (?from=2026-01-01&to=2026-03-31, both included).
 */
export type ReportPreset = '30d' | '90d'

export type ReportPeriod =
  | { kind: 'preset'; range: ReportPreset }
  | { kind: 'custom'; from: string; to: string }

export const REPORT_PRESETS: { range: ReportPreset; label: string }[] = [
  { range: '30d', label: 'Last 30 days' },
  { range: '90d', label: 'Last 90 days' },
]

/** Largest range the server accepts. */
export const MAX_REPORT_DAYS = 400

const DAY_MS = 86_400_000
const PRESET_DAYS: Record<ReportPreset, number> = { '30d': 30, '90d': 90 }

export interface DateErrors {
  from?: string
  to?: string
}

/** Midnight UTC of a YYYY-MM-DD day in epoch ms, or null for anything else. */
function dayStart(day: string): number | null {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day)) return null
  const ms = Date.parse(`${day}T00:00:00Z`)
  // Date.parse rolls 2026-02-30 over into March.
  return Number.isNaN(ms) || new Date(ms).toISOString().slice(0, 10) !== day ? null : ms
}

/** Messages for the two date fields; empty when the range can be requested. */
export function validateDates(from: string, to: string, now: number = Date.now()): DateErrors {
  const errors: DateErrors = {}
  const start = dayStart(from)
  const last = dayStart(to)
  if (start === null) errors.from = 'Enter a start date.'
  else if (start > now) errors.from = 'The start date cannot be in the future.'
  if (last === null) errors.to = 'Enter an end date.'
  else if (last > now) errors.to = 'The end date cannot be in the future.'
  if (errors.from !== undefined || errors.to !== undefined || start === null || last === null) return errors
  if (start > last) errors.to = 'The end date must not be before the start date.'
  else if (Math.min(last + DAY_MS, now) - start > MAX_REPORT_DAYS * DAY_MS) {
    errors.to = `The period must not be longer than ${MAX_REPORT_DAYS} days.`
  }
  return errors
}

/** Reads the period from the query string; null when it names no usable one. */
export function parsePeriod(params: URLSearchParams, now: number = Date.now()): ReportPeriod | null {
  const from = params.get('from')
  const to = params.get('to')
  if (from !== null || to !== null) {
    const errors = validateDates(from ?? '', to ?? '', now)
    if (errors.from !== undefined || errors.to !== undefined) return null
    return { kind: 'custom', from: from ?? '', to: to ?? '' }
  }
  const range = params.get('range') ?? '30d'
  return range === '30d' || range === '90d' ? { kind: 'preset', range } : null
}

/** The from/to timestamps to request. The end is exclusive and never later than now. */
export function resolvePeriod(period: ReportPeriod, now: number = Date.now()): { from: string; to: string } {
  const iso = (ms: number) => new Date(ms).toISOString()
  if (period.kind === 'preset') {
    return { from: iso(now - PRESET_DAYS[period.range] * DAY_MS), to: iso(now) }
  }
  return {
    from: iso(Date.parse(`${period.from}T00:00:00Z`)),
    to: iso(Math.min(Date.parse(`${period.to}T00:00:00Z`) + DAY_MS, now)),
  }
}
