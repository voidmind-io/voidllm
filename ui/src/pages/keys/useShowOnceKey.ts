import { useEffect, useEffectEvent } from 'react'
import type { CreatedSecret } from '../../hooks/useAPIKeys'
import type { UnsavedChanges } from '../../hooks/useUnsavedChanges'

export const LEAVE_WITHOUT_KEY = {
  title: 'Leave without copying the key?',
  description: 'The key is shown only once. If you leave now you cannot see it again.',
  confirmLabel: 'Leave page',
}

export const KEY_PENDING_MESSAGE = 'The key is still being created. It is shown only once, so stay on this page.'

/**
 * Drops a navigation that was held back while the request ran, so that the key
 * is on screen before anyone is asked whether to leave.
 */
export function useStayForKey(secret: CreatedSecret | null, guard: UnsavedChanges): void {
  const stay = useEffectEvent(() => guard.stay())
  useEffect(() => {
    if (secret) stay()
  }, [secret])
}
