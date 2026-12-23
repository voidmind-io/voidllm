/**
 * Time series for the usage charts. The API returns only the hours or days that
 * have requests, keyed in UTC ("2026-09-26T21:00:00Z" or "2026-09-26"); the
 * helpers here complete the series with zeros and label it.
 */
import type { UsageRange } from './timeRange'

export type TrendGroupBy = 'hour' | 'day'

export interface SeriesPoint {
  key: string
  value: number
}

export interface TrendChartPoint {
  label: string
  tooltipLabel?: string
  value: number
}

const BUCKET_MS: Record<TrendGroupBy, number> = { hour: 3_600_000, day: 86_400_000 }

/** The grouping a time chart requests for a range: hours for 24h, days otherwise. */
export function trendGroupBy(range: UsageRange): TrendGroupBy {
  return range === '24h' || range === '24h-cal' ? 'hour' : 'day'
}

function bucketKey(time: number, groupBy: TrendGroupBy): string {
  const iso = new Date(time).toISOString()
  return groupBy === 'hour' ? `${iso.slice(0, 13)}:00:00Z` : iso.slice(0, 10)
}

/** The window the API queried, as echoed in every usage response. */
export interface UsageWindow {
  from: string
  to: string
}

/**
 * Returns every bucket of the queried window, in order, with 0 where there is no
 * data point. Hourly points are summed to their day in a daily series. A point
 * outside the window is kept as its own bucket, so the sum of the series always
 * equals the sum of the input.
 */
export function fillTimeSeries(
  points: SeriesPoint[],
  groupBy: TrendGroupBy,
  { from, to }: UsageWindow,
): SeriesPoint[] {
  const step = BUCKET_MS[groupBy]

  const buckets = new Map<string, number>()
  // Unix time has no DST or leap seconds, so UTC buckets are multiples of the step.
  for (let t = Math.floor(Date.parse(from) / step) * step; t <= Date.parse(to); t += step) {
    buckets.set(bucketKey(t, groupBy), 0)
  }
  for (const point of points) {
    const key = groupBy === 'day' ? point.key.slice(0, 10) : point.key
    buckets.set(key, (buckets.get(key) ?? 0) + point.value)
  }

  // Both key formats are fixed-width, so text order is time order.
  return [...buckets]
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
    .map(([key, value]) => ({ key, value }))
}

const pad = (n: number) => String(n).padStart(2, '0')

function localHour(key: string): { label: string; tooltipLabel: string } {
  const d = new Date(key)
  const label = `${pad(d.getHours())}:${pad(d.getMinutes())}`
  const date = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
  return { label, tooltipLabel: `${date} ${label}` }
}

/**
 * Chart data for a range. Hours are labelled in the browser's local time and
 * carry the date in the tooltip, plus the UTC time where the local one repeats.
 * Days stay UTC days, formatted by `formatDay`. Without a response (`queried`
 * undefined) the result is empty, not zeros.
 */
export function buildTrendChartData(
  queried: UsageWindow | undefined,
  points: SeriesPoint[] | undefined,
  range: UsageRange,
  formatDay: (day: string) => string = (day) => day.slice(5),
): TrendChartPoint[] {
  if (queried === undefined || points === undefined) return []
  const groupBy = trendGroupBy(range)
  const series = fillTimeSeries(points, groupBy, queried)
  if (groupBy === 'day') return series.map(({ key, value }) => ({ label: formatDay(key), value }))

  const hours = series.map(({ key, value }) => ({ key, value, ...localHour(key) }))
  const seen = new Map<string, number>()
  for (const h of hours) seen.set(h.tooltipLabel, (seen.get(h.tooltipLabel) ?? 0) + 1)
  return hours.map(({ key, value, label, tooltipLabel }) => ({
    label,
    tooltipLabel:
      seen.get(tooltipLabel) === 1 ? tooltipLabel : `${tooltipLabel} (${key.slice(11, 16)} UTC)`,
    value,
  }))
}
