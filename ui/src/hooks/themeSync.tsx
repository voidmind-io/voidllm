import { useEffect, useRef } from 'react'
import { updateThemePreference } from '../api/auth'
import { sessionToken } from '../lib/session'
import { useMe } from './useMe'
import { THEME_CHANGE_EVENT, isThemePreference, readStoredTheme, useTheme } from '../lib/theme'

/**
 * Reconciles the local theme with the signed-in user's stored preference once
 * per user. A non-null server value wins; a null server value pulls up a
 * local choice. After the merge, user changes are PATCHed immediately, and a
 * failed PATCH keeps the local choice for this session.
 */
export function ThemeSync() {
  const { data: me } = useMe({ enabled: sessionToken() !== '' })
  const { applyPreference } = useTheme()
  const syncedUserRef = useRef<string | null>(null)

  // The provider dispatches this only for setPreference (a user action), never
  // for applyPreference (the server merge). Validate the payload before use.
  useEffect(() => {
    const onThemeChange = (event: Event) => {
      const pref = (event as CustomEvent<unknown>).detail
      if (sessionToken() === '' || !isThemePreference(pref)) return
      void updateThemePreference(pref).catch((err) => {
        console.error('Failed to save theme preference', err)
      })
    }
    window.addEventListener(THEME_CHANGE_EVENT, onThemeChange)
    return () => window.removeEventListener(THEME_CHANGE_EVENT, onThemeChange)
  }, [])

  useEffect(() => {
    if (me === undefined || syncedUserRef.current === me.id) return
    syncedUserRef.current = me.id
    if (isThemePreference(me.theme)) {
      applyPreference(me.theme)
      return
    }
    const local = readStoredTheme()
    if (local !== null) {
      void updateThemePreference(local).catch((err) => {
        console.error('Failed to sync theme preference', err)
      })
    }
  }, [me, applyPreference])

  return null
}
