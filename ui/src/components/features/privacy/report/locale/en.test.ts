// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { describe, expect, it } from 'vitest'
import { en as t } from './en'

describe('report texts', () => {
  it('formats numbers, dates and plurals', () => {
    expect(t.format.number(1234567)).toBe('1,234,567')
    expect(t.format.number(0.85)).toBe('0.85')
    expect(t.format.time('2026-12-22T14:03:59+01:00')).toBe('2026-12-22 13:03 UTC')
    expect(t.summary.notReachable(1)).toBe('1 model cannot be reached by any request and counts as neither protected nor unprotected.')
    expect(t.summary.notReachable(2)).toBe('2 models cannot be reached by any request and count as neither protected nor unprotected.')
  })

  it('never words an unknown value as protection', () => {
    expect(t.models.coverage('all_new')).toBe('Unknown state (all_new)')
    expect(t.models.reason('constructor')).toContain('Do not read this as protection')
  })
})
