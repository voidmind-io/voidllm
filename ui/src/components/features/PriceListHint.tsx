import { Button } from '../ui/Button'
import { useMe } from '../../hooks/useMe'
import { currencyWarning } from '../../lib/listPrice'
import { useCatalogLookup, type ListPrice } from '../../hooks/usePricing'
import { describeListPrice, listPriceToForm, type PriceFormValues } from '../../lib/listPrice'

function num(v: string): number {
  const n = Number(v)
  return v.trim() === '' || Number.isNaN(n) ? 0 : n
}

function sameAsList(values: PriceFormValues, list: ListPrice): boolean {
  return (
    num(values.input) === (list.input_price_per_1m ?? 0) &&
    num(values.output) === (list.output_price_per_1m ?? 0) &&
    num(values.cachedInput) === (list.cached_input_price_per_1m ?? 0) &&
    num(values.cacheWrite) === (list.cache_write_price_per_1m ?? 0)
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
  const warning = currencyWarning(me?.currency)
  const match = data?.match
  if (!data || !match) return null

  const matches = sameAsList(values, match)
  const differs = mode === 'edit' && !isEmpty(values) && !matches
  if (mode === 'edit' && matches) return null

  const label = differs ? 'List price differs' : `List price (models.dev, ${data.snapshot_date})`
  const suffix = differs ? ` (models.dev, ${data.snapshot_date})` : ''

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
      {warning !== null && (
        <span role="alert" className="basis-full text-warning">
          {warning}
        </span>
      )}
      <Button
        variant="secondary"
        size="sm"
        onClick={() => onApply(listPriceToForm(match))}
        disabled={disabled}
        aria-label="Apply list price"
      >
        Apply
      </Button>
    </div>
  )
}
