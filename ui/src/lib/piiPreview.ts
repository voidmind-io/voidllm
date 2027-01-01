export type PiiPreviewReason = 'ok' | 'partial' | 'pii_disabled' | 'model_private' | 'pii_filter_off' | 'mixed_off'

export interface PiiReplacement {
  pseudonym: string
  type: string
  original: string
}

export interface PiiPreviewMessage {
  role: string
  text: string
}

export type PiiPreviewCoverage = 'all' | 'partial' | 'none'

export interface PiiPreviewResponse {
  applies: boolean
  reason: PiiPreviewReason
  coverage: PiiPreviewCoverage
  unfiltered_targets?: number
  messages: PiiPreviewMessage[]
  replacements: PiiReplacement[]
  truncated?: boolean
}

export interface PiiPreviewError {
  status: number
  code: string
  message: string
}

export const PII_PREVIEW_RATE_LIMITED = 'preview_rate_limited'
export const PII_PREVIEW_ENDPOINT = '/api/v1/playground/pii-preview'
export const PII_PREVIEW_STORAGE_KEY = 'voidllm_playground_pii_preview'

export type PiiSegment =
  | { kind: 'text'; text: string }
  | { kind: 'pii'; pseudonym: string; original: string; type: string }

function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

/**
 * Splits pseudonymized text into verbatim segments and pseudonym segments.
 * Segments between pseudonyms are verbatim copies of the original text, so
 * substituting each pseudonym with its original value rebuilds the original.
 * All indices are JS string indices (UTF-16 code units); no byte offsets.
 */
export function segmentPseudonymized(text: string, replacements: PiiReplacement[]): PiiSegment[] {
  const byPseudonym = new Map<string, PiiReplacement>()
  for (const r of replacements) {
    if (r.pseudonym !== '' && !byPseudonym.has(r.pseudonym)) byPseudonym.set(r.pseudonym, r)
  }
  if (byPseudonym.size === 0) return text === '' ? [] : [{ kind: 'text', text }]

  // Longest first so a pseudonym that prefixes another cannot shadow it.
  const pattern = new RegExp(
    [...byPseudonym.keys()]
      .sort((a, b) => b.length - a.length)
      .map(escapeRegExp)
      .join('|'),
    'g',
  )

  const segments: PiiSegment[] = []
  let last = 0
  for (const match of text.matchAll(pattern)) {
    const start = match.index
    const rep = byPseudonym.get(match[0])
    if (rep === undefined) continue
    if (start > last) segments.push({ kind: 'text', text: text.slice(last, start) })
    segments.push({ kind: 'pii', pseudonym: rep.pseudonym, original: rep.original, type: rep.type })
    last = start + match[0].length
  }
  if (last < text.length) segments.push({ kind: 'text', text: text.slice(last) })
  return segments
}

export interface PiiTypeInfo {
  label: string
  /** Plain-words description used in tooltips. */
  words: string
  className: string
}

const NAME: PiiTypeInfo = { label: 'NAME', words: 'a person name', className: 'bg-sky-500/20 text-sky-200 border-sky-400/50 light:text-sky-900 light:border-sky-600' }
const PLACE: PiiTypeInfo = { label: 'PLACE', words: 'a place', className: 'bg-emerald-500/20 text-emerald-200 border-emerald-400/50 light:text-emerald-900 light:border-emerald-600' }
const ORG: PiiTypeInfo = { label: 'ORG', words: 'an organization', className: 'bg-amber-500/20 text-amber-200 border-amber-400/50 light:text-amber-900 light:border-amber-600' }
const EMAIL: PiiTypeInfo = { label: 'EMAIL', words: 'an email address', className: 'bg-pink-500/20 text-pink-200 border-pink-400/50 light:text-pink-900 light:border-pink-600' }
const IBAN: PiiTypeInfo = { label: 'IBAN', words: 'a bank account number', className: 'bg-rose-500/20 text-rose-200 border-rose-400/50 light:text-rose-900 light:border-rose-600' }
const PHONE: PiiTypeInfo = { label: 'PHONE', words: 'a phone number', className: 'bg-teal-500/20 text-teal-200 border-teal-400/50 light:text-teal-900 light:border-teal-600' }
const GENERIC: PiiTypeInfo = { label: 'PII', words: 'sensitive data', className: 'bg-violet-500/20 text-violet-200 border-violet-400/50 light:text-violet-900 light:border-violet-600' }

const TYPE_MAP: Record<string, PiiTypeInfo> = {
  NAME: NAME,
  PERSON: NAME,
  PER: NAME,
  NM: NAME,
  LOCATION: PLACE,
  LOC: PLACE,
  CITY: PLACE,
  PLACE: PLACE,
  ADDRESS: PLACE,
  ORG: ORG,
  ORGANIZATION: ORG,
  ORGANISATION: ORG,
  COMPANY: ORG,
  EMAIL: EMAIL,
  IBAN: IBAN,
  PHONE: PHONE,
  PHONE_NUMBER: PHONE,
}

export function piiTypeInfo(type: string): PiiTypeInfo {
  return TYPE_MAP[type.trim().toUpperCase()] ?? GENERIC
}

export function piiPartialText(unfilteredTargets: number): string {
  const n = unfilteredTargets > 0 ? String(unfilteredTargets) : 'some'
  return `PII partial: ${n} of the possible targets for this model send text unfiltered (fallback or other deployment)`
}

interface CoverageFields {
  applies: boolean
  coverage?: PiiPreviewCoverage
}

/** Coverage with a fallback for responses that predate the field. */
export function effectiveCoverage(e: CoverageFields): PiiPreviewCoverage {
  return e.coverage ?? (e.applies ? 'all' : 'none')
}

const BADGE_BY_REASON: Record<PiiPreviewReason, { text: string; variant: 'success' | 'muted' | 'warning' }> = {
  ok: { text: 'PII on', variant: 'success' },
  model_private: { text: 'PII off: private model', variant: 'muted' },
  pii_disabled: { text: 'PII off', variant: 'muted' },
  pii_filter_off: { text: 'PII filter off for this model', variant: 'warning' },
  mixed_off: { text: 'PII off', variant: 'muted' },
  partial: { text: 'PII partial', variant: 'warning' },
}

export interface PiiBadgeInfo {
  text: string
  variant: 'success' | 'muted' | 'warning'
  title?: string
}

export function piiBadgeFor(e: CoverageFields & { reason: PiiPreviewReason; unfilteredTargets: number }): PiiBadgeInfo {
  const coverage = effectiveCoverage(e)
  if (coverage === 'partial') {
    return { text: 'PII partial', variant: 'warning', title: piiPartialText(e.unfilteredTargets) }
  }
  if (coverage === 'none' || !e.applies) {
    const fallback = e.reason === 'ok' || e.reason === 'partial' ? 'pii_disabled' : e.reason
    if (fallback === 'mixed_off') return { ...BADGE_BY_REASON.mixed_off, title: 'PII off for all targets of this model' }
    return BADGE_BY_REASON[fallback]
  }
  return BADGE_BY_REASON.ok
}

const INFO_LINES: Record<PiiPreviewReason, string> = {
  ok: 'PII filtering is off for this message',
  partial: 'PII filtering is off for this message',
  mixed_off: 'PII filtering is off for this message: it is off for all targets of this model',
  model_private: 'PII filtering is off for this message: the model is private, so nothing leaves your infrastructure',
  pii_disabled: 'PII filtering is off for this message: it is disabled for this organization',
  pii_filter_off: 'PII filtering is off for this message: the filter is turned off for this model',
}

export function piiInfoLine(reason: PiiPreviewReason): string {
  return INFO_LINES[reason]
}

/**
 * Non-reversible 32-bit fingerprint of a credential, used only to notice that
 * the credential changed. The credential itself is never stored.
 */
export function credentialFingerprint(token: string): string {
  let h = 0x811c9dc5
  for (let i = 0; i < token.length; i++) {
    h ^= token.charCodeAt(i)
    h = Math.imul(h, 0x01000193)
  }
  return (h >>> 0).toString(16)
}
