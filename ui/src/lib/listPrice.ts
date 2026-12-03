import type { ListPrice } from '../hooks/usePricing'

/** Price field values as typed in the form (empty string = unset). */
export interface PriceFormValues {
  input: string
  output: string
  cachedInput: string
  cacheWrite: string
}

/** Formats a per-1M price as a dollar amount without trailing zeros. */
export function formatListPrice(n: number): string {
  return `$${Number(n.toFixed(6))}`
}

/** Describes the price components of a list price on one line. */
export function describeListPrice(p: ListPrice): string {
  const parts = [`in ${formatListPrice(p.input_price_per_1m)}`, `out ${formatListPrice(p.output_price_per_1m)}`]
  if ((p.cached_input_price_per_1m ?? 0) > 0) parts.push(`cache read ${formatListPrice(p.cached_input_price_per_1m ?? 0)}`)
  if ((p.cache_write_price_per_1m ?? 0) > 0) parts.push(`cache write ${formatListPrice(p.cache_write_price_per_1m ?? 0)}`)
  return parts.join(' · ')
}

/** Converts a list price into form field strings. */
export function listPriceToForm(p: ListPrice): PriceFormValues {
  const s = (n: number | undefined) => ((n ?? 0) > 0 ? String(n) : '')
  return {
    input: s(p.input_price_per_1m),
    output: s(p.output_price_per_1m),
    cachedInput: s(p.cached_input_price_per_1m),
    cacheWrite: s(p.cache_write_price_per_1m),
  }
}

/** Returns a warning when the instance currency is not USD (list prices are never converted), else null. */
export function currencyWarning(currency: string | undefined): string | null {
  if (!currency || currency.toUpperCase() === 'USD') return null
  return `List prices are in USD; your instance uses ${currency.toUpperCase()}. Convert before applying.`
}
