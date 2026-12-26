import { twMerge } from 'tailwind-merge'

/** Merge class names using tailwind-merge to resolve conflicting Tailwind classes. */
export function cn(...classes: (string | false | null | undefined)[]): string {
  return twMerge(classes.filter(Boolean).join(' '))
}

/** Format a number with locale-aware separators. */
export function formatNumber(n: number): string {
  return new Intl.NumberFormat().format(n)
}

/** Format a token count with locale-aware separators. */
export function formatTokens(n: number): string {
  return new Intl.NumberFormat().format(n)
}

/** Fraction digits of a cost: small amounts get more, LLM costs are often fractions of a cent. */
function costDigits(n: number): Intl.NumberFormatOptions {
  const decimals = Math.abs(n) < 0.01 ? 6 : Math.abs(n) < 1 ? 4 : 2
  return { minimumFractionDigits: 2, maximumFractionDigits: decimals }
}

/** Format a cost as a bare number, for when the currency is not to be had. */
export function formatCostAmount(n: number): string {
  return new Intl.NumberFormat('en-US', costDigits(n)).format(n)
}

/**
 * Format a cost in the given ISO currency, normally settings.currency as /me
 * reports it. Components use useCostFormatter, which supplies it. A code that
 * Intl refuses is written after the bare number.
 */
export function formatCost(n: number, currency: string): string {
  try {
    return new Intl.NumberFormat('en-US', { style: 'currency', currency, ...costDigits(n) }).format(n)
  } catch {
    return `${formatCostAmount(n)} ${currency}`
  }
}

/** Format an ISO UTC timestamp in the user's local timezone. */
export function formatDate(iso: string): string {
  return new Date(iso).toLocaleString()
}

/** Truncate a UUID or long ID for use as a secondary display hint. */
export function shortenId(id: string): string {
  if (!id) return ''
  return id.length <= 12 ? id : `${id.slice(0, 8)}…`
}

/** Result of parsing a "limit" form field. `error` is set when the raw input is invalid. */
export interface LimitInputResult {
  value: number
  error?: string
}

/**
 * Parse a rate/token limit form field where an empty string means "unlimited" (0).
 * Any other value must be a non-negative integer (digits only, no sign, no decimals)
 * within `Number.MAX_SAFE_INTEGER` - anything else (negative numbers, decimals,
 * non-numeric text) is reported as an error instead of being silently coerced to 0.
 */
export function parseLimitInput(value: string): LimitInputResult {
  const trimmed = value.trim()
  if (trimmed === '') return { value: 0 }
  if (!/^\d+$/.test(trimmed)) {
    return { value: 0, error: 'Enter a whole number of 0 or greater' }
  }
  const n = Number(trimmed)
  if (!Number.isSafeInteger(n)) {
    return { value: 0, error: 'Number is too large' }
  }
  return { value: n }
}

/** Whether two model lists name the same models, in any order. */
export function sameModels(a: string[], b: string[]): boolean {
  return a.length === b.length && a.every((m) => b.includes(m))
}

/** Maximum accepted cost limit, in currency units. */
export const MAX_COST_LIMIT = 1_000_000_000

/** Result of parsing a cost limit form field. `value` is a normalized decimal string. */
export interface MoneyInputResult {
  value: string
  error?: string
}

/**
 * Normalize a non-negative decimal string: strips leading zeros from the integer
 * part and trailing zeros from the fraction ("025.500" -> "25.5", "0.00" -> "0").
 * Returns "0" for empty or unparseable input.
 */
export function normalizeDecimal(value: string | undefined | null): string {
  if (!value) return '0'
  const [intPart = '', fracPart = ''] = value.trim().replace(',', '.').split('.')
  const i = intPart.replace(/^0+/, '') || '0'
  const f = fracPart.replace(/0+$/, '')
  return f ? `${i}.${f}` : i
}

/** Whether two decimal strings represent the same value. */
export function decimalEquals(a: string | undefined | null, b: string | undefined | null): boolean {
  return normalizeDecimal(a) === normalizeDecimal(b)
}

/**
 * Parse a cost limit form field. Empty means unlimited and yields "0". Otherwise the
 * input must be digits with an optional decimal part of up to 6 digits, separated by
 * a dot or a comma (no thousands separators), and at most 1,000,000,000.
 */
export function parseMoneyInput(input: string): MoneyInputResult {
  const trimmed = input.trim()
  if (trimmed === '') return { value: '0' }
  if (!/^(\d+([.,]\d{0,6})?|[.,]\d{1,6})$/.test(trimmed)) {
    return { value: '0', error: 'Enter an amount like 25 or 25.50 (up to 6 decimals)' }
  }
  const value = normalizeDecimal(trimmed)
  const [intPart = '0', fracPart = ''] = value.split('.')
  if (intPart.length > 10 || Number(intPart) > MAX_COST_LIMIT || (Number(intPart) === MAX_COST_LIMIT && fracPart !== '')) {
    return { value: '0', error: 'Amount must be at most 1,000,000,000' }
  }
  return { value }
}

/**
 * Parse a cost limit field honoring the license lock. When locked, the draft is ignored
 * and the stored value is returned unchanged, so it is neither validated nor submitted.
 */
export function effectiveMoneyInput(
  input: string,
  available: boolean,
  stored?: string | null,
): MoneyInputResult {
  if (!available) return { value: normalizeDecimal(stored) }
  return parseMoneyInput(input)
}

/** Convert a stored cost limit string to its form value ("0.00" -> "" = unlimited). */
export function costLimitToInput(stored: string | undefined | null): string {
  const n = normalizeDecimal(stored)
  return n === '0' ? '' : n
}

/**
 * Format an integer string with locale grouping, exact above MAX_SAFE_INTEGER
 * (Intl.NumberFormat accepts bigint). Non-integer input falls back to Number formatting.
 */
export function formatIntegerString(value: string, locale?: string): string {
  const trimmed = value.trim()
  if (!/^-?\d+$/.test(trimmed)) return new Intl.NumberFormat(locale).format(Number(value) || 0)
  return new Intl.NumberFormat(locale).format(BigInt(trimmed))
}

/**
 * Format a decimal amount (string or number) in the given ISO currency. The integer
 * part is formatted as a BigInt and the fraction digits (2 to 6) are appended from the
 * decimal string, so no precision is lost to floating point.
 */
export function formatMoney(value: string | number, currency = 'USD', locale?: string): string {
  const raw = typeof value === 'number' ? (Number.isFinite(value) ? value.toFixed(6) : '0') : value
  const text = /^\d+(\.\d+)?$/.test(raw.trim()) ? normalizeDecimal(raw) : '0'
  const [intPart = '0', fracPart = ''] = text.split('.')
  const frac = fracPart.slice(0, 6).padEnd(2, '0')
  const build = (code: string): string => {
    const nf = new Intl.NumberFormat(locale, {
      style: 'currency',
      currency: code,
      minimumFractionDigits: 0,
      maximumFractionDigits: 0,
    })
    const parts = nf.formatToParts(BigInt(intPart))
    const probe = new Intl.NumberFormat(locale, {
      style: 'currency',
      currency: code,
      minimumFractionDigits: 1,
      maximumFractionDigits: 1,
    }).formatToParts(1.5)
    const decimal = probe.find((p) => p.type === 'decimal')?.value ?? '.'
    const digits = new Intl.NumberFormat(locale, { useGrouping: false })
    const localized = [...frac].map((d) => digits.format(BigInt(d))).join('')
    let lastInteger = -1
    parts.forEach((p, i) => {
      if (p.type === 'integer') lastInteger = i
    })
    return parts
      .map((p, i) => (i === lastInteger ? `${p.value}${decimal}${localized}` : p.value))
      .join('')
  }
  try {
    return build(currency)
  } catch {
    return build('USD')
  }
}

/**
 * What a picker says when its list could not be read. A list read earlier is
 * complete and stays usable, so nothing is said then.
 */
export function loadFailure(
  query: { data?: unknown; error: Error | null },
  what: string,
): string | undefined {
  if (query.data !== undefined || !query.error) return undefined
  return `${what} could not be loaded: ${query.error.message}`
}
