import { act, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  THEME_CHANGE_EVENT,
  THEME_STORAGE_KEY,
  ThemeProvider,
  applyTheme,
  readStoredTheme,
  resolveTheme,
  useTheme,
  writeStoredTheme,
} from './theme'
import type { ThemePreference } from './theme'

type MediaListener = (event: MediaQueryListEvent) => void

function installMatchMedia(matches: boolean) {
  const listeners = new Set<MediaListener>()
  const mql = {
    matches,
    media: '(prefers-color-scheme: dark)',
    addEventListener: vi.fn((_: string, listener: MediaListener) => listeners.add(listener)),
    removeEventListener: vi.fn((_: string, listener: MediaListener) => listeners.delete(listener)),
  }
  vi.stubGlobal('matchMedia', vi.fn(() => mql))
  return {
    mql,
    listeners,
    fire(next: boolean) {
      mql.matches = next
      act(() => {
        listeners.forEach((listener) => listener({ matches: next, media: mql.media } as MediaQueryListEvent))
      })
    },
  }
}

function Probe() {
  const { preference, resolvedTheme, setPreference, applyPreference } = useTheme()
  return (
    <>
      <span data-testid="pref">{preference}</span>
      <span data-testid="resolved">{resolvedTheme}</span>
      <button type="button" onClick={() => setPreference('light')}>set-light</button>
      <button type="button" onClick={() => setPreference('system')}>set-system</button>
      <button type="button" onClick={() => applyPreference('dark')}>apply-dark</button>
    </>
  )
}

beforeEach(() => {
  localStorage.clear()
  document.documentElement.removeAttribute('data-theme')
  document.documentElement.style.colorScheme = ''
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  localStorage.clear()
})

describe('resolveTheme', () => {
  const cases: [ThemePreference, boolean, 'dark' | 'light'][] = [
    ['dark', true, 'dark'],
    ['dark', false, 'dark'],
    ['light', true, 'light'],
    ['light', false, 'light'],
    ['system', true, 'dark'],
    ['system', false, 'light'],
  ]

  it.each(cases)('resolves %s with systemDark=%s to %s', (pref, systemDark, expected) => {
    expect(resolveTheme(pref, systemDark)).toBe(expected)
  })
})

describe('theme storage', () => {
  it('round-trips each valid preference', () => {
    for (const pref of ['dark', 'light', 'system'] as const) {
      writeStoredTheme(pref)
      expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe(pref)
      expect(readStoredTheme()).toBe(pref)
    }
  })

  it('ignores corrupt or unknown stored values', () => {
    localStorage.setItem(THEME_STORAGE_KEY, 'sepia')
    expect(readStoredTheme()).toBeNull()
    localStorage.setItem(THEME_STORAGE_KEY, '')
    expect(readStoredTheme()).toBeNull()
  })

  it('returns null when storage throws', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    expect(readStoredTheme()).toBeNull()
  })

  it('does not throw when storage writes throw', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota')
    })
    expect(() => writeStoredTheme('light')).not.toThrow()
  })
})

describe('applyTheme', () => {
  it('sets data-theme and colorScheme from the resolved theme', () => {
    const media = installMatchMedia(false)
    applyTheme('system')
    expect(document.documentElement.dataset.theme).toBe('light')
    expect(document.documentElement.style.colorScheme).toBe('light')

    media.mql.matches = true
    applyTheme('dark')
    expect(document.documentElement.dataset.theme).toBe('dark')
    expect(document.documentElement.style.colorScheme).toBe('dark')
  })

  it('treats a throwing matchMedia as light for system', () => {
    vi.stubGlobal('matchMedia', () => {
      throw new Error('unsupported')
    })
    applyTheme('system')
    expect(document.documentElement.dataset.theme).toBe('light')
  })
})

describe('ThemeProvider', () => {
  it('defaults to dark for a first-time visitor with OS light mode', () => {
    installMatchMedia(false)
    render(<ThemeProvider><Probe /></ThemeProvider>)
    expect(screen.getByTestId('pref')).toHaveTextContent('dark')
    expect(screen.getByTestId('resolved')).toHaveTextContent('dark')
    expect(document.documentElement.dataset.theme).toBe('dark')
  })

  it('follows media changes live only in system mode', () => {
    localStorage.setItem(THEME_STORAGE_KEY, 'system')
    const media = installMatchMedia(true)
    render(<ThemeProvider><Probe /></ThemeProvider>)
    expect(screen.getByTestId('resolved')).toHaveTextContent('dark')

    media.fire(false)
    expect(screen.getByTestId('resolved')).toHaveTextContent('light')
    expect(document.documentElement.dataset.theme).toBe('light')

    act(() => screen.getByRole('button', { name: 'set-light' }).click())
    media.fire(true)
    expect(screen.getByTestId('resolved')).toHaveTextContent('light')
    expect(document.documentElement.dataset.theme).toBe('light')
  })

  it('uses the current OS theme when switching to system after a change in a fixed mode', () => {
    const media = installMatchMedia(true)
    render(<ThemeProvider><Probe /></ThemeProvider>)
    expect(screen.getByTestId('resolved')).toHaveTextContent('dark')

    media.fire(false)
    expect(screen.getByTestId('resolved')).toHaveTextContent('dark')

    act(() => screen.getByRole('button', { name: 'set-system' }).click())
    expect(screen.getByTestId('pref')).toHaveTextContent('system')
    expect(screen.getByTestId('resolved')).toHaveTextContent('light')
    expect(document.documentElement.dataset.theme).toBe('light')
  })

  it('persists selection and removes the media listener on unmount', () => {
    const media = installMatchMedia(true)
    const view = render(<ThemeProvider><Probe /></ThemeProvider>)
    const added = media.mql.addEventListener.mock.calls[0]?.[1] as MediaListener
    expect(media.listeners.has(added)).toBe(true)

    act(() => screen.getByRole('button', { name: 'set-system' }).click())
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('system')

    view.unmount()
    expect(media.listeners.has(added)).toBe(false)
    expect(media.mql.removeEventListener).toHaveBeenCalledWith('change', added)
  })

  it('cleans up safely when matchMedia is missing', () => {
    vi.stubGlobal('matchMedia', undefined)
    const view = render(<ThemeProvider><Probe /></ThemeProvider>)
    expect(() => view.unmount()).not.toThrow()
    expect(document.documentElement.dataset.theme).toBe('dark')
  })

  it('notifies on user changes only, never on server-applied preferences', () => {
    installMatchMedia(false)
    const onPreferenceChange = vi.fn()
    render(
      <ThemeProvider onPreferenceChange={onPreferenceChange}>
        <Probe />
      </ThemeProvider>,
    )

    act(() => screen.getByRole('button', { name: 'apply-dark' }).click())
    expect(onPreferenceChange).not.toHaveBeenCalled()

    act(() => screen.getByRole('button', { name: 'set-light' }).click())
    expect(onPreferenceChange).toHaveBeenCalledWith('light')
  })

  it('dispatches the theme-change event only for user changes', () => {
    installMatchMedia(false)
    const events: string[] = []
    const listener = (event: Event) => events.push((event as CustomEvent<string>).detail)
    window.addEventListener(THEME_CHANGE_EVENT, listener)
    try {
      render(<ThemeProvider><Probe /></ThemeProvider>)
      act(() => screen.getByRole('button', { name: 'apply-dark' }).click())
      expect(events).toEqual([])

      act(() => screen.getByRole('button', { name: 'set-light' }).click())
      expect(events).toEqual(['light'])
    } finally {
      window.removeEventListener(THEME_CHANGE_EVENT, listener)
    }
  })
})
