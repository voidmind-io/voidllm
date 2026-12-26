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

/** Rounds a price to 6 decimals. */
function roundPrice(n: number): number {
  return Number(n.toFixed(6))
}

/** Formats a per-1M price in US dollars without trailing zeros. */
function formatPrice(n: number): string {
  return `$${roundPrice(n)}`
}

/** Describes the price components of a price set on one line. */
export function describePrices(p: PriceSet | ListPrice): string {
  const out = p.output_price_per_1m == null ? 'n/a' : formatPrice(p.output_price_per_1m)
  const parts = [`in ${formatPrice(p.input_price_per_1m)}`, `out ${out}`]
  if ((p.cached_input_price_per_1m ?? 0) > 0) parts.push(`cache read ${formatPrice(p.cached_input_price_per_1m ?? 0)}`)
  if ((p.cache_write_price_per_1m ?? 0) > 0) parts.push(`cache write ${formatPrice(p.cache_write_price_per_1m ?? 0)}`)
  return parts.join(' · ')
}

/**
 * Returns the price fields present in a list price, rounded to 6 decimals.
 * The input price is always present; the others only when the list price has them.
 */
export function listPriceParams(p: ListPrice): PriceParams {
  const out: PriceParams = { input_price_per_1m: roundPrice(p.input_price_per_1m) }
  // An explicit 0 output price is applied; only an absent one is left alone.
  if (p.output_price_per_1m != null) out.output_price_per_1m = roundPrice(p.output_price_per_1m)
  if ((p.cached_input_price_per_1m ?? 0) > 0) out.cached_input_price_per_1m = roundPrice(p.cached_input_price_per_1m ?? 0)
  if ((p.cache_write_price_per_1m ?? 0) > 0) out.cache_write_price_per_1m = roundPrice(p.cache_write_price_per_1m ?? 0)
  return out
}

/** Merges a list price into form values: present fields are replaced, all others are kept. */
export function applyListPrice(current: PriceFormValues, p: ListPrice): PriceFormValues {
  const params = listPriceParams(p)
  const s = (n: number | undefined, keep: string) => (n === undefined ? keep : String(n))
  return {
    input: s(params.input_price_per_1m, current.input),
    output: s(params.output_price_per_1m, current.output),
    cachedInput: s(params.cached_input_price_per_1m, current.cachedInput),
    cacheWrite: s(params.cache_write_price_per_1m, current.cacheWrite),
  }
}
