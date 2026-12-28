// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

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
/** Server limit on the never-mask words of all levels together. */
export const MAX_MERGED_NEVER_MASK = 1000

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

export interface DroppedChange {
  field: string
  label: string
}

/**
 * Switches to Off that a lock keeps from being saved. draftToPolicy sends the
 * stored value in their place.
 */
export function droppedChanges(
  draft: Draft,
  lockedBy: PIIPolicyResponse['locked_by'],
  stored: PIIPolicy,
): DroppedChange[] {
  const fields = [
    { field: 'enabled', label: 'PII filter', mine: draft.enabled, saved: stored.enabled },
    ...RULES.map(({ key, label }) => ({
      field: `rules.${key}`,
      label,
      mine: draft.rules[key],
      saved: stored.rules?.[key],
    })),
  ]
  return fields.filter((f) => f.mine === false && f.saved !== false && lockedBy[f.field] !== undefined)
}

/**
 * Builds the PUT document. Inherited fields are left out. A locked field keeps
 * its stored value: the server rejects a new false there, and dropping a stored
 * one would delete a choice the user did not touch.
 */
export function draftToPolicy(
  draft: Draft,
  scope: PIIScope,
  lockedBy: PIIPolicyResponse['locked_by'],
  stored: PIIPolicy,
): PIIPolicy {
  const pick = (field: string, value: boolean | undefined, kept: boolean | undefined) =>
    value === false && lockedBy[field] !== undefined ? kept : value
  const policy: PIIPolicy = {}
  const enabled = pick('enabled', draft.enabled, stored.enabled)
  if (enabled !== undefined) policy.enabled = enabled
  const rules: NonNullable<PIIPolicy['rules']> = {}
  for (const { key } of RULES) {
    const value = pick(`rules.${key}`, draft.rules[key], stored.rules?.[key])
    if (value !== undefined) rules[key] = value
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

export interface ScoreCheck {
  minScore?: string
  commonWordMinScore?: string
  /** Set when a stored team value is kept but the organization is stricter. */
  minScoreHint?: string
  commonWordMinScoreHint?: string
}

/**
 * Mirrors the server's score rules. A team may not exceed the organization
 * value, except with its unchanged stored value, and a team admin may not raise
 * or drop a stored team value.
 */
export function validateScores(
  draft: Draft,
  data: PIIPolicyResponse,
  stored: PIIPolicy,
  isOrgAdmin: boolean,
): ScoreCheck {
  const check = (
    text: string,
    limit: number,
    saved: number | undefined,
  ): { error?: string; hint?: string } => {
    const kept = data.scope === 'team' && !isOrgAdmin ? saved : undefined
    const value = parseScore(text)
    if (value === undefined) {
      return kept === undefined ? {} : { error: 'Only an organization admin can remove this value.' }
    }
    if (!(value > 0 && value <= 1)) return { error: 'Enter a number above 0 and at most 1.' }
    if (data.scope !== 'team') return {}
    if (value > limit) {
      return value === saved
        ? {
            hint: data.active
              ? `The stricter organization value ${limit} applies.`
              : `The organization value ${limit} is stricter than this one.`,
          }
        : { error: `A team cannot be above the organization value ${limit}.` }
    }
    if (kept !== undefined && value > kept) {
      return { error: `Only an organization admin can raise this above ${kept}.` }
    }
    return {}
  }
  const min = check(draft.minScore, data.inherited.ner.min_score, stored.ner?.min_score)
  const common = check(
    draft.commonWordMinScore,
    data.inherited.ner.common_word_min_score,
    stored.ner?.common_word_min_score,
  )
  const minValue = parseScore(draft.minScore)
  const commonValue = parseScore(draft.commonWordMinScore)
  if (!common.error && minValue !== undefined && commonValue !== undefined && commonValue < minValue) {
    common.error = 'Must not be below the minimum confidence.'
  }
  return {
    minScore: min.error,
    minScoreHint: min.hint,
    commonWordMinScore: common.error,
    commonWordMinScoreHint: common.hint,
  }
}

/** Why a term list is too long to save, or undefined. */
export function overLimit(count: number): string | undefined {
  const excess = count - MAX_TERMS
  if (excess <= 0) return undefined
  return `The list has ${count} entries, at most ${MAX_TERMS} are allowed. Remove ${excess} to save.`
}

/**
 * A term as the server compares it: NFC, one space for every run of white space,
 * none at the ends. The classes of \s and trim() are not the server's: they also
 * take U+FEFF, which is part of a term there.
 */
const canonicalTerm = (term: string) =>
  term.normalize('NFC').replace(/\p{White_Space}+/gu, ' ').replace(/^ | $/g, '')

// Equal for all strings that fold alike, and for some more. It spares a
// regular expression for nearly every pair that differs.
const roughFold = (s: string) => s.toLowerCase().toUpperCase().toLowerCase()

/** Equality under Unicode simple case folding, as the flags i and u compare. */
function foldsAlike(a: string, b: string): boolean {
  const x = canonicalTerm(a)
  const y = canonicalTerm(b)
  if (x === y) return true
  if (roughFold(x) !== roughFold(y)) return false
  return new RegExp(`^${x.replace(/[\\^$.*+?()[\]{}|]/g, '\\$&')}$`, 'iu').test(y)
}

export const sameTerm = (a: PIITerm, b: PIITerm) => a.type === b.type && foldsAlike(a.term, b.term)

export const sameWord = (a: string, b: string) => foldsAlike(a, b)

function rebaseList<T>(before: T[], mine: T[], theirs: T[], same: (a: T, b: T) => boolean): T[] {
  const has = (list: T[], item: T) => list.some((other) => same(other, item))
  const kept = theirs.filter((t) => !(has(before, t) && !has(mine, t)))
  const added = mine.filter((m) => !has(before, m) && !has(kept, m))
  return [...kept, ...added]
}

/** True when both inputs mean the same score, e.g. "0,50" and "0.5". */
export const sameScore = (a: string, b: string) => Object.is(parseScore(a), parseScore(b))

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
    minScore: sameScore(before.minScore, mine.minScore) ? theirs.minScore : mine.minScore,
    commonWordMinScore: sameScore(before.commonWordMinScore, mine.commonWordMinScore)
      ? theirs.commonWordMinScore
      : mine.commonWordMinScore,
    contextRule: pick(before.contextRule, mine.contextRule, theirs.contextRule),
  }
}

export interface TheirChanges {
  /** Fields another writer changed. Never contains terms. */
  changed: string[]
  /** Of those, fields the user also edited, so the user's value stays. */
  overridden: string[]
  /** Term lists both changed, so the result combines both. */
  combined: string[]
}

/** Names the fields that differ between the old base and the newly loaded policy. */
export function describeChanges(before: Draft, mine: Draft, theirs: Draft): TheirChanges {
  const result: TheirChanges = { changed: [], overridden: [], combined: [] }
  const scalar = <T>(label: string, b: T, m: T, t: T, same: (x: T, y: T) => boolean = Object.is) => {
    if (same(b, t)) return
    result.changed.push(label)
    if (!same(m, b) && !same(m, t)) result.overridden.push(label)
  }
  const list = <T>(label: string, b: T[], m: T[], t: T[], same: (x: T, y: T) => boolean) => {
    const missing = (from: T[], other: T[]) =>
      from.filter((x) => !other.some((y) => same(x, y))).length
    const added = missing(t, b)
    const removed = missing(b, t)
    if (added + removed === 0) return
    result.changed.push(`${label} (${added} added, ${removed} removed)`)
    if (missing(m, b) + missing(b, m) > 0) result.combined.push(label)
  }
  scalar('PII filter', before.enabled, mine.enabled, theirs.enabled)
  for (const { key, label } of RULES) {
    scalar(label, before.rules[key], mine.rules[key], theirs.rules[key])
  }
  list('Always-mask terms', before.alwaysMask, mine.alwaysMask, theirs.alwaysMask, sameTerm)
  list('Never-mask words', before.neverMask, mine.neverMask, theirs.neverMask, sameWord)
  scalar('Minimum confidence', before.minScore, mine.minScore, theirs.minScore, sameScore)
  scalar(
    'Confidence for everyday words',
    before.commonWordMinScore,
    mine.commonWordMinScore,
    theirs.commonWordMinScore,
    sameScore,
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

/** Texts around removing a stored policy: the button, the confirmation, the toast. */
export function removalTexts(
  scope: PIIScope,
  {
    unreadable,
    licensed,
    orgPolicy,
  }: {
    unreadable: boolean
    licensed: boolean
    /**
     * Set for a team policy removed while the organization policy cannot be
     * read, or while it is not known whether it can.
     */
    orgPolicy?: 'unreadable' | 'unknown'
  },
) {
  const noun = scope === 'org' ? 'organization' : 'team'
  let after =
    scope === 'org'
      ? 'The organization then follows the global configuration. Team policies stay in place.'
      : 'The team then follows the organization policy only.'
  let lost = unreadable
    ? 'The stored settings cannot be read and are deleted with it.'
    : 'Its always-mask terms are no longer masked.'
  // Whether the team policy itself can be read is then not known.
  if (orgPolicy) {
    after = 'The settings and terms of the team policy are deleted.'
    lost = orgPolicy === 'unreadable' ? 'The organization policy still has to be replaced or removed.' : ''
  }
  const unlicensed = licensed ? '' : ' Creating a new policy needs a Pro license.'
  return {
    title: `Remove ${noun} policy`,
    description: `${[after, lost].filter(Boolean).join(' ')}${unlicensed}`,
    removed: `${scope === 'org' ? 'Organization' : 'Team'} policy removed`,
    notRemoved: `The ${noun} policy was not removed. Someone else had changed it; the latest version is loaded.`,
  }
}

/** Toast after one's own write that is stored but not enforced yet. */
export const NOT_IN_FORCE_MESSAGE = 'Change saved, but not in force yet'

/** Message for a failed policy write. */
export function policyErrorMessage(err: unknown): string {
  if (!(err instanceof ApiError)) return 'Failed to save the privacy policy.'
  switch (err.code) {
    case 'pii_policy_floor':
      return `This would go below the global configuration. ${err.message}`
    case 'pii_policy_tighten_only':
      return `A team policy can only add protection. ${err.message}`
    case 'pii_policy_invalid':
      return `The policy is not valid. ${err.message}`
    case 'pii_policy_org_unreadable':
      return 'The policy was not saved: the organization policy cannot be read. An organization admin has to replace or remove it first. Your changes are kept.'
    case 'feature_unavailable':
      return 'PII governance requires a Pro or Enterprise license. The policy was not changed.'
    default:
      return err.message
  }
}
