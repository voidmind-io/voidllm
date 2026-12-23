import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { buildTrendChartData, fillTimeSeries, trendGroupBy } from './timeSeries'
import type { SeriesPoint } from './timeSeries'

const sum = (points: { value: number }[]) => points.reduce((acc, p) => acc + p.value, 0)

beforeEach(() => {
  vi.stubEnv('TZ', 'Europe/Berlin')
})

afterEach(() => {
  vi.unstubAllEnvs()
})

describe('trendGroupBy', () => {
  it('uses hours for the 24h ranges and days for longer ones', () => {
    expect(trendGroupBy('24h')).toBe('hour')
    expect(trendGroupBy('24h-cal')).toBe('hour')
    for (const range of ['7d', '7d-cal', '30d', '30d-cal', '90d'] as const) {
      expect(trendGroupBy(range)).toBe('day')
    }
  })
})

describe('time zone stub', () => {
  it('is in effect', () => {
    expect(new Date('2026-01-15T12:00:00Z').getTimezoneOffset()).toBe(-60)
    vi.stubEnv('TZ', 'Asia/Kolkata')
    expect(new Date('2026-01-15T12:00:00Z').getTimezoneOffset()).toBe(-330)
  })
})

const day = { from: '2026-03-09T12:30:00Z', to: '2026-03-10T12:30:00Z' }
const week = { from: '2026-03-03T12:30:00Z', to: '2026-03-10T12:30:00Z' }

/** The 24h window the API queries when its end is `to`. */
const dayEnding = (to: string) => ({
  from: new Date(Date.parse(to) - 24 * 3_600_000).toISOString(),
  to,
})

describe('fillTimeSeries', () => {
  it('returns every hour of the window across the day change, with zeros', () => {
    const series = fillTimeSeries([{ key: '2026-03-10T00:00:00Z', value: 4 }], 'hour', day)
    expect(series).toHaveLength(25)
    expect(series[0]).toEqual({ key: '2026-03-09T12:00:00Z', value: 0 })
    expect(series[11].key).toBe('2026-03-09T23:00:00Z')
    expect(series[12]).toEqual({ key: '2026-03-10T00:00:00Z', value: 4 })
    expect(series[24].key).toBe('2026-03-10T12:00:00Z')
    expect(sum(series)).toBe(4)
  })

  it('follows the queried window, not the current time', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-03-10T11:00:01Z'))
    const series = fillTimeSeries([], 'hour', dayEnding('2026-03-10T10:59:59Z'))
    vi.useRealTimers()
    expect(series).toHaveLength(25)
    expect(series[0].key).toBe('2026-03-09T10:00:00Z')
    expect(series[24].key).toBe('2026-03-10T10:00:00Z')
  })

  it('returns a zero series for an empty result', () => {
    const series = fillTimeSeries([], 'day', week)
    expect(series.map((p) => p.key)).toEqual([
      '2026-03-03', '2026-03-04', '2026-03-05', '2026-03-06',
      '2026-03-07', '2026-03-08', '2026-03-09', '2026-03-10',
    ])
    expect(sum(series)).toBe(0)
  })

  it('sums hourly points to their UTC day in a daily series', () => {
    const series = fillTimeSeries(
      [
        { key: '2026-03-09T00:00:00Z', value: 2 },
        { key: '2026-03-09T23:00:00Z', value: 3 },
        { key: '2026-03-10T00:00:00Z', value: 5 },
      ],
      'day',
      week,
    )
    expect(series).toHaveLength(8)
    expect(series.slice(-2)).toEqual([
      { key: '2026-03-09', value: 5 },
      { key: '2026-03-10', value: 5 },
    ])
  })

  it('keeps points outside the window and preserves the sum', () => {
    const points: SeriesPoint[] = [
      { key: '2026-03-10T13:00:00Z', value: 2 },
      { key: '2026-03-09T11:00:00Z', value: 3 },
      { key: '2026-03-10T01:00:00Z', value: 5 },
    ]
    const series = fillTimeSeries(points, 'hour', day)
    expect(series).toHaveLength(27)
    expect(series[0]).toEqual(points[1])
    expect(series[26]).toEqual(points[0])
    expect(sum(series)).toBe(sum(points))
  })
})

describe('buildTrendChartData', () => {
  it('is empty without a response', () => {
    expect(buildTrendChartData(undefined, undefined, '24h')).toEqual([])
  })

  it('labels hours in local time with the date in the tooltip', () => {
    const data = buildTrendChartData(day, [], '24h')
    expect(data[0]).toEqual({ label: '13:00', tooltipLabel: '2026-03-09 13:00', value: 0 })
    expect(data[11]).toEqual({ label: '00:00', tooltipLabel: '2026-03-10 00:00', value: 0 })
  })

  it('shows the minutes of a half-hour offset', () => {
    vi.stubEnv('TZ', 'Asia/Kolkata')
    const data = buildTrendChartData(day, [{ key: '2026-03-09T19:00:00Z', value: 6 }], '24h')
    expect(data[0]).toEqual({ label: '17:30', tooltipLabel: '2026-03-09 17:30', value: 0 })
    expect(data[7]).toEqual({ label: '00:30', tooltipLabel: '2026-03-10 00:30', value: 6 })
  })

  it('keeps every UTC hour when clocks jump forward', () => {
    const data = buildTrendChartData(
      dayEnding('2026-03-29T03:00:00Z'),
      [{ key: '2026-03-29T01:00:00Z', value: 7 }],
      '24h',
    )
    expect(data).toHaveLength(25)
    const jump = data.findIndex((p) => p.tooltipLabel === '2026-03-29 01:00')
    expect(data[jump + 1]).toEqual({ label: '03:00', tooltipLabel: '2026-03-29 03:00', value: 7 })
    expect(sum(data)).toBe(7)
  })

  it('tells the repeated hour apart when clocks fall back', () => {
    const data = buildTrendChartData(
      dayEnding('2026-10-25T03:00:00Z'),
      [
        { key: '2026-10-25T00:00:00Z', value: 1 },
        { key: '2026-10-25T01:00:00Z', value: 2 },
      ],
      '24h',
    )
    expect(data).toHaveLength(25)
    expect(data.filter((p) => p.label === '02:00')).toEqual([
      { label: '02:00', tooltipLabel: '2026-10-25 02:00 (00:00 UTC)', value: 1 },
      { label: '02:00', tooltipLabel: '2026-10-25 02:00 (01:00 UTC)', value: 2 },
    ])
    expect(new Set(data.map((p) => p.tooltipLabel)).size).toBe(25)
    expect(data.filter((p) => p.tooltipLabel?.includes('UTC'))).toHaveLength(2)
  })

  it('keeps days as UTC days', () => {
    vi.stubEnv('TZ', 'America/Los_Angeles')
    const data = buildTrendChartData(
      { from: '2026-03-03T02:00:00Z', to: '2026-03-10T02:00:00Z' },
      [{ key: '2026-03-05', value: 1 }],
      '7d',
    )
    expect(data).toHaveLength(8)
    expect(data[0]).toEqual({ label: '03-03', value: 0 })
    expect(data[7]).toEqual({ label: '03-10', value: 0 })
    expect(data[2]).toEqual({ label: '03-05', value: 1 })
  })
})
