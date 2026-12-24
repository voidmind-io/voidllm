import { useEffect, useState } from 'react'
import { licenseRemainingMs } from './useLicense'
import type { LicenseInfo } from './useLicense'

const MS_MINUTE = 60 * 1000

/**
 * Milliseconds left on the license by the server's reckoning, refreshed every
 * time the remaining minutes change and when the time is up. Null without an
 * expiry. It only drives the wording; whether the license has ended is for the
 * server to say (see useLicense).
 */
export function useLicenseClock(license: LicenseInfo | undefined): number | null {
  const [at, setAt] = useState(() => performance.now())

  useEffect(() => {
    let timer: ReturnType<typeof setTimeout>

    const schedule = (delay: number) => {
      timer = setTimeout(() => {
        const current = performance.now()
        setAt(current)
        const left = licenseRemainingMs(license, current)
        if (left !== null && left > 0) schedule(left % MS_MINUTE || MS_MINUTE)
      }, delay)
    }

    schedule(0)
    return () => clearTimeout(timer)
  }, [license])

  return licenseRemainingMs(license, at)
}
