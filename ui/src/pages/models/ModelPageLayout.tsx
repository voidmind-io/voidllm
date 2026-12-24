import { useEffect, useLayoutEffect, useRef, type ReactNode } from 'react'
import { Link, useLocation } from 'react-router-dom'
import { cn } from '../../lib/utils'
import type { SectionId } from './modelForm'

const SECTIONS: { id: SectionId; label: string }[] = [
  { id: 'general', label: 'General' },
  { id: 'upstream', label: 'Upstream and access' },
  { id: 'deployments', label: 'Deployments and routing' },
  { id: 'limits', label: 'Limits and prices' },
  { id: 'privacy', label: 'Privacy' },
  { id: 'health', label: 'Health' },
]

function SectionNav({
  loadBalanced,
  errors,
}: {
  loadBalanced: boolean
  errors: Partial<Record<SectionId, number>>
}) {
  const location = useLocation()
  const current = location.hash.slice(1)
  return (
    <nav
      aria-label="Model sections"
      className="sticky top-14 z-20 -mx-4 overflow-x-auto bg-bg-primary px-4 py-2 sm:-mx-6 sm:px-6 lg:top-6 lg:mx-0 lg:w-52 lg:shrink-0 lg:overflow-visible lg:p-0"
    >
      <ul className="flex gap-1 lg:flex-col">
        {SECTIONS.filter((s) => loadBalanced || s.id !== 'deployments').map((s) => {
          const count = errors[s.id]
          return (
            <li key={s.id}>
              <Link
                to={{ search: location.search, hash: `#${s.id}` }}
                replace
                state={location.state}
                aria-current={current === s.id ? 'location' : undefined}
                className={cn(
                  'flex items-center justify-between gap-2 whitespace-nowrap rounded-md px-3 py-2 text-sm transition-colors',
                  'focus:outline-none focus-visible:ring-2 focus-visible:ring-accent',
                  current === s.id
                    ? 'bg-bg-tertiary text-text-primary'
                    : 'text-text-secondary hover:bg-bg-tertiary hover:text-text-primary',
                )}
              >
                {s.label}
                {count !== undefined && (
                  <span className="rounded-full bg-error/15 px-1.5 text-xs text-error">
                    {count} <span className="sr-only">{count === 1 ? 'error' : 'errors'}</span>
                  </span>
                )}
              </Link>
            </li>
          )
        })}
      </ul>
    </nav>
  )
}

/** Fixed bar at the bottom of the page. Toasts are lifted above it while it is shown. */
export function SaveBar({ children }: { children: ReactNode }) {
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const root = document.documentElement
    const bar = ref.current
    const measure = () => root.style.setProperty('--bottom-bar-height', `${bar?.offsetHeight ?? 0}px`)
    measure()
    // The bar grows when its content wraps. Test environments lack the observer.
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(measure)
    if (bar) observer?.observe(bar)
    return () => {
      observer?.disconnect()
      root.style.removeProperty('--bottom-bar-height')
    }
  }, [])
  return (
    <div
      ref={ref}
      className="fixed inset-x-0 bottom-0 z-30 border-t border-border bg-bg-secondary px-4 py-3 lg:left-[260px] lg:px-8 print:hidden"
    >
      <div className="flex flex-wrap items-center gap-3">{children}</div>
    </div>
  )
}

export interface ModelPageLayoutProps {
  loadBalanced: boolean
  errors: Partial<Record<SectionId, number>>
  /** Raised by every save attempt that failed, to move to the first error. */
  jump: number
  header: ReactNode
  children: ReactNode
  footer?: ReactNode
}

export function ModelPageLayout({ loadBalanced, errors, jump, header, children, footer }: ModelPageLayoutProps) {
  const contentRef = useRef<HTMLDivElement>(null)
  const { hash, key } = useLocation()

  useEffect(() => {
    if (!hash) return
    const section = document.getElementById(hash.slice(1))
    section?.scrollIntoView?.()
    section?.focus({ preventScroll: true })
  }, [hash, key])

  useEffect(() => {
    if (jump === 0) return
    const first = contentRef.current?.querySelector<HTMLElement>('[aria-invalid="true"], [data-invalid]')
    first?.scrollIntoView?.({ block: 'center' })
    first?.focus({ preventScroll: true })
  }, [jump])

  return (
    <div className="pb-24">
      <Link to="/models" className="mb-3 inline-block text-sm text-text-tertiary hover:text-text-primary">
        <span aria-hidden="true">&larr; </span>Models
      </Link>
      {header}
      <div className="flex flex-col gap-4 lg:flex-row lg:items-start lg:gap-6">
        <SectionNav loadBalanced={loadBalanced} errors={errors} />
        <div ref={contentRef} className="min-w-0 max-w-3xl flex-1 space-y-6">
          {children}
        </div>
      </div>
      {footer}
    </div>
  )
}
