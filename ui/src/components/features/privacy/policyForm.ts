import { ApiError } from '../../../api/client'
import type {
  PIIPolicy,
  PIIPolicyResponse,
  PIIRuleKey,
  PIIScope,
  PIITerm,
  PIITermType,
} from '../../../hooks/usePIIPolicy'

export const MAX_TERMS = 500
export const MAX_TERM_LENGTH = 100

export const RULES: { key: PIIRuleKey; label: string; help: string }[] = [
  {
    key: 'checksums',
    label: 'Checksums',
    help: 'IBANs of all countries and payment card numbers, verified by their check digits.',
  },
  {
    key: 'german_ids',
    label: 'National IDs',
    help: 'German, Swiss and Austrian identifiers such as tax, ID card, passport and insurance numbers.',
  },
  {
    key: 'names',
    label: 'Names',
    help: 'Person names found by rules, for example after a salutation or in an email address.',
  },
  { key: 'ip_addresses', label: 'IP addresses', help: 'IPv4 and IPv6 addresses.' },
]

export const TERM_TYPES: { value: PIITermType; label: string }[] = [
  { value: 'NAME', label: 'Person name' },
  { value: 'ORG', label: 'Organization' },
  { value: 'LOCATION', label: 'Location' },
  { value: 'CUSTOM', label: 'Custom' },
]

export const lockLabel = (source: 'global' | 'org') =>
  source === 'global' ? 'Set globally' : 'Set by organization'

/** Editable form state. Undefined and '' mean "inherited". */
export interface Draft {
  enabled: boolean | undefined
  rules: Partial<Record<PIIRuleKey, boolean>>
  alwaysMask: PIITerm[]
  neverMask: string[]
  minScore: string
  commonWordMinScore: string
  contextRule: boolean | undefined
}

const scoreText = (value: number | undefined) => (value === undefined ? '' : String(value))

export function draftFromPolicy(policy: PIIPolicy): Draft {
  return {
    enabled: policy.enabled,
    rules: { ...policy.rules },
    alwaysMask: [...(policy.always_mask ?? [])],
    neverMask: [...(policy.never_mask ?? [])],
    minScore: scoreText(policy.ner?.min_score),
    commonWordMinScore: scoreText(policy.ner?.common_word_min_score),
    contextRule: policy.ner?.context_rule,
  }
}

/** Parses a score input. Undefined when empty, NaN when not a number. */
export function parseScore(text: string): number | undefined {
  const t = text.trim().replace(',', '.')
  if (t === '') return undefined
  return /^(\d+(\.\d*)?|\.\d+)$/.test(t) ? Number(t) : NaN
}

/**
 * Builds the PUT document. Inherited fields are left out. An explicit false on a
 * locked field has no effect and would be rejected, so it is left out too.
 */
export function draftToPolicy(
  draft: Draft,
  scope: PIIScope,
  lockedBy: PIIPolicyResponse['locked_by'],
): PIIPolicy {
  const keep = (field: string, value: boolean | undefined): value is boolean =>
    value !== undefined && (value || lockedBy[field] === undefined)
  const policy: PIIPolicy = {}
  if (keep('enabled', draft.enabled)) policy.enabled = draft.enabled
  const rules: NonNullable<PIIPolicy['rules']> = {}
  for (const { key } of RULES) {
    const value = draft.rules[key]
    if (keep(`rules.${key}`, value)) rules[key] = value
  }
  if (Object.keys(rules).length > 0) policy.rules = rules
  if (draft.alwaysMask.length > 0) policy.always_mask = draft.alwaysMask
  const ner: NonNullable<PIIPolicy['ner']> = {}
  const minScore = parseScore(draft.minScore)
  const commonWord = parseScore(draft.commonWordMinScore)
  if (minScore !== undefined) ner.min_score = minScore
  if (commonWord !== undefined) ner.common_word_min_score = commonWord
  if (scope === 'org') {
    if (draft.neverMask.length > 0) policy.never_mask = draft.neverMask
    if (draft.contextRule !== undefined) ner.context_rule = draft.contextRule
  }
  if (Object.keys(ner).length > 0) policy.ner = ner
  return policy
}

export interface ScoreErrors {
  minScore?: string
  commonWordMinScore?: string
}

/**
 * Mirrors the server's score rules. A team may not exceed the organization value,
 * and a team admin may not raise or drop a stored team value.
 */
export function validateScores(
  draft: Draft,
  data: PIIPolicyResponse,
  stored: PIIPolicy,
  isOrgAdmin: boolean,
): ScoreErrors {
  const errors: ScoreErrors = {}
  const check = (text: string, limit: number, kept: number | undefined): string | undefined => {
    const value = parseScore(text)
    if (value === undefined) {
      return kept === undefined ? undefined : 'Only an organization admin can remove this value.'
    }
    if (!(value > 0 && value <= 1)) return 'Enter a number above 0 and at most 1.'
    if (data.scope === 'team') {
      if (value > limit) return `A team cannot be above the organization value ${limit}.`
      if (kept !== undefined && value > kept) {
        return `Only an organization admin can raise this above ${kept}.`
      }
    }
    return undefined
  }
  const keptFrom = (v: number | undefined) =>
    data.scope === 'team' && !isOrgAdmin ? v : undefined
  errors.minScore = check(draft.minScore, data.inherited.ner.min_score, keptFrom(stored.ner?.min_score))
  errors.commonWordMinScore = check(
    draft.commonWordMinScore,
    data.inherited.ner.common_word_min_score,
    keptFrom(stored.ner?.common_word_min_score),
  )
  const min = parseScore(draft.minScore)
  const common = parseScore(draft.commonWordMinScore)
  if (!errors.commonWordMinScore && min !== undefined && common !== undefined && common < min) {
    errors.commonWordMinScore = 'Must not be below the minimum confidence.'
  }
  return errors
}

export const sameTerm = (a: PIITerm, b: PIITerm) =>
  a.type === b.type && a.term.toLowerCase() === b.term.toLowerCase()

export const sameWord = (a: string, b: string) => a.toLowerCase() === b.toLowerCase()

function rebaseList<T>(before: T[], mine: T[], theirs: T[], same: (a: T, b: T) => boolean): T[] {
  const has = (list: T[], item: T) => list.some((other) => same(other, item))
  const kept = theirs.filter((t) => !(has(before, t) && !has(mine, t)))
  const added = mine.filter((m) => !has(before, m) && !has(kept, m))
  return [...kept, ...added]
}

/**
 * Re-applies the user's changes (before to mine) on top of a newer stored policy,
 * so untouched fields follow the other writer and edited fields are kept.
 */
export function rebaseDraft(before: Draft, mine: Draft, theirs: Draft): Draft {
  const pick = <T>(b: T, m: T, t: T): T => (m === b ? t : m)
  const rules: Draft['rules'] = {}
  for (const { key } of RULES) {
    const value = pick(before.rules[key], mine.rules[key], theirs.rules[key])
    if (value !== undefined) rules[key] = value
  }
  return {
    enabled: pick(before.enabled, mine.enabled, theirs.enabled),
    rules,
    alwaysMask: rebaseList(before.alwaysMask, mine.alwaysMask, theirs.alwaysMask, sameTerm),
    neverMask: rebaseList(before.neverMask, mine.neverMask, theirs.neverMask, sameWord),
    minScore: pick(before.minScore, mine.minScore, theirs.minScore),
    commonWordMinScore: pick(
      before.commonWordMinScore,
      mine.commonWordMinScore,
      theirs.commonWordMinScore,
    ),
    contextRule: pick(before.contextRule, mine.contextRule, theirs.contextRule),
  }
}

export interface TheirChanges {
  /** Fields another writer changed. Never contains terms. */
  changed: string[]
  /** Of those, fields the user also edited, so the user's value stays. */
  overridden: string[]
}

/** Names the fields that differ between the old base and the newly loaded policy. */
export function describeChanges(before: Draft, mine: Draft, theirs: Draft): TheirChanges {
  const result: TheirChanges = { changed: [], overridden: [] }
  const scalar = <T>(label: string, b: T, m: T, t: T) => {
    if (b === t) return
    result.changed.push(label)
    if (m !== b && m !== t) result.overridden.push(label)
  }
  const list = <T>(label: string, b: T[], t: T[], same: (x: T, y: T) => boolean) => {
    const added = t.filter((x) => !b.some((y) => same(x, y))).length
    const removed = b.filter((x) => !t.some((y) => same(x, y))).length
    if (added + removed > 0) result.changed.push(`${label} (${added} added, ${removed} removed)`)
  }
  scalar('PII anonymization', before.enabled, mine.enabled, theirs.enabled)
  for (const { key, label } of RULES) {
    scalar(label, before.rules[key], mine.rules[key], theirs.rules[key])
  }
  list('Always-mask terms', before.alwaysMask, theirs.alwaysMask, sameTerm)
  list('Never-mask words', before.neverMask, theirs.neverMask, sameWord)
  scalar('Minimum confidence', before.minScore, mine.minScore, theirs.minScore)
  scalar(
    'Confidence for everyday words',
    before.commonWordMinScore,
    mine.commonWordMinScore,
    theirs.commonWordMinScore,
  )
  scalar('Context rule', before.contextRule, mine.contextRule, theirs.contextRule)
  return result
}

/** Why a term cannot be added, or undefined. The message never echoes the term. */
export function termError(term: string, count: number, duplicate: boolean): string | undefined {
  if (term === '') return 'Enter a term.'
  if ([...term].length > MAX_TERM_LENGTH) return `At most ${MAX_TERM_LENGTH} characters.`
  if (/\p{Cc}/u.test(term)) return 'Control characters are not allowed.'
  if (count >= MAX_TERMS) return `At most ${MAX_TERMS} entries.`
  if (duplicate) return 'This term is already in the list.'
  return undefined
}

/** Message for a failed policy write. */
export function policyErrorMessage(err: unknown): string {
  if (!(err instanceof ApiError)) return 'Failed to save the privacy policy.'
  switch (err.code) {
    case 'pii_policy_conflict':
      return 'Someone else saved this policy in the meantime. Your changes were not saved.'
    case 'pii_policy_floor':
      return `This would go below the global configuration. ${err.message}`
    case 'pii_policy_tighten_only':
      return `A team policy can only add protection. ${err.message}`
    case 'pii_policy_invalid':
      return `The policy is not valid. ${err.message}`
    case 'feature_unavailable':
      return 'PII governance requires a Pro license. The policy was not changed.'
    default:
      return err.message
  }
}
