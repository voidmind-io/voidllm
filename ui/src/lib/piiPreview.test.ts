import { describe, it, expect } from 'vitest'
import { piiTypeInfo, segmentPseudonymized } from './piiPreview'

const rep = (pseudonym: string, type: string, original: string) => ({ pseudonym, type, original })

function rebuild(text: string, reps: ReturnType<typeof rep>[]) {
  return segmentPseudonymized(text, reps)
    .map((s) => (s.kind === 'text' ? s.text : s.original))
    .join('')
}

describe('segmentPseudonymized', () => {
  it('maps multiple pseudonyms and rebuilds the original', () => {
    const reps = [rep('PII_NM_1', 'NAME', 'Peter Müller'), rep('PII_LC_2', 'LOCATION', '東京')]
    const text = 'Hi PII_NM_1 from PII_LC_2!'
    const segs = segmentPseudonymized(text, reps)
    expect(segs.filter((s) => s.kind === 'pii')).toHaveLength(2)
    expect(rebuild(text, reps)).toBe('Hi Peter Müller from 東京!')
  })

  it('handles repeated pseudonyms', () => {
    const reps = [rep('PII_NM_1', 'NAME', 'Müller')]
    const segs = segmentPseudonymized('PII_NM_1 and PII_NM_1 again', reps)
    expect(segs.filter((s) => s.kind === 'pii')).toHaveLength(2)
    expect(rebuild('PII_NM_1 and PII_NM_1 again', reps)).toBe('Müller and Müller again')
  })

  it('handles adjacent pseudonyms and emoji', () => {
    const reps = [rep('PII_A_1', 'NAME', 'Anna'), rep('PII_B_2', 'ORG', 'ACME')]
    const text = '😀PII_A_1PII_B_2😀'
    const segs = segmentPseudonymized(text, reps)
    expect(segs.map((s) => s.kind)).toEqual(['text', 'pii', 'pii', 'text'])
    expect(rebuild(text, reps)).toBe('😀AnnaACME😀')
  })

  it('prefers the longest pseudonym when one prefixes another', () => {
    const reps = [rep('PII_NM_1', 'NAME', 'A'), rep('PII_NM_10', 'NAME', 'B')]
    expect(rebuild('PII_NM_10 PII_NM_1', reps)).toBe('B A')
  })

  it('returns plain text without replacements', () => {
    expect(segmentPseudonymized('hello', [])).toEqual([{ kind: 'text', text: 'hello' }])
  })
})

describe('piiTypeInfo', () => {
  it('maps known types and falls back to a generic label', () => {
    expect(piiTypeInfo('PERSON').label).toBe('NAME')
    expect(piiTypeInfo('city').label).toBe('PLACE')
    expect(piiTypeInfo('COMPANY').label).toBe('ORG')
    expect(piiTypeInfo('SSN').label).toBe('PII')
  })
})
