import type { ListPrice, PriceSet } from '../hooks/usePricing'

/** Price field values as typed in the form (empty string = unset). */
export interface PriceFormValues {
  input: string
  output: string
  cachedInput: string
  cacheWrite: string
}

/** Price fields of a model update request. */
export interface PriceParams {
  input_price_per_1m?: number
  output_price_per_1m?: number
  cached_input_price_per_1m?: number
  cache_write_price_per_1m?: number
}

/** Reports whether the currency is USD (or unset, which means USD). */
export function isUsd(currency: string | undefined): boolean {
  return !currency || currency.toUpperCase() === 'USD'
}

/** Returns the display symbol of a currency code, falling back to the code. */
export function currencySymbol(currency: string | undefined): string {
  if (isUsd(currency)) return '$'
  const code = (currency ?? '').toUpperCase()
  try {
    const part = new Intl.NumberFormat('en', { style: 'currency', currency: code })
      .formatToParts(0)
      .find((p) => p.type === 'currency')
    if (part && part.value !== '') return part.value
  } catch {
    // unknown code: fall through to the code itself
  }
  return code
}

/** Formats a per-1M price with the currency symbol and no trailing zeros. */
export function formatMoney(n: number, currency?: string): string {
  const symbol = currencySymbol(currency)
  return `${symbol}${Number(n.toFixed(6))}`
}

/** Formats a per-1M USD price without trailing zeros. */
export function formatListPrice(n: number): string {
  return formatMoney(n, 'USD')
}

/** Describes the price components of a price set on one line. */
export function describePrices(p: PriceSet | ListPrice, currency?: string): string {
  const out = p.output_price_per_1m == null ? 'n/a' : formatMoney(p.output_price_per_1m, currency)
  const parts = [`in ${formatMoney(p.input_price_per_1m, currency)}`, `out ${out}`]
  if ((p.cached_input_price_per_1m ?? 0) > 0) parts.push(`cache read ${formatMoney(p.cached_input_price_per_1m ?? 0, currency)}`)
  if ((p.cache_write_price_per_1m ?? 0) > 0) parts.push(`cache write ${formatMoney(p.cache_write_price_per_1m ?? 0, currency)}`)
  return parts.join(' · ')
}

/** Describes the price components of a list price (USD) on one line. */
export function describeListPrice(p: ListPrice): string {
  return describePrices(p, 'USD')
}

/** Largest accepted exchange rate. */
export const MAX_RATE = 1_000_000

/** Message shown for an unusable exchange rate. */
export const RATE_MESSAGE = 'Enter an exchange rate above 0 and up to 1,000,000.'

/** Parses an exchange rate input; returns null unless it is finite, above 0 and at most MAX_RATE. */
export function parseRate(s: string): number | null {
  const n = Number(s)
  return s.trim() !== '' && Number.isFinite(n) && n > 0 && n <= MAX_RATE ? n : null
}

/** Converts a USD price with an exchange rate, rounded to 6 decimals. */
export function convertPrice(usd: number, rate: number): number {
  return Number((usd * rate).toFixed(6))
}

/**
 * Returns the price fields present in a list price, converted with the rate.
 * The input price is always present; the others only when the list price has them.
 */
export function listPriceParams(p: ListPrice, rate = 1): PriceParams {
  const out: PriceParams = { input_price_per_1m: convertPrice(p.input_price_per_1m, rate) }
  // An explicit 0 output price is applied; only an absent one is left alone.
  if (p.output_price_per_1m != null) out.output_price_per_1m = convertPrice(p.output_price_per_1m, rate)
  if ((p.cached_input_price_per_1m ?? 0) > 0) out.cached_input_price_per_1m = convertPrice(p.cached_input_price_per_1m ?? 0, rate)
  if ((p.cache_write_price_per_1m ?? 0) > 0) out.cache_write_price_per_1m = convertPrice(p.cache_write_price_per_1m ?? 0, rate)
  return out
}

/** Merges a list price into form values: present fields are replaced, all others are kept. */
export function applyListPrice(current: PriceFormValues, p: ListPrice, rate = 1): PriceFormValues {
  const params = listPriceParams(p, rate)
  const s = (n: number | undefined, keep: string) => (n === undefined ? keep : String(n))
  return {
    input: s(params.input_price_per_1m, current.input),
    output: s(params.output_price_per_1m, current.output),
    cachedInput: s(params.cached_input_price_per_1m, current.cachedInput),
    cacheWrite: s(params.cache_write_price_per_1m, current.cacheWrite),
  }
}
