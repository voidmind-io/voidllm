import { useCallback, useEffect, useRef, useState } from 'react'
import type { KeyboardEvent as ReactKeyboardEvent } from 'react'
import { Link, Outlet, useLocation } from 'react-router-dom'
import { cn } from '../../lib/utils'
import { Sidebar } from './Sidebar'
import { ErrorBoundary } from './ErrorBoundary'

const NAVIGATION_ID = 'app-navigation'
/** Matches the `lg` breakpoint, from which the sidebar is always visible. */
const DESKTOP_QUERY = '(min-width: 64rem)'

export function Shell() {
  const location = useLocation()
  const [menuOpen, setMenuOpen] = useState(false)
  const [locationKey, setLocationKey] = useState(location.key)
  const drawerRef = useRef<HTMLDivElement>(null)
  const menuButtonRef = useRef<HTMLButtonElement>(null)
  const closeMenu = useCallback(() => setMenuOpen(false), [])

  // Every navigation closes the drawer, also one to the current page.
  if (location.key !== locationKey) {
    setLocationKey(location.key)
    setMenuOpen(false)
  }

  useEffect(() => {
    if (!menuOpen) return
    const menuButton = menuButtonRef.current
    const overflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    drawerRef.current?.querySelector('button')?.focus()

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return
      e.preventDefault()
      closeMenu()
    }
    const desktop = window.matchMedia(DESKTOP_QUERY)
    const onWidthChange = () => {
      if (desktop.matches) closeMenu()
    }
    document.addEventListener('keydown', onKeyDown)
    desktop.addEventListener('change', onWidthChange)
    return () => {
      document.removeEventListener('keydown', onKeyDown)
      desktop.removeEventListener('change', onWidthChange)
      document.body.style.overflow = overflow
      menuButton?.focus()
    }
  }, [menuOpen, closeMenu])

  const keepFocusInDrawer = (e: ReactKeyboardEvent) => {
    if (!menuOpen || e.key !== 'Tab') return
    const focusable = drawerRef.current?.querySelectorAll<HTMLElement>('a[href], button')
    if (!focusable?.length) return
    const first = focusable[0]
    const last = focusable[focusable.length - 1]
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault()
      last.focus()
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault()
      first.focus()
    }
  }

  return (
    <div className="min-h-screen bg-bg-primary print:min-h-0">
      <a
        href="#main-content"
        inert={menuOpen}
        className="sr-only focus:not-sr-only focus:absolute focus:z-50 focus:p-3 focus:bg-accent focus:text-white focus:rounded-md focus:m-2 print:hidden"
      >
        Skip to content
      </a>
      <header
        inert={menuOpen}
        className="sticky top-0 z-40 flex h-14 items-center justify-between border-b border-white/5 bg-bg-secondary px-4 lg:hidden print:hidden"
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
        onKeyDown={keepFocusInDrawer}
        className={cn('print:hidden', menuOpen ? 'max-lg:fixed max-lg:inset-0 max-lg:z-50' : 'max-lg:hidden')}
      >
        {menuOpen && (
          <div
            aria-hidden="true"
            data-testid="drawer-backdrop"
            className="absolute inset-0 touch-none bg-black/60 lg:hidden"
            onClick={closeMenu}
          />
        )}
        <Sidebar onClose={closeMenu} />
      </div>
      <main
        id="main-content"
        inert={menuOpen}
        className="p-4 sm:p-6 lg:ml-[260px] lg:max-w-[calc(100%-260px)] lg:p-8 print:m-0 print:max-w-none print:p-0"
      >
        <ErrorBoundary key={location.pathname}>
          <Outlet />
        </ErrorBoundary>
      </main>
    </div>
  )
}
