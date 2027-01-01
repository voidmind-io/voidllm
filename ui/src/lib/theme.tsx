import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'

export type ThemePreference = 'dark' | 'light' | 'system'
export type ResolvedTheme = 'dark' | 'light'

export const THEME_STORAGE_KEY = 'voidllm_theme'
/** The user who made the stored choice. A choice may only be uploaded for its owner. */
export const THEME_OWNER_STORAGE_KEY = 'voidllm_theme_owner'
/** Dispatched only when the user picks a theme, never for a server-applied one. */
export const THEME_CHANGE_EVENT = 'voidllm:theme-change'

/** The preference for a first-time visitor with no saved choice. */
export const DEFAULT_THEME: ThemePreference = 'dark'

const DARK_QUERY = '(prefers-color-scheme: dark)'

// eslint-disable-next-line react-refresh/only-export-components -- shared type guard alongside the provider
export function isThemePreference(value: unknown): value is ThemePreference {
  return value === 'dark' || value === 'light' || value === 'system'
}

/** Resolves a stored choice to the theme actually applied to the page. */
// eslint-disable-next-line react-refresh/only-export-components -- pure theme helper alongside the provider
export function resolveTheme(pref: ThemePreference, systemDark: boolean): ResolvedTheme {
  if (pref === 'system') return systemDark ? 'dark' : 'light'
  return pref
}

/** The stored preference, or null when absent, unknown or storage is unavailable. */
// eslint-disable-next-line react-refresh/only-export-components -- pure theme helper alongside the provider
export function readStoredTheme(): ThemePreference | null {
  try {
    const raw = window.localStorage.getItem(THEME_STORAGE_KEY)
    return isThemePreference(raw) ? raw : null
  } catch {
    return null
  }
}

/** Stores the preference; storage failures (private mode, quota) are ignored. */
// eslint-disable-next-line react-refresh/only-export-components -- pure theme helper alongside the provider
export function writeStoredTheme(pref: ThemePreference): void {
  try {
    window.localStorage.setItem(THEME_STORAGE_KEY, pref)
  } catch {
    // The in-memory preference still applies for this page.
  }
}

/** The user who owns the stored theme choice, or null when unknown or storage is unavailable. */
// eslint-disable-next-line react-refresh/only-export-components -- pure theme helper alongside the provider
export function readStoredThemeOwner(): string | null {
  try {
    return window.localStorage.getItem(THEME_OWNER_STORAGE_KEY)
  } catch {
    return null
  }
}

/** Records the owner of the stored theme choice; storage failures are ignored. */
// eslint-disable-next-line react-refresh/only-export-components -- pure theme helper alongside the provider
export function writeStoredThemeOwner(owner: string): void {
  try {
    window.localStorage.setItem(THEME_OWNER_STORAGE_KEY, owner)
  } catch {
    // The preference still applies for this page; only the upload is affected.
  }
}

function systemPrefersDark(): boolean {
  try {
    const media = window.matchMedia?.(DARK_QUERY)
    return media ? media.matches : false
  } catch {
    return false
  }
}

/** Applies the resolved theme to the document root. */
// eslint-disable-next-line react-refresh/only-export-components -- pure theme helper alongside the provider
export function applyTheme(pref: ThemePreference): void {
  applyThemeWithSystem(pref, systemPrefersDark())
}

function applyThemeWithSystem(pref: ThemePreference, systemDark: boolean): void {
  if (typeof document === 'undefined') return
  const resolved = resolveTheme(pref, systemDark)
  const root = document.documentElement
  root.dataset.theme = resolved
  root.style.colorScheme = resolved
}

export interface ThemeContextValue {
  preference: ThemePreference
  resolvedTheme: ResolvedTheme
  /** Changes the preference for this session and notifies the server sync layer. */
  setPreference: (pref: ThemePreference) => void
  /** Applies a preference from an external source (such as the server) without notifying sync. */
  applyPreference: (pref: ThemePreference) => void
}

const ThemeContext = createContext<ThemeContextValue | null>(null)

export interface ThemeProviderProps {
  children: ReactNode
  /** Called only for user-initiated changes, never for server-applied ones. */
  onPreferenceChange?: (pref: ThemePreference) => void
  /** Initial preference; defaults to the stored value or dark. */
  initialPreference?: ThemePreference
}

/**
 * Owns the active theme. It reads the stored choice once, keeps a
 * matchMedia listener for system mode, and writes the resolved theme to the
 * document root. It deliberately knows nothing about the API client.
 */
export function ThemeProvider({
  children,
  onPreferenceChange,
  initialPreference,
}: ThemeProviderProps) {
  const [preference, setPreferenceState] = useState<ThemePreference>(
    () => initialPreference ?? readStoredTheme() ?? DEFAULT_THEME,
  )
  const [systemDark, setSystemDark] = useState<boolean>(() => systemPrefersDark())
  const propCallbackRef = useRef(onPreferenceChange)

  useEffect(() => {
    propCallbackRef.current = onPreferenceChange
  }, [onPreferenceChange])

  useEffect(() => {
    applyThemeWithSystem(preference, systemDark)
  }, [preference, systemDark])

  useEffect(() => {
    let media: MediaQueryList | undefined
    try {
      media = window.matchMedia?.(DARK_QUERY)
    } catch {
      media = undefined
    }
    if (!media?.addEventListener) return

    const onChange = (event: MediaQueryListEvent) => {
      setSystemDark(event.matches)
    }
    media.addEventListener('change', onChange)
    return () => media.removeEventListener('change', onChange)
  }, [])

  const setPreference = useCallback((pref: ThemePreference) => {
    setPreferenceState(pref)
    writeStoredTheme(pref)
    if (pref === 'system') setSystemDark(systemPrefersDark())
    applyThemeWithSystem(pref, systemPrefersDark())
    propCallbackRef.current?.(pref)
    if (typeof window !== 'undefined') {
      window.dispatchEvent(new CustomEvent<ThemePreference>(THEME_CHANGE_EVENT, { detail: pref }))
    }
  }, [])

  const applyPreference = useCallback((pref: ThemePreference) => {
    setPreferenceState(pref)
    writeStoredTheme(pref)
    if (pref === 'system') setSystemDark(systemPrefersDark())
    applyThemeWithSystem(pref, systemPrefersDark())
  }, [])

  const resolvedTheme = resolveTheme(preference, systemDark)
  const value = useMemo<ThemeContextValue>(
    () => ({ preference, resolvedTheme, setPreference, applyPreference }),
    [preference, resolvedTheme, setPreference, applyPreference],
  )

  return <ThemeContext.Provider value={value}>{children}</ThemeContext.Provider>
}

/** The active theme state; throws outside a ThemeProvider. */
// eslint-disable-next-line react-refresh/only-export-components -- hook exported next to its provider
export function useTheme(): ThemeContextValue {
  const ctx = useContext(ThemeContext)
  if (ctx === null) throw new Error('useTheme must be used within a ThemeProvider')
  return ctx
}
