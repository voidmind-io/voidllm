import { Button } from '../../components/ui/Button'
import { PatternBadge } from '../../components/ui/PatternBadge'
import type { useAvailableModels } from '../../hooks/useAvailableModels'
import { isPatternName } from '../../lib/modelPattern'

export interface ModelChecklistProps {
  available: ReturnType<typeof useAvailableModels>
  selected: string[]
  /** Stored entries, listed even when they are not among the caller's models. */
  stored?: string[]
  onChange: (models: string[]) => void
  disabled: boolean
}

export function ModelChecklist({ available, selected, stored = [], onChange, disabled }: ModelChecklistProps) {
  const { data, isError, refetch } = available
  if (!data && isError) {
    return (
      <div role="alert" className="flex flex-wrap items-center gap-3 text-xs text-error">
        Failed to load the models.
        <Button variant="secondary" size="sm" onClick={() => void refetch()}>
          Retry
        </Button>
      </div>
    )
  }
  if (!data) {
    return (
      <div aria-label="Loading models" className="space-y-2">
        {Array.from({ length: 3 }, (_, i) => (
          <div key={i} className="h-6 animate-pulse rounded bg-bg-tertiary" />
        ))}
      </div>
    )
  }

  const known = data.models ?? []
  const names = new Set(known.map((m) => m.name))
  const rows = [
    ...known,
    ...[...new Set([...stored, ...selected])].filter((n) => !names.has(n)).map((name) => ({ name, pattern: false })),
  ]
  if (rows.length === 0) return <p className="text-xs text-text-tertiary">No models available.</p>

  return (
    <div className="max-h-64 overflow-y-auto rounded-lg border border-border p-1.5">
      {rows.map((m) => (
        <label key={m.name} className="flex cursor-pointer items-center gap-3 rounded px-2 py-1.5 hover:bg-bg-tertiary">
          <input
            type="checkbox"
            checked={selected.includes(m.name)}
            onChange={(e) =>
              onChange(e.target.checked ? [...selected, m.name] : selected.filter((n) => n !== m.name))
            }
            className="accent-accent h-4 w-4 shrink-0 cursor-pointer"
            disabled={disabled}
          />
          <span className="min-w-0 break-all font-mono text-sm text-text-primary">{m.name}</span>
          {(m.pattern || isPatternName(m.name)) && <PatternBadge withAccessHint />}
          {!names.has(m.name) && <span className="text-xs text-text-tertiary">not in your model list</span>}
        </label>
      ))}
    </div>
  )
}
