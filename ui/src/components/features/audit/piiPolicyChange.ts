// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { RULES } from '../privacy/policyForm'
import type { PIIRuleKey, PIIScope } from '../../../hooks/usePIIPolicy'

export type PIIDirection = 'loosened' | 'tightened' | 'both' | 'none' | 'unknown'

export interface SettingChange {
  label: string
  from: boolean | number | null
  to: boolean | number | null
}

export interface TermCounts {
  label: string
  added: number
  removed: number
}

export interface PIIPolicyChange {
  scope: PIIScope
  teamId?: string
  direction: PIIDirection
  settings: SettingChange[]
  terms: TermCounts[]
}

const DIRECTIONS: readonly string[] = ['loosened', 'tightened', 'both', 'none', 'unknown']

const TOP_LEVEL_KEYS = [
  'scope', 'org_id', 'team_id', 'revision_before', 'revision_after', 'direction', 'enabled',
  'rules', 'min_score', 'common_word_min_score', 'context_rule', 'always_mask', 'never_mask',
]

const isObject = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value)

const hasOnly = (value: Record<string, unknown>, keys: string[]) =>
  Object.keys(value).every((key) => keys.includes(key))

/** Reads one {old, new} pair. Returns null when it has another shape. */
function setting(label: string, value: unknown, type: 'boolean' | 'number'): SettingChange | null {
  if (!isObject(value) || !hasOnly(value, ['old', 'new'])) return null
  const valid = (v: unknown): v is boolean | number | null => v === null || typeof v === type
  const { old: from, new: to } = value
  return valid(from) && valid(to) ? { label, from, to } : null
}

function counts(label: string, value: unknown): TermCounts | null {
  if (!isObject(value) || !hasOnly(value, ['added', 'removed'])) return null
  const { added, removed } = value
  return typeof added === 'number' && typeof removed === 'number' ? { label, added, removed } : null
}

/**
 * Parses the description of a pii_policy audit entry. Returns null for anything
 * this version does not fully understand, so that nothing a newer server
 * recorded is silently left out.
 */
export function parsePIIPolicyChange(description: string): PIIPolicyChange | null {
  let doc: unknown
  try {
    doc = JSON.parse(description)
  } catch {
    return null
  }
  if (!isObject(doc) || !hasOnly(doc, TOP_LEVEL_KEYS)) return null
  const { scope, direction, team_id: teamId, rules = {} } = doc
  if (scope !== 'org' && scope !== 'team') return null
  if (typeof direction !== 'string' || !DIRECTIONS.includes(direction)) return null
  if (teamId !== undefined && typeof teamId !== 'string') return null
  if (!isObject(rules) || !hasOnly(rules, RULES.map((r) => r.key))) return null

  const fields: [string, unknown, 'boolean' | 'number'][] = [
    ['PII filter', doc.enabled, 'boolean'],
    ...RULES.map(({ key, label }): [string, unknown, 'boolean'] => [
      label,
      rules[key as PIIRuleKey],
      'boolean',
    ]),
    ['Name recognition: minimum confidence', doc.min_score, 'number'],
    ['Name recognition: confidence for everyday words', doc.common_word_min_score, 'number'],
    ['Name recognition: context rule', doc.context_rule, 'boolean'],
  ]
  const settings: SettingChange[] = []
  for (const [label, value, type] of fields) {
    if (value === undefined) continue
    const change = setting(label, value, type)
    if (!change) return null
    settings.push(change)
  }

  const always = counts('Always-mask terms', doc.always_mask)
  const never = counts('Never-mask words', doc.never_mask)
  if (!always || !never) return null

  return {
    scope,
    teamId,
    direction: direction as PIIDirection,
    settings,
    terms: [always, never].filter((t) => t.added !== 0 || t.removed !== 0),
  }
}
