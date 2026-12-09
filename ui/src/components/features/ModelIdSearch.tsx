import { useState } from 'react'
import { Input } from '../ui/Input'
import { providerHasListPrice, useCatalogModelSearch } from '../../hooks/usePricing'
import { useMe } from '../../hooks/useMe'

export interface ModelIdSearchProps {
  provider: string
  /** Called with the chosen catalog model id. */
  onSelect: (modelId: string) => void
  disabled?: boolean
}

const priceFormat = new Intl.NumberFormat('en-US', { maximumFractionDigits: 4 })

function formatPrice(value: number | null | undefined): string {
  return value == null ? '-' : priceFormat.format(value)
}

/**
 * Provider-scoped search over the price catalog model ids. Renders nothing for self-hosted
 * providers or callers below org admin.
 */
export function ModelIdSearch({ provider, onSelect, disabled = false }: ModelIdSearchProps) {
  const { data: me } = useMe()
  const allowed = me?.is_system_admin === true || me?.role === 'org_admin' || me?.role === 'system_admin'
  const [q, setQ] = useState('')
  const visible = allowed && providerHasListPrice(provider)
  const { data, isLoading, isError, refetch } = useCatalogModelSearch(provider, q, visible)

  if (!visible) return null

  const results = data?.data ?? []

  return (
    <div className="space-y-2">
      <Input
        label="Find model id"
        value={q}
        onChange={(e) => setQ(e.target.value)}
        placeholder="Search the official model list, e.g. nano"
        spellCheck={false}
        autoComplete="off"
        disabled={disabled}
      />
      {isLoading && <div className="h-8 animate-pulse rounded-md bg-bg-tertiary" aria-label="Loading model ids" />}
      {isError && (
        <p role="alert" className="text-xs text-error">
          Could not load model ids.{' '}
          <button type="button" className="underline" onClick={() => void refetch()}>
            Retry
          </button>
        </p>
      )}
      {!isLoading && !isError && data && results.length === 0 && (
        <p className="text-xs text-text-tertiary">No matching model ids for this provider.</p>
      )}
      {results.length > 0 && (
        <ul
          aria-label="Model id results"
          className="max-h-48 divide-y divide-border overflow-y-auto rounded-md border border-border bg-bg-secondary"
        >
          {results.map((r) => (
            <li key={r.model_id}>
              <button
                type="button"
                disabled={disabled}
                onClick={() => {
                  onSelect(r.model_id)
                  setQ('')
                }}
                className="flex w-full flex-wrap items-center justify-between gap-2 px-3 py-2 text-left text-xs hover:bg-bg-tertiary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              >
                <span className="font-mono text-text-primary">{r.model_id}</span>
                <span className="text-text-tertiary">
                  {r.type}
                  {r.release_date ? ` · ${r.release_date}` : ''} · in {formatPrice(r.input_price_per_1m)} / out{' '}
                  {formatPrice(r.output_price_per_1m)} per 1M
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
