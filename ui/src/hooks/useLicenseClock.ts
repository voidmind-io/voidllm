import { useEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'

const MS_MINUTE = 60 * 1000

/**
 * Returns the current time, refreshed at every minute boundary and at the exact
 * moment expiresAt passes. When the expiry passes, the license query is
 * invalidated so the server state replaces the cached one. Timers are cleared on
 * unmount and whenever expiresAt changes.
 */
export function useLicenseClock(expiresAt: string | undefined): Date {
  const queryClient = useQueryClient()
  const [now, setNow] = useState(() => new Date())

  useEffect(() => {
    const expiry = expiresAt != null ? new Date(expiresAt).getTime() : null
    let timer: ReturnType<typeof setTimeout> | undefined

    const nextDelay = () => {
      const current = Date.now()
      const toMinute = MS_MINUTE - (current % MS_MINUTE)
      return expiry != null ? Math.min(toMinute, Math.max(expiry - current, 0)) : toMinute
    }

    const schedule = (delay: number) => {
      timer = setTimeout(() => {
        const tick = new Date()
        setNow(tick)
        if (expiry != null && tick.getTime() >= expiry) {
          void queryClient.invalidateQueries({ queryKey: ['license'] })
          return
        }
        schedule(nextDelay())
      }, delay)
    }

    schedule(0)
    return () => {
      if (timer !== undefined) clearTimeout(timer)
    }
  }, [expiresAt, queryClient])

  return now
}
