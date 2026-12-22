import { describe, expect, it } from 'vitest'
import { parsePeriod, resolvePeriod, validateDates } from './reportPeriod'

const now = Date.parse('2026-12-22T12:00:00Z')
const parse = (query: string) => parsePeriod(new URLSearchParams(query), now)

describe('validateDates', () => {
  it.each([
    ['', '', { from: 'Enter a start date.', to: 'Enter an end date.' }],
    ['2026-02-30', '2026-03-01', { from: 'Enter a start date.' }],
    ['2027-01-01', '2026-12-01', { from: 'The start date cannot be in the future.' }],
    ['2026-12-01', '2026-12-23', { to: 'The end date cannot be in the future.' }],
    ['2026-12-02', '2026-12-01', { to: 'The end date must not be before the start date.' }],
    ['2025-01-01', '2026-02-05', { to: 'The period must not be longer than 400 days.' }],
  ])('rejects %s to %s', (from, to, errors) => {
    expect(validateDates(from, to, now)).toEqual(errors)
  })

  it('accepts one day and exactly 400 days', () => {
    expect(validateDates('2026-12-22', '2026-12-22', now)).toEqual({})
    expect(validateDates('2025-01-01', '2026-02-04', now)).toEqual({})
  })
})

describe('parsePeriod', () => {
  it('reads presets, defaulting to 30 days', () => {
    expect(parse('')).toEqual({ kind: 'preset', range: '30d' })
    expect(parse('range=90d')).toEqual({ kind: 'preset', range: '90d' })
    expect(parse('range=7d')).toBeNull()
  })

  it('reads a range and refuses a broken one', () => {
    expect(parse('from=2026-01-01&to=2026-01-31')).toEqual({ kind: 'custom', from: '2026-01-01', to: '2026-01-31' })
    expect(parse('from=2026-01-01')).toBeNull()
    expect(parse('from=2026-02-01&to=2026-01-01')).toBeNull()
  })
})

describe('resolvePeriod', () => {
  it('includes the last day and never ends after now', () => {
    expect(resolvePeriod({ kind: 'custom', from: '2026-01-01', to: '2026-01-31' }, now)).toEqual({
      from: '2026-01-01T00:00:00.000Z',
      to: '2026-02-01T00:00:00.000Z',
    })
    expect(resolvePeriod({ kind: 'custom', from: '2026-12-22', to: '2026-12-22' }, now).to).toBe(
      '2026-12-22T12:00:00.000Z',
    )
    expect(resolvePeriod({ kind: 'preset', range: '30d' }, now).from).toBe('2026-11-22T12:00:00.000Z')
  })
})
