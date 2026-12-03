import { useState } from 'react'
import { Button } from '../ui/Button'
import { useMe } from '../../hooks/useMe'
import { useCatalogLookup, type ListPrice } from '../../hooks/usePricing'
import {
  applyListPrice,
  currencySymbol,
  describeListPrice,
  describePrices,
  isUsd,
  parseRate,
  RATE_MESSAGE,
  type PriceFormValues,
} from '../../lib/listPrice'

function num(v: string): number {
  const n = Number(v)
  return v.trim() === '' || Number.isNaN(n) ? 0 : n
}

function sameAsList(values: PriceFormValues, list: ListPrice): boolean {
  // Only fields the list price carries are compared.
  return (
    num(values.input) === list.input_price_per_1m &&
    (list.output_price_per_1m == null || num(values.output) === list.output_price_per_1m) &&
    (list.cached_input_price_per_1m == null || num(values.cachedInput) === list.cached_input_price_per_1m) &&
    (list.cache_write_price_per_1m == null || num(values.cacheWrite) === list.cache_write_price_per_1m)
  )
}

function isEmpty(values: PriceFormValues): boolean {
  return num(values.input) === 0 && num(values.output) === 0 && num(values.cachedInput) === 0 && num(values.cacheWrite) === 0
}

export interface PriceListHintProps {
  provider: string
  name: string
  bedrockModelId?: string
  values: PriceFormValues
  onApply: (values: PriceFormValues) => void
  /** Edit mode compares against current values and reports differences. */
  mode: 'create' | 'edit'
  disabled?: boolean
}

/** Shows the models.dev list price for the entered model with an Apply button. Never applies on its own. */
export function PriceListHint({ provider, name, bedrockModelId, values, onApply, mode, disabled }: PriceListHintProps) {
  const { data } = useCatalogLookup({ provider, name, bedrockModelId })
  const { data: me } = useMe()
  const [rateText, setRateText] = useState('')
  const currency = me?.currency
  const usd = isUsd(currency)
  const match = data?.match
  if (!data || !match) return null

  const rate = usd ? 1 : parseRate(rateText)
  const matches = usd && sameAsList(values, match)
  // Prices in another currency cannot be compared with a USD list price.
  const differs = mode === 'edit' && usd && !isEmpty(values) && !matches
  if (mode === 'edit' && (matches || (!usd && !isEmpty(values)))) return null

  const label = differs ? 'List price differs' : `List price (models.dev, ${data.snapshot_date})`
  const suffix = differs ? ` (models.dev, ${data.snapshot_date})` : ''
  const code = (currency ?? '').toUpperCase()

  return (
    <div
      className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-md border border-border bg-bg-tertiary/40 px-3 py-2 text-xs text-text-secondary"
      data-testid="price-list-hint"
    >
      <span className="min-w-0 flex-1">
        <span className="text-text-primary">{label}</span>
        {suffix}: {describeListPrice(match)}
        {match.approximate && (
          <span className="ml-2 text-warning">
            approximate match ({match.canonical_id}), please verify
          </span>
        )}
      </span>
      {!usd && (
        <div className="basis-full space-y-1">
          {!isEmpty(values) && (
            <p>
              Current: {describePrices(
                {
                  input_price_per_1m: num(values.input),
                  output_price_per_1m: num(values.output),
                  cached_input_price_per_1m: num(values.cachedInput),
                  cache_write_price_per_1m: num(values.cacheWrite),
                },
                currency,
              )}
            </p>
          )}
          <label className="flex items-center gap-2">
            <span>Exchange rate (1 USD = x {code})</span>
            <input
              type="text"
              inputMode="decimal"
              aria-label={`Exchange rate (1 USD = x ${code})`}
              value={rateText}
              onChange={(e) => setRateText(e.target.value)}
              disabled={disabled}
              placeholder={currencySymbol(currency)}
              className="w-24 rounded border border-border bg-bg-secondary px-2 py-1 text-text-primary"
            />
          </label>
          {rateText.trim() !== '' && rate === null && (
            <p role="alert" className="text-warning">
              {RATE_MESSAGE}
            </p>
          )}
        </div>
      )}
      <Button
        variant="secondary"
        size="sm"
        onClick={() => rate !== null && onApply(applyListPrice(values, match, rate))}
        disabled={disabled || rate === null}
        aria-label="Apply list price"
      >
        Apply
      </Button>
    </div>
  )
}
