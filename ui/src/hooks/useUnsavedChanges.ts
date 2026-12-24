import { useCallback, useEffect } from 'react'
import { useBlocker } from 'react-router-dom'
import type { BlockerFunction } from 'react-router-dom'
import { isSessionCurrent, isSessionExpired, sessionToken } from '../lib/session'

/** False after logout, expiry or a session change. Leaving is never held up then. */
function hasLiveSession(): boolean {
  return sessionToken() !== '' && isSessionCurrent() && !isSessionExpired()
}

/**
 * Holds back leaving the current page while dirty: in-app navigation to another
 * path waits for a confirmation, reload and tab close show the browser prompt.
 * Query and hash changes on the same path are not held back. Needs a data
 * router, and only one instance may be mounted at a time.
 */
export function useUnsavedChanges(dirty: boolean) {
  const shouldBlock = useCallback<BlockerFunction>(
    ({ currentLocation, nextLocation }) =>
      dirty && currentLocation.pathname !== nextLocation.pathname && hasLiveSession(),
    [dirty],
  )
  const blocker = useBlocker(shouldBlock)

  // Saved while the question was open: nothing is left to lose.
  useEffect(() => {
    if (blocker.state === 'blocked' && !dirty) blocker.proceed()
  }, [blocker, dirty])

  useEffect(() => {
    if (!dirty) return
    const warn = (event: BeforeUnloadEvent) => {
      if (hasLiveSession()) event.preventDefault()
    }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [dirty])

  return {
    blocked: blocker.state === 'blocked',
    stay: () => blocker.reset?.(),
    leave: () => blocker.proceed?.(),
  }
}
