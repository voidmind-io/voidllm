import { useEffect, useRef } from 'react'
import { updateThemePreference } from '../api/auth'
import { sessionToken } from '../lib/session'
import { useMe } from './useMe'
import {
  THEME_CHANGE_EVENT,
  isThemePreference,
  readStoredTheme,
  readStoredThemeOwner,
  useTheme,
  writeStoredThemeOwner,
} from '../lib/theme'

/**
 * Reconciles the local theme with the signed-in user's stored preference once
 * per user. A non-null server value wins; an explicitly null server value pulls
 * up a local choice only when that choice was made by this same user. A choice
 * left by another account, or no owner at all, is never uploaded, and a missing
 * theme field is not an answer. After the merge, user changes are PATCHed
 * immediately, and a failed PATCH keeps the local choice for this session.
 */
export function ThemeSync() {
  const { data: me } = useMe({ enabled: sessionToken() !== '' })
  const { applyPreference } = useTheme()
  const syncedUserRef = useRef<string | null>(null)
  const userIdRef = useRef<string | null>(null)

  useEffect(() => {
    userIdRef.current = me?.id ?? null
  }, [me?.id])

  // The provider dispatches this only for setPreference (a user action), never
  // for applyPreference (the server merge). Validate the payload before use.
  useEffect(() => {
    const onThemeChange = (event: Event) => {
      const pref = (event as CustomEvent<unknown>).detail
      if (sessionToken() === '' || !isThemePreference(pref)) return
      if (userIdRef.current !== null) writeStoredThemeOwner(userIdRef.current)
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
      writeStoredThemeOwner(me.id)
      applyPreference(me.theme)
      return
    }
    // The server must explicitly say it has no preference. An absent field
    // means the response shape is unknown, so uploading would be a guess.
    if (me.theme !== null) return
    if (readStoredThemeOwner() !== me.id) return
    const local = readStoredTheme()
    if (local !== null) {
      void updateThemePreference(local).catch((err) => {
        console.error('Failed to sync theme preference', err)
      })
    }
  }, [me, applyPreference])

  return null
}
