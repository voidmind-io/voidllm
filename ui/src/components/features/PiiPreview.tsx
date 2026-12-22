import { useCallback, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import type React from 'react'
import { cn } from '../../lib/utils'
import { piiTypeInfo, segmentPseudonymized } from '../../lib/piiPreview'
import type { PiiReplacement } from '../../lib/piiPreview'
import { computeTooltipPlacement } from '../../lib/tooltipPosition'
import type { Box } from '../../lib/tooltipPosition'

export interface PiiPreviewProps {
  /** Pseudonymized text exactly as the provider receives it. */
  text: string
  replacements: PiiReplacement[]
  truncated?: boolean
  /** Coverage warning; rendered prominently when set. */
  warning?: string
}

type View = 'you' | 'provider'

const VIEWS: { key: View; label: string }[] = [
  { key: 'you', label: 'You' },
  { key: 'provider', label: 'Provider sees' },
]

function Highlight({ original, pseudonym, type }: { original: string; pseudonym: string; type: string }) {
  const tipId = useId()
  const info = piiTypeInfo(type)
  const anchorRef = useRef<HTMLSpanElement>(null)
  const tipRef = useRef<HTMLSpanElement>(null)
  const [open, setOpen] = useState(false)
  const [pos, setPos] = useState<{ left: number; top: number } | null>(null)

  const reposition = useCallback(() => {
    const anchor = anchorRef.current
    const tip = tipRef.current
    if (!anchor || !tip) return
    const container = anchor.closest('[data-chat-scroll]')
    const bounds: Box = container
      ? container.getBoundingClientRect()
      : { left: 0, top: 0, right: window.innerWidth, bottom: window.innerHeight }
    const { left, top } = computeTooltipPlacement(
      anchor.getBoundingClientRect(),
      { width: tip.offsetWidth, height: tip.offsetHeight },
      bounds,
    )
    setPos({ left, top })
  }, [])

  useLayoutEffect(() => {
    if (!open) return
    reposition()
    window.addEventListener('resize', reposition)
    window.addEventListener('scroll', reposition, true)
    return () => {
      window.removeEventListener('resize', reposition)
      window.removeEventListener('scroll', reposition, true)
    }
  }, [open, reposition])

  return (
    <span className="inline max-w-full">
      <span
        ref={anchorRef}
        tabIndex={0}
        aria-describedby={tipId}
        data-testid="pii-highlight"
        onMouseEnter={() => setOpen(true)}
        onMouseLeave={() => setOpen(false)}
        onFocus={() => setOpen(true)}
        onBlur={() => setOpen(false)}
        className={cn(
          'rounded border px-1 cursor-help [overflow-wrap:anywhere] focus:outline-none focus-visible:ring-2 focus-visible:ring-accent',
          info.className,
        )}
      >
        {original}
        <span className="ml-1 align-middle text-[10px] font-semibold uppercase tracking-wide opacity-80">
          {info.label}
        </span>
      </span>
      {createPortal(
        <span
          ref={tipRef}
          id={tipId}
          role="tooltip"
          style={{ position: 'fixed', left: pos?.left ?? 0, top: pos?.top ?? 0 }}
          className={cn(
            'pointer-events-none z-50 block w-max max-w-xs rounded-md border border-border bg-bg-tertiary px-3 py-2 text-xs text-text-primary shadow-lg',
            open && pos ? 'visible' : 'invisible',
          )}
        >
          <span className="block [overflow-wrap:anywhere]">{original} &rarr; {pseudonym}</span>
          <span className="block text-text-tertiary">Type: {info.words}</span>
        </span>,
        document.body,
      )}
    </span>
  )
}

export function PiiPreview({ text, replacements, truncated, warning }: PiiPreviewProps) {
  const [view, setView] = useState<View>('you')
  const baseId = useId()
  const tabId = (v: View) => `${baseId}-tab-${v}`
  const panelId = `${baseId}-panel`
  const segments = useMemo(() => segmentPseudonymized(text, replacements), [text, replacements])
  const hasPii = segments.some((s) => s.kind === 'pii')

  function onTabKey(e: React.KeyboardEvent<HTMLDivElement>) {
    if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft' && e.key !== 'Home' && e.key !== 'End') return
    e.preventDefault()
    const idx = VIEWS.findIndex((v) => v.key === view)
    const next =
      e.key === 'Home' ? 0 : e.key === 'End' ? VIEWS.length - 1 : (idx + (e.key === 'ArrowRight' ? 1 : -1) + VIEWS.length) % VIEWS.length
    setView(VIEWS[next].key)
    document.getElementById(tabId(VIEWS[next].key))?.focus()
  }

  const tabClass = (active: boolean) =>
    cn(
      'rounded-md px-2 py-0.5 text-xs transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-accent',
      active ? 'bg-bg-tertiary text-text-primary' : 'text-text-tertiary hover:text-text-secondary',
    )

  return (
    <div className="mt-2 min-w-0 max-w-[80%] [overflow-wrap:anywhere] rounded-lg border border-border bg-bg-secondary px-3 py-2 text-xs" data-testid="pii-preview">
      {warning !== undefined && (
        <p className="mb-2 rounded-md border border-warning/40 bg-warning/10 px-2 py-1 text-warning" role="status">
          {warning}
        </p>
      )}
      <div className="mb-2 flex items-center gap-1" role="tablist" aria-label="Preview view" onKeyDown={onTabKey}>
        {VIEWS.map((v) => (
          <button
            key={v.key}
            id={tabId(v.key)}
            type="button"
            role="tab"
            aria-selected={view === v.key}
            aria-controls={panelId}
            tabIndex={view === v.key ? 0 : -1}
            onClick={() => setView(v.key)}
            className={tabClass(view === v.key)}
          >
            {v.label}
          </button>
        ))}
      </div>

      <p
        id={panelId}
        role="tabpanel"
        aria-labelledby={tabId(view)}
        className="whitespace-pre-wrap [overflow-wrap:anywhere] text-sm leading-relaxed text-text-primary"
      >
        {segments.map((seg, i) => {
          if (seg.kind === 'text') return <span key={i}>{seg.text}</span>
          if (view === 'you') {
            return <Highlight key={i} original={seg.original} pseudonym={seg.pseudonym} type={seg.type} />
          }
          return (
            <span
              key={i}
              data-testid="pii-chip"
              className="rounded border border-accent/40 bg-accent/15 px-1 font-mono text-xs text-accent [overflow-wrap:anywhere]"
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
