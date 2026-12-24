import { useEffect, useState } from 'react'

/** Moves the focus to the secret field, once the render that shows it is done. */
export function useFocusSecret(): () => void {
  const [requested, setRequested] = useState(0)
  useEffect(() => {
    if (requested > 0) document.querySelector<HTMLInputElement>('[data-secret]')?.focus()
  }, [requested])
  return () => setRequested((n) => n + 1)
}
