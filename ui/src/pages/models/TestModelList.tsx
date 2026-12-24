import { useState } from 'react'

export function TestModelList({
  models,
  total,
  truncated,
  onPick,
  disabled,
}: {
  models: string[]
  total?: number
  truncated?: boolean
  onPick: (id: string) => void
  /** Picking changes the form, so it is locked with it. */
  disabled?: boolean
}) {
  const [open, setOpen] = useState(false)
  if (models.length === 0) return null
  const count = total ?? models.length
  return (
    <div className="space-y-2">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
        className="text-xs text-accent hover:underline focus:outline-none focus-visible:ring-2 focus-visible:ring-accent"
      >
        {open ? 'Hide' : 'Show'} {models.length} model {models.length === 1 ? 'id' : 'ids'}
      </button>
      <p className="text-xs text-text-tertiary">
        {truncated && count <= models.length
          ? `At least ${count} ${count === 1 ? 'model' : 'models'} available`
          : `${count} ${count === 1 ? 'model' : 'models'} available${truncated ? `, showing first ${models.length}` : ''}`}
      </p>
      {open && (
        <ul
          aria-label="Models returned by the endpoint"
          className="max-h-48 overflow-y-auto rounded-md border border-border bg-bg-secondary"
        >
          {models.map((id) => (
            <li key={id}>
              <button
                type="button"
                onClick={() => onPick(id)}
                disabled={disabled}
                className="disabled:opacity-50 w-full px-3 py-1 text-left font-mono text-xs text-text-secondary hover:bg-bg-tertiary hover:text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              >
                {id}
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
