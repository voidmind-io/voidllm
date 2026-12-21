import { useId, useMemo, useState } from 'react'
import { cn } from '../../lib/utils'
import { piiTypeInfo, segmentPseudonymized } from '../../lib/piiPreview'
import type { PiiReplacement } from '../../lib/piiPreview'

export interface PiiPreviewProps {
  /** Pseudonymized text exactly as the provider receives it. */
  text: string
  replacements: PiiReplacement[]
  truncated?: boolean
}

type View = 'you' | 'provider'

function Highlight({ original, pseudonym, type }: { original: string; pseudonym: string; type: string }) {
  const tipId = useId()
  const info = piiTypeInfo(type)
  return (
    <span className="relative inline-block group">
      <span
        tabIndex={0}
        aria-describedby={tipId}
        data-testid="pii-highlight"
        className={cn(
          'rounded border px-1 cursor-help focus:outline-none focus-visible:ring-2 focus-visible:ring-accent',
          info.className,
        )}
      >
        {original}
        <span className="ml-1 align-middle text-[10px] font-semibold uppercase tracking-wide opacity-80">
          {info.label}
        </span>
      </span>
      <span
        id={tipId}
        role="tooltip"
        className="pointer-events-none invisible absolute left-0 top-full z-20 mt-1 w-max max-w-xs rounded-md border border-border bg-bg-tertiary px-3 py-2 text-xs text-text-primary shadow-lg group-hover:visible group-focus-within:visible"
      >
        <span className="block break-all">{original} &rarr; {pseudonym}</span>
        <span className="block text-text-tertiary">Type: {info.words}</span>
      </span>
    </span>
  )
}

export function PiiPreview({ text, replacements, truncated }: PiiPreviewProps) {
  const [view, setView] = useState<View>('you')
  const segments = useMemo(() => segmentPseudonymized(text, replacements), [text, replacements])
  const hasPii = segments.some((s) => s.kind === 'pii')

  const tabClass = (active: boolean) =>
    cn(
      'rounded-md px-2 py-0.5 text-xs transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-accent',
      active ? 'bg-bg-tertiary text-text-primary' : 'text-text-tertiary hover:text-text-secondary',
    )

  return (
    <div className="mt-2 max-w-[80%] rounded-lg border border-border bg-bg-secondary px-3 py-2 text-xs" data-testid="pii-preview">
      <div className="mb-2 flex items-center gap-1" role="group" aria-label="Preview view">
        <button type="button" aria-pressed={view === 'you'} onClick={() => setView('you')} className={tabClass(view === 'you')}>
          You
        </button>
        <button type="button" aria-pressed={view === 'provider'} onClick={() => setView('provider')} className={tabClass(view === 'provider')}>
          Provider sees
        </button>
      </div>

      <p className="whitespace-pre-wrap break-words text-sm leading-relaxed text-text-primary">
        {segments.map((seg, i) => {
          if (seg.kind === 'text') return <span key={i}>{seg.text}</span>
          if (view === 'you') {
            return <Highlight key={i} original={seg.original} pseudonym={seg.pseudonym} type={seg.type} />
          }
          return (
            <span
              key={i}
              data-testid="pii-chip"
              className="rounded border border-accent/40 bg-accent/15 px-1 font-mono text-xs text-accent"
            >
              {seg.pseudonym}
            </span>
          )
        })}
      </p>

      {!hasPii && <p className="mt-2 text-text-tertiary">No sensitive values detected.</p>}
      {truncated && <p className="mt-2 text-warning">Too many replacements to show all</p>}
    </div>
  )
}
