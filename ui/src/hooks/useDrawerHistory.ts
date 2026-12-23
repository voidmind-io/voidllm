import { useCallback, useEffect, useRef, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'

/** The drawer a history entry belongs to, if it is a drawer's entry at all. */
export function drawerEntry(state: unknown): string | undefined {
  if (typeof state !== 'object' || state === null || !('navigationDrawer' in state)) return undefined
  return typeof state.navigationDrawer === 'string' ? state.navigationDrawer : undefined
}

/**
 * Keeps the navigation drawer in the browser history, so that "back" closes it
 * and stays on the page. The drawer is open while its own entry is the current
 * one. Closing it in any other way leaves that entry again.
 */
export function useDrawerHistory() {
  const location = useLocation()
  const navigate = useNavigate()
  const entry = drawerEntry(location.state)
  const [drawerId, setDrawerId] = useState<string | null>(null)
  const [wasOpen, setWasOpen] = useState(false)
  const menuOpen = drawerId !== null && entry === drawerId

  if (menuOpen !== wasOpen) {
    setWasOpen(menuOpen)
    if (!menuOpen) setDrawerId(null)
  }

  // A drawer's entry reached without its drawer, by "forward", a reload or a
  // new session, is left at once. Once per entry: effects may run twice.
  const leftRef = useRef<string | null>(null)
  useEffect(() => {
    if (entry === undefined) leftRef.current = null
    else if (drawerId === null && leftRef.current !== location.key) {
      leftRef.current = location.key
      void navigate(-1)
    }
  }, [entry, drawerId, location.key, navigate])

  const openMenu = () => {
    if (drawerId !== null) return
    const id = crypto.randomUUID()
    setDrawerId(id)
    const { pathname, search, hash, state } = location
    void navigate({ pathname, search, hash }, { state: { ...(state as object | null), navigationDrawer: id } })
  }

  // "Back" takes a moment, and a second one would leave the page.
  const closingRef = useRef(false)
  useEffect(() => {
    if (!menuOpen) closingRef.current = false
  }, [menuOpen])

  const closeMenu = useCallback(() => {
    if (closingRef.current) return
    closingRef.current = true
    void navigate(-1)
  }, [navigate])

  return { menuOpen, openMenu, closeMenu }
}
