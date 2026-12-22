import { describe, it, expect } from 'vitest'
import { formatTimeLeft, licensePlan, planLabel } from './licensePlan'

describe('licensePlan', () => {
  it('prefers the plan over the edition', () => {
    expect(licensePlan({ edition: 'enterprise', plan: 'pro' })).toBe('pro')
    expect(licensePlan({ edition: 'enterprise', plan: 'enterprise' })).toBe('enterprise')
    expect(licensePlan({ edition: 'dev', plan: 'dev' })).toBe('dev')
  })

  it('falls back to the edition when the plan is missing', () => {
    expect(licensePlan({ edition: 'enterprise' })).toBe('enterprise')
    expect(licensePlan({ edition: 'community' })).toBe('community')
  })
})

describe('planLabel', () => {
  it('labels every plan', () => {
    expect(planLabel('community')).toBe('Community')
    expect(planLabel('pro')).toBe('Pro')
    expect(planLabel('enterprise')).toBe('Enterprise')
    expect(planLabel('dev')).toBe('Dev')
  })

  it('marks trials', () => {
    expect(planLabel('enterprise', true)).toBe('Enterprise (Trial)')
    expect(planLabel('pro', true)).toBe('Pro (Trial)')
  })
})

describe('formatTimeLeft', () => {
  const now = new Date(2026, 11, 22, 10, 0, 0)
  const at = (ms: number) => new Date(now.getTime() + ms).toISOString()
  const H = 60 * 60 * 1000

  it('counts days from 24 hours on', () => {
    expect(formatTimeLeft(at(25 * H), now)).toBe('expires in 1 day')
    expect(formatTimeLeft(at(24 * H), now)).toBe('expires in 1 day')
    expect(formatTimeLeft(at(72 * H), now)).toBe('expires in 3 days')
  })

  it('shows the local clock time under 24 hours', () => {
    expect(formatTimeLeft(at(23 * H), now)).toBe('expires tomorrow at 09:00')
    expect(formatTimeLeft(at(5 * H), now)).toBe('expires today at 15:00')
  })

  it('says tomorrow when the expiry crosses local midnight', () => {
    const late = new Date(2026, 11, 22, 23, 0, 0)
    expect(formatTimeLeft(new Date(late.getTime() + 3 * H).toISOString(), late)).toBe('expires tomorrow at 02:00')
  })

  it('switches between minutes and clock time at one hour', () => {
    expect(formatTimeLeft(at(H), now)).toBe('expires today at 11:00')
    expect(formatTimeLeft(at(H - 1), now)).toBe('expires in 60 minutes')
  })

  it('counts minutes under one hour', () => {
    expect(formatTimeLeft(at(59 * 60 * 1000), now)).toBe('expires in 59 minutes')
    expect(formatTimeLeft(at(30 * 1000), now)).toBe('expires in 1 minute')
  })

  it('reports expiry for past times', () => {
    expect(formatTimeLeft(at(-1000), now)).toBe('expired')
    expect(formatTimeLeft(at(0), now)).toBe('expired')
  })
})
