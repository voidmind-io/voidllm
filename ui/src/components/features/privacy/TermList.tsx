// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import type { ReactNode } from 'react'
import { Badge } from '../../ui/Badge'

export interface TermListItem {
  key: string
  term: string
  type?: string
  removable: boolean
}

export interface TermListProps {
  label: string
  items: TermListItem[]
  onRemove?: (index: number) => void
  empty: ReactNode
}

/** Scrollable list of policy terms with optional removal. */
export function TermList({ label, items, onRemove, empty }: TermListProps) {
  if (items.length === 0) return <p className="text-sm text-text-tertiary">{empty}</p>
  return (
    <ul aria-label={label} className="max-h-64 overflow-y-auto rounded-md border border-border">
      {items.map((item, index) => (
        <li
          key={item.key}
          className="flex items-center justify-between gap-3 border-b border-border px-3 py-2 last:border-b-0"
        >
          <span className="min-w-0 break-all text-sm text-text-primary">{item.term}</span>
          <span className="flex shrink-0 items-center gap-3">
            {item.type !== undefined && <Badge variant="muted">{item.type}</Badge>}
            {onRemove !== undefined && item.removable && (
              <button
                type="button"
                onClick={() => onRemove(index)}
                aria-label={`Remove ${item.term}`}
                className="rounded text-sm text-text-tertiary hover:text-error focus:outline-none focus:ring-2 focus:ring-accent"
              >
                Remove
              </button>
            )}
          </span>
        </li>
      ))}
    </ul>
  )
}
