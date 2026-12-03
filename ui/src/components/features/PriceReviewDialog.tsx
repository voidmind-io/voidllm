import { useMemo, useState } from 'react'
import { Dialog } from '../ui/Dialog'
import { Button } from '../ui/Button'
import { Badge } from '../ui/Badge'
import { Table } from '../ui/Table'
import type { Column } from '../ui/Table'
import { useUpdateModel } from '../../hooks/useModels'
import { useToast } from '../../hooks/useToast'
import type { PriceSuggestion, PriceSet, CatalogInfo } from '../../hooks/usePricing'
import { describeListPrice, describePrices, isUsd, listPriceParams, parseRate, RATE_MESSAGE } from '../../lib/listPrice'

type RowStatus = { state: 'pending' } | { state: 'done' } | { state: 'error'; message: string }

export interface PriceReviewDialogProps {
  open: boolean
  onClose: () => void
  suggestions: PriceSuggestion[]
  snapshotDate: string
  info?: CatalogInfo
  /** Instance currency; list prices are USD and converted with an exchange rate the admin enters. */
  currency?: string
}

function describeCurrent(p: PriceSet, currency?: string): string {
  const total =
    p.input_price_per_1m + p.output_price_per_1m + (p.cached_input_price_per_1m ?? 0) + (p.cache_write_price_per_1m ?? 0)
  if (total === 0) return 'no price'
  return describePrices(p, currency)
}

/** Lets a system admin review list price suggestions and apply the selected ones as normal model edits. */
export function PriceReviewDialog({ open, onClose, suggestions, snapshotDate, info, currency }: PriceReviewDialogProps) {
  const updateModel = useUpdateModel()
  const { toast } = useToast()

  const selectable = useMemo(() => suggestions.filter((s) => !s.read_only), [suggestions])
  const [selected, setSelected] = useState<Set<string>>(() => new Set(selectable.map((s) => s.model_id)))
  const [statuses, setStatuses] = useState<Record<string, RowStatus>>({})
  const [applying, setApplying] = useState(false)
  const [rateText, setRateText] = useState('')
  const usd = isUsd(currency)
  const rate = usd ? 1 : parseRate(rateText)
  const code = (currency ?? '').toUpperCase()

  const pendingSelected = selectable.filter((s) => selected.has(s.model_id) && statuses[s.model_id]?.state !== 'done')
  const allSelected = selectable.length > 0 && selectable.every((s) => selected.has(s.model_id))
  const doneCount = Object.values(statuses).filter((s) => s.state === 'done').length
  const failedCount = Object.values(statuses).filter((s) => s.state === 'error').length

  function toggle(id: string, on: boolean) {
    setSelected((prev) => {
      const next = new Set(prev)
      if (on) next.add(id)
      else next.delete(id)
      return next
    })
  }

  function toggleAll(on: boolean) {
    setSelected(on ? new Set(selectable.map((s) => s.model_id)) : new Set())
  }

  async function handleApply() {
    const targets = pendingSelected
    if (targets.length === 0 || rate === null) return
    setApplying(true)
    setStatuses((prev) => {
      const next = { ...prev }
      for (const t of targets) next[t.model_id] = { state: 'pending' }
      return next
    })
    let ok = 0
    let failed = 0
    for (const t of targets) {
      try {
        await updateModel.mutateAsync({
          modelId: t.model_id,
          params: listPriceParams(t.list, rate),
        })
        ok++
        setStatuses((prev) => ({ ...prev, [t.model_id]: { state: 'done' } }))
      } catch (err) {
        failed++
        const message = err instanceof Error ? err.message : 'Failed to update model'
        setStatuses((prev) => ({ ...prev, [t.model_id]: { state: 'error', message } }))
      }
    }
    setApplying(false)
    if (ok > 0) toast({ variant: 'success', message: `Applied list prices to ${ok} ${ok === 1 ? 'model' : 'models'}` })
    if (failed > 0) toast({ variant: 'error', message: `${failed} ${failed === 1 ? 'model' : 'models'} could not be updated` })
  }

  const columns: Column<PriceSuggestion>[] = [
    {
      key: 'select',
      header: 'Select',
      render: (row) => (
        <input
          type="checkbox"
          aria-label={`Select ${row.model_name}`}
          checked={!row.read_only && selected.has(row.model_id)}
          disabled={row.read_only || applying || statuses[row.model_id]?.state === 'done'}
          onChange={(e) => toggle(row.model_id, e.target.checked)}
          className="h-4 w-4 accent-accent"
        />
      ),
    },
    {
      key: 'model',
      header: 'Model',
      render: (row) => (
        <div className="space-y-1">
          <span className="font-mono text-sm text-text-primary">{row.model_name}</span>
          <div className="flex flex-wrap items-center gap-1">
            <Badge variant="muted">{row.provider}</Badge>
            {row.read_only && <span className="text-xs text-text-tertiary">defined in config file</span>}
          </div>
        </div>
      ),
    },
    {
      key: 'current',
      header: 'Current',
      render: (row) => <span className="text-xs text-text-secondary">{describeCurrent(row.current, currency)}</span>,
    },
    {
      key: 'list',
      header: 'List price',
      render: (row) => (
        <div className="space-y-1">
          <span className="text-xs text-text-secondary">{describeListPrice(row.list)}</span>
          {row.list.canonical_id && <span className="block text-xs text-text-tertiary">{row.list.canonical_id}</span>}
          {row.list.approximate && <Badge variant="warning">approximate</Badge>}
        </div>
      ),
    },
    {
      key: 'status',
      header: 'Result',
      render: (row) => {
        const st = statuses[row.model_id]
        if (!st) return null
        if (st.state === 'pending') return <span className="text-xs text-text-tertiary">Applying...</span>
        if (st.state === 'done') return <span className="text-xs text-success">Applied</span>
        return (
          <span role="alert" className="text-xs text-error">
            {st.message}
          </span>
        )
      },
    },
  ]

  const refreshText = info ? (info.refresh_enabled ? 'on' : 'off') : null

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title="Review list prices"
      closeDisabled={applying}
      closeOnEscape={!applying}
      closeOnBackdrop={!applying}
      footer={
        <div className="flex items-center justify-end gap-2">
          <Button variant="secondary" onClick={onClose} disabled={applying}>
            Close
          </Button>
          <Button onClick={() => void handleApply()} loading={applying} disabled={pendingSelected.length === 0 || rate === null}>
            Apply selected ({pendingSelected.length})
          </Button>
        </div>
      }
    >
      <div className="space-y-3">
        <p className="text-sm text-text-secondary">
          Applying sets the prices like a manual edit. Later catalog changes never change stored prices.
        </p>
        {!usd && (
          <div className="space-y-2 rounded-md border border-warning/20 bg-warning/10 px-3 py-2 text-sm text-warning">
            <p>
              List prices are in USD; your instance uses {code}. Enter an exchange rate to convert them. Only models
              without a price are suggested.
            </p>
            <label className="flex items-center gap-2">
              <span>Exchange rate (1 USD = x {code})</span>
              <input
                type="text"
                inputMode="decimal"
                                aria-label={`Exchange rate (1 USD = x ${code})`}
                value={rateText}
                disabled={applying}
                onChange={(e) => setRateText(e.target.value)}
                className="w-28 rounded border border-border bg-bg-secondary px-2 py-1 text-text-primary"
              />
            </label>
            {rateText.trim() !== '' && rate === null && <p role="alert">{RATE_MESSAGE}</p>}
          </div>
        )}
        <label className="flex items-center gap-2 text-sm text-text-secondary">
          <input
            type="checkbox"
            aria-label="Select all"
            checked={allSelected}
            disabled={selectable.length === 0 || applying}
            onChange={(e) => toggleAll(e.target.checked)}
            className="h-4 w-4 accent-accent"
          />
          Select all
        </label>
        <Table<PriceSuggestion>
          columns={columns}
          data={suggestions}
          keyExtractor={(row) => row.model_id}
          compact
          emptyMessage="No suggestions"
        />
        {(doneCount > 0 || failedCount > 0) && (
          <p className="text-xs text-text-secondary" aria-live="polite">
            {doneCount} applied, {failedCount} failed
          </p>
        )}
        <p className="text-xs text-text-tertiary">
          Prices from models.dev (MIT), snapshot {snapshotDate}
          {refreshText !== null && `; automatic refresh ${refreshText}`}
          {info?.last_refresh_error_code ? `; last refresh failed (${info.last_refresh_error_code})` : ''}
        </p>
      </div>
    </Dialog>
  )
}
