import { useEffect, useState } from 'react'

const MS_MINUTE = 60 * 1000

/**
 * Returns the current time, refreshed at every minute boundary and at the exact
 * moment expiresAt passes. It only drives the wording; whether the license has
 * ended is for the server to say (see useLicense).
 */
export function useLicenseClock(expiresAt: string | undefined): Date {
  const [now, setNow] = useState(() => new Date())

  useEffect(() => {
    const expiry = expiresAt != null ? new Date(expiresAt).getTime() : null
    let timer: ReturnType<typeof setTimeout>

    const schedule = (delay: number) => {
      timer = setTimeout(() => {
        setNow(new Date())
        const current = Date.now()
        const toMinute = MS_MINUTE - (current % MS_MINUTE)
        schedule(expiry != null && expiry > current ? Math.min(toMinute, expiry - current) : toMinute)
      }, delay)
    }

    schedule(0)
    return () => clearTimeout(timer)
  }, [expiresAt])

  return now
}
