import { useEffect, useRef } from 'react'
import { updateThemePreference } from '../api/auth'
import { sessionToken } from '../lib/session'
import { useMe } from './useMe'
import { useTheme } from '../lib/theme'
import type { ThemePreference } from '../lib/theme'

function isThemePreference(value: unknown): value is ThemePreference {
  return value === 'dark' || value === 'light' || value === 'system'
}

/**
 * Reconciles the local theme with the user's stored preference once per
 * mount. A non-null server value wins; a null server value pulls up a local
 * choice. After the merge, user changes are PATCHed immediately, and a failed
 * PATCH keeps the local choice for this session.
 */
export function ThemeSync() {
  const { data: me } = useMe({ enabled: sessionToken() !== '' })
  const { applyPreference, setOnPreferenceChange } = useTheme()
  const syncedRef = useRef(false)

  // Wire the provider's user-action callback to the PATCH endpoint. The
  // provider only calls it for setPreference, never for applyPreference.
  useEffect(() => {
    setOnPreferenceChange((pref) => {
      if (sessionToken() === '') return
      void updateThemePreference(pref).catch((err) => {
        console.error('Failed to save theme preference', err)
      })
    })
    return () => {
      setOnPreferenceChange(undefined)
    }
  }, [setOnPreferenceChange])

  useEffect(() => {
    if (syncedRef.current || me === undefined) return
    syncedRef.current = true
    if (isThemePreference(me.theme)) {
      applyPreference(me.theme)
      return
    }
    const local = readLocal()
    if (isThemePreference(local)) {
      void updateThemePreference(local).catch((err) => {
        console.error('Failed to sync theme preference', err)
      })
    }
  }, [me, applyPreference])

  return null
}

function readLocal(): string | null {
  try {
    return window.localStorage.getItem('voidllm_theme')
  } catch {
    return null
  }
}
