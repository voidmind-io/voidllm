import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ThemeProvider,
  useTheme,
  THEME_CHANGE_EVENT,
  THEME_OWNER_STORAGE_KEY,
  THEME_STORAGE_KEY,
} from '../lib/theme'
import { ThemeSync } from './themeSync'
import { LOCAL_STORAGE_KEY } from '../lib/constants'

type ServerTheme = 'dark' | 'light' | 'system' | null
type MeShape = { theme?: ServerTheme; id?: string }

function setSession(token: string | null) {
  if (token === null) localStorage.removeItem(LOCAL_STORAGE_KEY)
  else localStorage.setItem(LOCAL_STORAGE_KEY, token)
}

/** A fetch stub that serves /me with the given shape and records PATCH bodies. */
function mockServer(me: MeShape, opts: { patchFails?: boolean } = {}) {
  const patches: string[] = []
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.endsWith('/me/preferences') && init?.method === 'PATCH') {
      const body = JSON.parse(String(init.body)) as { theme: string }
      patches.push(body.theme)
      if (opts.patchFails) {
        return new Response(JSON.stringify({ error: { code: 'internal', message: 'nope' } }), { status: 500 })
      }
      return new Response(JSON.stringify({ theme: body.theme }), { status: 200 })
    }
    if (url.endsWith('/me')) {
      return new Response(
        JSON.stringify({
          id: me.id ?? 'u1',
          email: 'a@example.com',
          display_name: 'A',
          role: 'member',
          is_system_admin: false,
          ...(me.theme === undefined ? {} : { theme: me.theme }),
        }),
        { status: 200 },
      )
    }
    return new Response(JSON.stringify({}), { status: 200 })
  })
  vi.stubGlobal('fetch', fetchMock)
  return { fetchMock, patches }
}

function Probe() {
  const { preference, setPreference } = useTheme()
  return (
    <>
      <span data-testid="pref">{preference}</span>
      <button type="button" onClick={() => setPreference('light')}>light</button>
      <button type="button" onClick={() => setPreference('system')}>system</button>
    </>
  )
}

function renderApp(initial?: 'dark' | 'light' | 'system') {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider initialPreference={initial}>
        <ThemeSync />
        <Probe />
      </ThemeProvider>
    </QueryClientProvider>,
  )
  return { ...view, queryClient }
}

beforeEach(() => {
  localStorage.clear()
  document.documentElement.removeAttribute('data-theme')
  document.documentElement.style.colorScheme = ''
  vi.stubGlobal('matchMedia', () => ({
    matches: false,
    media: '(prefers-color-scheme: dark)',
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  }))
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('ThemeSync', () => {
  it('does not request /me without a session', async () => {
    setSession(null)
    const { fetchMock } = mockServer({ theme: 'dark' })
    renderApp()
    await act(async () => { await Promise.resolve() })
    expect(fetchMock.mock.calls.some(([url]) => String(url).endsWith('/me'))).toBe(false)
  })

  it('does not PATCH a user change without a session', async () => {
    setSession(null)
    const { patches } = mockServer({ theme: 'dark' })
    renderApp()
    await userEvent.click(screen.getByRole('button', { name: 'light' }))
    await act(async () => { await Promise.resolve() })
    expect(patches).toEqual([])
    expect(screen.getByTestId('pref')).toHaveTextContent('light')
  })

  it('ignores malformed theme-change events', async () => {
    setSession('vl_sk_x')
    const { patches } = mockServer({ theme: 'dark' })
    renderApp()
    await waitFor(() => expect(screen.getByTestId('pref')).toHaveTextContent('dark'))

    act(() => {
      window.dispatchEvent(new CustomEvent(THEME_CHANGE_EVENT, { detail: 'sepia' }))
    })
    await act(async () => { await Promise.resolve() })
    expect(patches).toEqual([])
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('dark')
  })

  it('server preference wins, is stored and applied without being PATCHed back', async () => {
    setSession('vl_sk_x')
    localStorage.setItem(THEME_STORAGE_KEY, 'light')
    const { patches } = mockServer({ theme: 'system' })
    renderApp()
    await waitFor(() => expect(screen.getByTestId('pref')).toHaveTextContent('system'))
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('system')
    expect(localStorage.getItem(THEME_OWNER_STORAGE_KEY)).toBe('u1')
    expect(document.documentElement.dataset.theme).toBe('light')
    expect(patches).toEqual([])
  })

  it('null server preference pulls up the local choice of the same user once', async () => {
    setSession('vl_sk_x')
    localStorage.setItem(THEME_STORAGE_KEY, 'light')
    localStorage.setItem(THEME_OWNER_STORAGE_KEY, 'u1')
    const { patches } = mockServer({ theme: null })
    renderApp()
    await waitFor(() => expect(patches).toEqual(['light']))
    expect(screen.getByTestId('pref')).toHaveTextContent('light')
  })

  it('pulls up a locally selected system preference for its owner', async () => {
    setSession('vl_sk_x')
    localStorage.setItem(THEME_STORAGE_KEY, 'system')
    localStorage.setItem(THEME_OWNER_STORAGE_KEY, 'u1')
    const { patches } = mockServer({ theme: null })
    renderApp()
    await waitFor(() => expect(patches).toEqual(['system']))
    expect(screen.getByTestId('pref')).toHaveTextContent('system')
  })

  it('does not upload a local choice owned by another account', async () => {
    setSession('vl_sk_x')
    localStorage.setItem(THEME_STORAGE_KEY, 'light')
    localStorage.setItem(THEME_OWNER_STORAGE_KEY, 'user-a')
    const { patches } = mockServer({ theme: null, id: 'user-b' })
    renderApp()
    await act(async () => { await new Promise((r) => setTimeout(r, 10)) })
    expect(patches).toEqual([])
    // The local theme still applies; it just is not written to B's account.
    expect(screen.getByTestId('pref')).toHaveTextContent('light')
  })

  it('does not upload a local choice with no recorded owner', async () => {
    setSession('vl_sk_x')
    localStorage.setItem(THEME_STORAGE_KEY, 'light')
    const { patches } = mockServer({ theme: null })
    renderApp()
    await act(async () => { await new Promise((r) => setTimeout(r, 10)) })
    expect(patches).toEqual([])
  })

  it('does not upload when the server omits the theme field', async () => {
    setSession('vl_sk_x')
    localStorage.setItem(THEME_STORAGE_KEY, 'light')
    localStorage.setItem(THEME_OWNER_STORAGE_KEY, 'u1')
    const { patches } = mockServer({})
    renderApp()
    await act(async () => { await new Promise((r) => setTimeout(r, 10)) })
    expect(patches).toEqual([])
  })

  it('both null keeps the dark default and does not PATCH', async () => {
    setSession('vl_sk_x')
    const { patches } = mockServer({ theme: null })
    renderApp()
    await act(async () => { await new Promise((r) => setTimeout(r, 10)) })
    expect(screen.getByTestId('pref')).toHaveTextContent('dark')
    expect(patches).toEqual([])
  })

  it('user action records the owner and PATCHes the server immediately', async () => {
    setSession('vl_sk_x')
    const { patches } = mockServer({ theme: 'dark' })
    renderApp()
    await waitFor(() => expect(screen.getByTestId('pref')).toHaveTextContent('dark'))

    await userEvent.click(screen.getByRole('button', { name: 'light' }))
    expect(screen.getByTestId('pref')).toHaveTextContent('light')
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('light')
    expect(localStorage.getItem(THEME_OWNER_STORAGE_KEY)).toBe('u1')
    await waitFor(() => expect(patches).toEqual(['light']))
  })

  it('failed PATCH keeps the visible theme and local storage', async () => {
    setSession('vl_sk_x')
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    mockServer({ theme: 'dark' }, { patchFails: true })
    renderApp()
    await waitFor(() => expect(screen.getByTestId('pref')).toHaveTextContent('dark'))

    await userEvent.click(screen.getByRole('button', { name: 'light' }))
    await waitFor(() => expect(errorSpy).toHaveBeenCalled())
    expect(screen.getByTestId('pref')).toHaveTextContent('light')
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('light')
    expect(document.documentElement.dataset.theme).toBe('light')
  })

  it('does not re-apply the server theme on refetch after a user change', async () => {
    setSession('vl_sk_x')
    const { patches } = mockServer({ theme: 'light' })
    const { queryClient } = renderApp('dark')
    await waitFor(() => expect(screen.getByTestId('pref')).toHaveTextContent('light'))

    act(() => screen.getByRole('button', { name: 'system' }).click())
    await waitFor(() => expect(patches).toEqual(['system']))
    expect(screen.getByTestId('pref')).toHaveTextContent('system')

    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ['me'] })
    })
    expect(screen.getByTestId('pref')).toHaveTextContent('system')
    expect(patches).toEqual(['system'])
  })
})
