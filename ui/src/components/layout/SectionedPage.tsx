import { useEffect, useLayoutEffect, useRef, type ReactNode } from 'react'
import { Link, useLocation } from 'react-router-dom'
import { cn } from '../../lib/utils'
import { Card, Section } from '../ui/Card'

export interface PageSection {
  id: string
  label: string
}

function SectionNav({
  label,
  sections,
  errors,
}: {
  label: string
  sections: PageSection[]
  errors: Partial<Record<string, number>>
}) {
  const location = useLocation()
  const current = location.hash.slice(1)
  return (
    <nav
      aria-label={label}
      className="sticky top-14 z-20 -mx-4 overflow-x-auto bg-bg-primary px-4 py-2 sm:-mx-6 sm:px-6 lg:top-6 lg:mx-0 lg:w-52 lg:shrink-0 lg:overflow-visible lg:p-0"
    >
      <ul className="flex gap-1 lg:flex-col">
        {sections.map((s) => {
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

/**
 * A page section that the section navigation and a hash in the URL can reach.
 * Without a title the content brings its own heading.
 */
export function Anchor({ id, title, children }: { id: string; title?: string; children: ReactNode }) {
  return (
    <div id={id} tabIndex={-1} className="scroll-mt-32 lg:scroll-mt-6 focus:outline-none">
      {title === undefined ? <Card>{children}</Card> : <Section title={title}>{children}</Section>}
    </div>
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

export interface SectionedPageProps {
  back: { to: string; label: string }
  /** Accessible name of the section navigation. */
  navLabel: string
  sections: PageSection[]
  /** Number of errors per section id. */
  errors: Partial<Record<string, number>>
  /** Raised by every save attempt that failed, to move to the first error. */
  jump: number
  header: ReactNode
  children: ReactNode
  footer?: ReactNode
}

/** Frame of a detail page: back link, header, section navigation and content. */
export function SectionedPage({ back, navLabel, sections, errors, jump, header, children, footer }: SectionedPageProps) {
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
      <Link to={back.to} className="mb-3 inline-block text-sm text-text-tertiary hover:text-text-primary">
        <span aria-hidden="true">&larr; </span>
        {back.label}
      </Link>
      {header}
      <div className="flex flex-col gap-4 lg:flex-row lg:items-start lg:gap-6">
        <SectionNav label={navLabel} sections={sections} errors={errors} />
        <div ref={contentRef} className="min-w-0 max-w-3xl flex-1 space-y-6">
          {children}
        </div>
      </div>
      {footer}
    </div>
  )
}
