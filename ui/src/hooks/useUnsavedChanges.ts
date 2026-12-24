import { useCallback, useEffect, useRef } from 'react'
import { useBlocker, useLocation } from 'react-router-dom'
import type { BlockerFunction, Location } from 'react-router-dom'
import { LOCAL_STORAGE_KEY } from '../lib/constants'
import { announceNavigationBlocked } from '../lib/navigationBlocked'
import { loginUrlWithNext } from '../lib/nextPath'
import { isSessionCurrent, isSessionExpired, sessionToken } from '../lib/session'

/** False after logout, expiry or a session change. Leaving is never held up then. */
function hasLiveSession(): boolean {
  return sessionToken() !== '' && isSessionCurrent() && !isSessionExpired()
}

/**
 * A blocked Back is undone by the router only after a moment. When the session
 * ends in between, the redirect to the login page is overtaken and the address
 * would be the form's again, so it is corrected once the undo arrives.
 */
function correctAddressAfterUndo(): void {
  if (localStorage.getItem(LOCAL_STORAGE_KEY) && !isSessionExpired()) return
  window.history.replaceState(window.history.state, '', loginUrlWithNext())
}

const byPath = (location: Location) => location.pathname

/** The state of an unsaved-changes guard, for UnsavedChangesGuard and the form. */
export interface UnsavedChanges {
  /** A navigation is waiting for an answer or for the running save. */
  blocked: boolean
  saving: boolean
  stay: () => void
  leave: () => void
  /**
   * To call when the save has succeeded. A waiting navigation goes on, and one
   * started right afterwards, such as to the created object, is not asked about.
   */
  saved: () => void
}

/**
 * Holds back leaving the current page while dirty or saving: in-app navigation
 * to another path waits for a confirmation, reload and tab close show the
 * browser prompt. Query and hash changes on the same path are not held back
 * unless the question is already open, which only the user or a successful
 * save closes. Needs a data router, and only one instance may be mounted at a
 * time.
 *
 * pageOf says which form an address shows, for a form that also depends on the
 * query. It must be stable.
 */
export function useUnsavedChanges(
  dirty: boolean,
  saving: boolean,
  pageOf: (location: Location) => string = byPath,
): UnsavedChanges {
  const holds = dirty || saving
  const page = pageOf(useLocation())
  const asking = useRef(false)
  const passing = useRef(false)
  /** Goes on to the latest requested other page. */
  const goOn = useRef<() => void>(undefined)
  /** Saved before the blocked navigation was recorded: go on once it is. */
  const goWhenRecorded = useRef(false)

  const shouldBlock = useCallback<BlockerFunction>(
    ({ currentLocation, nextLocation, historyAction }) => {
      if (!hasLiveSession()) return false
      // A pass covers one navigation.
      if (passing.current) {
        passing.current = false
        return false
      }
      // While the question is open every navigation is blocked, because one
      // that went through would close it.
      if (!asking.current && !(holds && pageOf(currentLocation) !== pageOf(nextLocation))) return false
      // The router cannot undo a POP to a history entry it did not create,
      // one without an index, so no question stays open and no undo follows.
      if (historyAction !== 'POP') {
        asking.current = true
      } else if (window.history.state?.idx != null) {
        asking.current = true
        window.addEventListener('popstate', correctAddressAfterUndo, { once: true })
      }
      announceNavigationBlocked()
      return true
    },
    [holds, pageOf],
  )
  const blocker = useBlocker(shouldBlock)

  const leave = useCallback(() => {
    const proceed = goOn.current
    goOn.current = undefined
    proceed?.()
  }, [])

  useEffect(() => {
    if (blocker.state === 'blocked') {
      if (pageOf(blocker.location) !== page) goOn.current = blocker.proceed
      if (goWhenRecorded.current) {
        goWhenRecorded.current = false
        leave()
      }
    }
    // The router cannot hold back a history entry it did not create, such as
    // a hash typed into the address bar. That closes the question.
    if (blocker.state === 'unblocked') {
      asking.current = false
      goOn.current = undefined
      window.removeEventListener('popstate', correctAddressAfterUndo)
    }
  }, [blocker, page, pageOf, leave])

  // Once the session has ended the undo is still to come, and the listener
  // removes itself with it.
  useEffect(
    () => () => {
      if (hasLiveSession()) window.removeEventListener('popstate', correctAddressAfterUndo)
    },
    [],
  )

  useEffect(() => {
    passing.current = false
  }, [dirty, saving])

  useEffect(() => {
    if (!holds) return
    const warn = (event: BeforeUnloadEvent) => {
      if (hasLiveSession()) event.preventDefault()
    }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [holds])

  // A save can end after the form is gone. It must not move the user then.
  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  const saved = useCallback(() => {
    if (!mounted.current) return
    if (goOn.current) leave()
    else if (asking.current) goWhenRecorded.current = true
    else passing.current = true
  }, [leave])

  return {
    blocked: blocker.state === 'blocked',
    saving,
    stay: () => {
      // At once, as a save may finish before the closed question is rendered.
      asking.current = false
      goOn.current = undefined
      blocker.reset?.()
    },
    leave,
    saved,
  }
}
