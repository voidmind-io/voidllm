import { useCallback, useEffect, useRef, useState } from 'react'
import { createPath, Link, Outlet, useLocation } from 'react-router-dom'
import { useOverlay } from '../../hooks/useOverlay'
import { cn } from '../../lib/utils'
import { onNavigationBlocked } from '../../lib/navigationBlocked'
import { Sidebar } from './Sidebar'
import { ErrorBoundary } from './ErrorBoundary'

const NAVIGATION_ID = 'app-navigation'
/** Matches the `lg` breakpoint, from which the sidebar is always visible. */
const DESKTOP_QUERY = '(min-width: 64rem)'

export function Shell() {
  const location = useLocation()
  const drawerRef = useRef<HTMLDivElement>(null)
  const menuButtonRef = useRef<HTMLButtonElement>(null)
  const mainRef = useRef<HTMLElement>(null)
  const [menuOpen, setMenuOpen] = useState(false)
  const route = location.key + createPath(location)
  const [shownRoute, setShownRoute] = useState(route)
  const closeMenu = useCallback(() => setMenuOpen(false), [])

  // Every navigation closes the drawer: a link, also to the current page, and
  // the browser's back and forward.
  if (route !== shownRoute) {
    setShownRoute(route)
    setMenuOpen(false)
  }

  // A held back navigation asks a question, which the drawer must not cover.
  useEffect(() => onNavigationBlocked(closeMenu), [closeMenu])

  useOverlay(menuOpen, { onEscape: closeMenu, containerRef: drawerRef, locksScroll: true })

  useEffect(() => {
    if (!menuOpen) return
    const drawer = drawerRef.current
    const menuButton = menuButtonRef.current
    const main = mainRef.current
    const desktop = window.matchMedia(DESKTOP_QUERY)
    const onWidthChange = () => {
      if (desktop.matches) closeMenu()
    }
    drawer?.querySelector('button')?.focus()
    desktop.addEventListener('change', onWidthChange)
    // The window may have grown before there was a listener.
    onWidthChange()
    return () => {
      desktop.removeEventListener('change', onWidthChange)
      // Focus elsewhere, such as in a dialog on top, stays where it is.
      const focused = document.activeElement
      if (focused !== document.body && !drawer?.contains(focused)) return
      // The menu button is gone at desktop width.
      const target = desktop.matches ? main : menuButton
      target?.focus()
    }
  }, [menuOpen, closeMenu])

  return (
    <div className="min-h-screen bg-bg-primary print:min-h-0">
      <a
        href="#main-content"
        onClick={(event) => {
          if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
          // Following the fragment would add a history entry the router does
          // not know, and Back from a later page would then pass its blockers.
          event.preventDefault()
          mainRef.current?.scrollIntoView?.()
          mainRef.current?.focus({ preventScroll: true })
        }}
        inert={menuOpen}
        /* focus:text-white sits on the accent focus fill: allow-listed brand contrast */
        className="sr-only focus:not-sr-only focus:absolute focus:z-50 focus:p-3 focus:bg-accent focus:text-white focus:rounded-md focus:m-2 print:hidden"
      >
        Skip to content
      </a>
      <header
        inert={menuOpen}
        className="sticky top-0 z-40 flex h-14 items-center justify-between border-b border-border bg-bg-secondary px-4 lg:hidden print:hidden"
      >
        <Link to="/" className="flex min-h-11 items-center gap-2 no-underline">
          <img src="/logo.svg" alt="" className="h-7 w-7" />
          <span className="gradient-text text-xl font-bold">VoidLLM</span>
        </Link>
        <button
          ref={menuButtonRef}
          type="button"
          onClick={() => setMenuOpen(true)}
          aria-expanded={menuOpen}
          aria-controls={NAVIGATION_ID}
          aria-label="Open menu"
          className="-mr-2 flex h-11 w-11 items-center justify-center rounded-md text-text-secondary hover:bg-bg-tertiary hover:text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent"
        >
          <svg
            aria-hidden="true"
            className="h-6 w-6"
            fill="none"
            viewBox="0 0 24 24"
            stroke="currentColor"
            strokeWidth={1.75}
            strokeLinecap="round"
          >
            <path d="M4 6h16M4 12h16M4 18h16" />
          </svg>
        </button>
      </header>
      <div
        id={NAVIGATION_ID}
        ref={drawerRef}
        role={menuOpen ? 'dialog' : undefined}
        aria-modal={menuOpen ? true : undefined}
        aria-label={menuOpen ? 'Menu' : undefined}
        className={cn('print:hidden', menuOpen ? 'max-lg:fixed max-lg:inset-0 max-lg:z-50' : 'max-lg:hidden')}
      >
        {menuOpen && (
          <div
            aria-hidden="true"
            data-testid="drawer-backdrop"
            /* bg-black/60 is the modal drawer backdrop: allow-listed in both themes */
            className="absolute inset-0 touch-none bg-black/60 lg:hidden"
            onClick={closeMenu}
          />
        )}
        <Sidebar onClose={closeMenu} />
      </div>
      <main
        ref={mainRef}
        id="main-content"
        tabIndex={-1}
        inert={menuOpen}
        className="focus:outline-none max-lg:scroll-mt-14 p-4 sm:p-6 lg:ml-[260px] lg:max-w-[calc(100%-260px)] lg:p-8 print:m-0 print:max-w-none print:p-0"
      >
        <ErrorBoundary key={location.pathname}>
          <Outlet />
        </ErrorBoundary>
      </main>
    </div>
  )
}
