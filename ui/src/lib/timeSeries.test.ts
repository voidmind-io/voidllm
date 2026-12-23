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

describe('fillTimeSeries', () => {
  const now = new Date('2026-03-10T12:30:00Z')

  it('returns every hour of the window across the day change, with zeros', () => {
    const series = fillTimeSeries([{ key: '2026-03-10T00:00:00Z', value: 4 }], '24h', now)
    expect(series).toHaveLength(25)
    expect(series[0]).toEqual({ key: '2026-03-09T12:00:00Z', value: 0 })
    expect(series[11].key).toBe('2026-03-09T23:00:00Z')
    expect(series[12]).toEqual({ key: '2026-03-10T00:00:00Z', value: 4 })
    expect(series[24].key).toBe('2026-03-10T12:00:00Z')
    expect(sum(series)).toBe(4)
  })

  it('returns a zero series for an empty result', () => {
    const series = fillTimeSeries([], '7d', now)
    expect(series.map((p) => p.key)).toEqual([
      '2026-03-03', '2026-03-04', '2026-03-05', '2026-03-06',
      '2026-03-07', '2026-03-08', '2026-03-09', '2026-03-10',
    ])
    expect(sum(series)).toBe(0)
  })

  it('keeps points outside the window and preserves the sum', () => {
    const points: SeriesPoint[] = [
      { key: '2026-03-10T13:00:00Z', value: 2 },
      { key: '2026-03-09T11:00:00Z', value: 3 },
      { key: '2026-03-10T01:00:00Z', value: 5 },
    ]
    const series = fillTimeSeries(points, '24h', now)
    expect(series).toHaveLength(27)
    expect(series[0]).toEqual(points[1])
    expect(series[26]).toEqual(points[0])
    expect(sum(series)).toBe(sum(points))
  })
})

describe('buildTrendChartData', () => {
  it('is empty without a response', () => {
    expect(buildTrendChartData(undefined, '24h', 0)).toEqual([])
  })

  it('labels hours in local time with the date in the tooltip', () => {
    const data = buildTrendChartData([], '24h', Date.parse('2026-03-10T12:30:00Z'))
    expect(data[0]).toEqual({ label: '13:00', tooltipLabel: '2026-03-09 13:00', value: 0 })
    expect(data[11]).toEqual({ label: '00:00', tooltipLabel: '2026-03-10 00:00', value: 0 })
  })

  it('keeps every UTC hour when clocks jump forward', () => {
    const data = buildTrendChartData(
      [{ key: '2026-03-29T01:00:00Z', value: 7 }],
      '24h',
      Date.parse('2026-03-29T03:00:00Z'),
    )
    expect(data).toHaveLength(25)
    const jump = data.findIndex((p) => p.label === '01:00' && p.tooltipLabel === '2026-03-29 01:00')
    expect(data[jump + 1]).toEqual({ label: '03:00', tooltipLabel: '2026-03-29 03:00', value: 7 })
    expect(sum(data)).toBe(7)
  })

  it('keeps both hours apart when clocks fall back', () => {
    const data = buildTrendChartData(
      [
        { key: '2026-10-25T00:00:00Z', value: 1 },
        { key: '2026-10-25T01:00:00Z', value: 2 },
      ],
      '24h',
      Date.parse('2026-10-25T03:00:00Z'),
    )
    expect(data).toHaveLength(25)
    expect(data.filter((p) => p.label === '02:00').map((p) => p.value)).toEqual([1, 2])
  })

  it('keeps days as UTC days', () => {
    vi.stubEnv('TZ', 'America/Los_Angeles')
    const data = buildTrendChartData(
      [{ key: '2026-03-10', value: 1 }],
      '7d',
      Date.parse('2026-03-10T02:00:00Z'),
    )
    expect(data.at(-1)).toEqual({ label: '03-10', value: 1 })
  })
})
