// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { describe, expect, it } from 'vitest'
import { TYPE_LABELS } from '../../typeLabels'
import { de } from './de'
import { en } from './en'
import {
  ALWAYS_ON,
  COVERAGES,
  ENDPOINTS,
  FORMAT_ONLY,
  LANGUAGES,
  MODEL_TYPES,
  NEVER_STORED,
  PACKS,
  REASONS,
  RULE_IDS,
  SET_BY,
  STORED_FIELDS,
} from './keys'
import { messages, reportLanguage } from '.'

describe.each(LANGUAGES)('report texts in %s', (language) => {
  const t = messages[language]

  it('words every stable value', () => {
    for (const id of RULE_IDS) {
      expect(t.settings.rule(id)).not.toBe(id)
      expect(t.teams.alsoDetects(id)).toContain(t.settings.rule(id))
    }
    for (const v of COVERAGES) expect(t.models.coverage(v)).not.toContain(v === 'all' ? '(all)' : v)
    for (const v of REASONS) expect(t.models.reason(v)).not.toBe(t.models.unknownReason(v))
    for (const v of ENDPOINTS) expect(t.limits.endpoints([v])).not.toContain('undefined')
    for (const v of PACKS) expect(t.detectors.pack(v)).not.toBe(v)
    for (const v of ALWAYS_ON) expect(t.detectors.alwaysOnItem(v)).not.toBe(v)
    for (const v of FORMAT_ONLY) expect(t.detectors.formatOnlyItem(v)).not.toBe(v)
    for (const v of Object.keys(TYPE_LABELS)) expect(t.counts.typeName(v)).not.toBe(v === 'IBAN' ? '' : v)
    for (const v of SET_BY) expect(t.settings.setBy(v)).not.toBe(v)
    for (const v of STORED_FIELDS) expect(t.counted.stored([v])).not.toContain('_')
    for (const v of NEVER_STORED) expect(t.neverStored.item(v)).not.toBe(v)
    for (const code of ['required', 'future'] as const) expect(t.picker.error('from', code)).not.toBe(code)
    for (const code of ['required', 'future', 'before_start', 'too_long'] as const) {
      expect(t.picker.error('to', code)).not.toBe(code)
    }
    expect(t.counted.unit('replaced_values')).not.toBe('replaced_values')
    expect(t.counted.requests('forwarded_successful')).not.toBe('forwarded_successful')
    expect(t.counted.bucket('utc_hour')).not.toBe('utc_hour')
    expect(t.counted.basis('configured_model_entry')).not.toBe('configured_model_entry')
    expect(t.counted.accuracy('best_effort')).not.toContain('best_effort')
    expect(t.limits.targets('configured_targets')).not.toContain('configured_targets')
  })
})

describe('German report texts', () => {
  it('translates the model types and passes none through as it is', () => {
    // The same word in both languages: only its spelling as a noun differs.
    const sameWord = ['chat', 'reranking']
    for (const v of MODEL_TYPES) {
      expect(de.models.type(v)).not.toBe(v)
      expect(de.models.type(v).toLowerCase() === v).toBe(sameWord.includes(v))
    }
    expect(de.models.type('new_kind')).toBe('new_kind')
  })

  it('formats numbers, dates and plurals', () => {
    expect(de.format.number(18432)).toBe('18.432')
    expect(de.format.number(0.85)).toBe('0,85')
    expect(de.format.time('2026-12-22T14:03:59+01:00')).toBe('22.12.2026, 13:03 UTC')
    expect(de.summary.notReachable(1)).toBe(
      '1 Modell ist durch keine Anfrage erreichbar und zählt weder als geschützt noch als ungeschützt.',
    )
    expect(de.summary.notReachable(2)).toContain('2 Modelle sind')
    expect(de.summary.replaced(1, false)).toBe('Im Zeitraum wurde 1 Wert durch ein Pseudonym ersetzt.')
    expect(de.summary.replaced(2, false)).toBe('Im Zeitraum wurden 2 Werte durch Pseudonyme ersetzt.')
    expect(de.summary.external(1, 1)).toContain('1 von 1 Modell kann')
    expect(de.summary.privateOnly(2, 5)).toContain('2 von 5 Modellen geben')
    expect(de.summary.offWithTeams(1)).toContain('1 Team schaltet')
    expect(de.counted.retention(1)).toContain('nach 1 Tag gelöscht')
    expect(de.counted.retention(90)).toContain('nach 90 Tagen gelöscht')
    expect(de.models.where(1, 2)).toBe('Ungeschützte Empfänger: 1 extern, 2 an privaten Adressen.')
    expect(de.detectors.listOf(['a', 'b', 'c'])).toBe('a, b und c')
  })

  it('never words an unknown value as protection', () => {
    expect(de.models.coverage('all_new')).toBe('Unbekannter Status (all_new)')
    expect(de.models.reason('constructor')).toContain('nicht als Schutz zu werten')
  })

  it('claims no compliance', () => {
    expect(de.limits.legal).toContain('soll die Einhaltung der DSGVO unterstützen')
    expect(en.limits.legal).toContain('designed to support GDPR compliance')
  })
})

describe('language of the report', () => {
  it('takes the address first, in any case', () => {
    expect(reportLanguage('en', ['de-DE'])).toBe('en')
    expect(reportLanguage('de', ['en-US'])).toBe('de')
    expect(reportLanguage('DE', ['en-US'])).toBe('de')
    expect(reportLanguage('En', ['de-DE'])).toBe('en')
    expect(reportLanguage('xx', ['de-DE'])).toBe('de')
  })

  it('takes the first preferred language of the browser that it is written in', () => {
    expect(reportLanguage(null, ['de-AT'])).toBe('de')
    expect(reportLanguage(null, ['DE'])).toBe('de')
    expect(reportLanguage(null, ['fr', 'de', 'en'])).toBe('de')
    expect(reportLanguage(null, ['fr-CH', 'en-GB', 'de'])).toBe('en')
    expect(reportLanguage(null, ['fr', 'it'])).toBe('en')
    expect(reportLanguage(null, [])).toBe('en')
  })
})
