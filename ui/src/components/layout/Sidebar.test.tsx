import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { Sidebar } from './Sidebar'
import { onSessionChange } from '../../lib/session'
import { LOCAL_STORAGE_KEY, SESSION_EXPIRY_KEY } from '../../lib/constants'
import { ThemeProvider } from '../../lib/theme'

const originalLocation = window.location

function mockFetch(logout: () => Promise<Response>, me: Record<string, unknown> = {}) {
  const fn = vi.fn(async (url: string) => {
    if (url.endsWith('/auth/logout')) return logout()
    if (url.endsWith('/system/update-check')) {
      return new Response(
        JSON.stringify({
          current_version: '0.0.27',
          needs_update: true,
          release_url: 'https://example.com/r',
        }),
        { status: 200 },
      )
    }
    if (url.endsWith('/license')) {
      return new Response(JSON.stringify({ plan: 'free', features: [] }), { status: 200 })
    }
    return new Response(
      JSON.stringify({ id: 'u1', email: 'a@example.com', display_name: 'A', role: 'member', is_system_admin: false, ...me }),
      { status: 200 },
    )
  })
  vi.stubGlobal('fetch', fn)
  return fn
}

function renderSidebar() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider>
        <MemoryRouter>
          <Sidebar />
        </MemoryRouter>
      </ThemeProvider>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_x')
  localStorage.setItem(SESSION_EXPIRY_KEY, '2099-01-01T00:00:00Z')
  Object.defineProperty(window, 'location', {
    configurable: true,
    value: { href: '/' },
  })
})

afterEach(() => {
  Object.defineProperty(window, 'location', { configurable: true, value: originalLocation })
  vi.unstubAllGlobals()
  localStorage.clear()
})

describe('Sidebar logout', () => {
  it('calls the logout endpoint, clears storage, and goes to /login', async () => {
    const fetchMock = mockFetch(async () => new Response(null, { status: 204 }))
    renderSidebar()
    await userEvent.click(screen.getByRole('button', { name: 'Logout' }))
    await waitFor(() => expect(window.location.href).toBe('/login'))
    const urls = fetchMock.mock.calls.map((c) => c[0])
    expect(urls).toContain('/api/v1/auth/logout')
    expect(localStorage.getItem(LOCAL_STORAGE_KEY)).toBeNull()
    expect(localStorage.getItem(SESSION_EXPIRY_KEY)).toBeNull()
  })

  it('still clears storage and navigates when the call fails', async () => {
    mockFetch(() => Promise.reject(new TypeError('network down')))
    renderSidebar()
    await userEvent.click(screen.getByRole('button', { name: 'Logout' }))
    await waitFor(() => expect(window.location.href).toBe('/login'))
    expect(localStorage.getItem(LOCAL_STORAGE_KEY)).toBeNull()
    expect(localStorage.getItem(SESSION_EXPIRY_KEY)).toBeNull()
  })
})

describe('Sidebar logout after another tab signed in', () => {
  it('leaves the new session alone when it replaced this one during the call', async () => {
    mockFetch(async () => {
      localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_other')
      return new Response(null, { status: 204 })
    })
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_mine')
    renderSidebar()
    const before = window.location.href
    await userEvent.click(screen.getByRole('button', { name: 'Logout' }))
    await act(() => new Promise((resolve) => setTimeout(resolve, 0)))
    expect(localStorage.getItem(LOCAL_STORAGE_KEY)).toBe('vl_sk_other')
    expect(window.location.href).toBe(before)
  })

  it('switches the page over to the newer session', async () => {
    const changed = vi.fn()
    const unsubscribe = onSessionChange(changed)
    mockFetch(async () => {
      localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_other')
      return new Response(null, { status: 204 })
    })
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_mine')
    renderSidebar()
    await userEvent.click(screen.getByRole('button', { name: 'Logout' }))
    await waitFor(() => expect(changed).toHaveBeenCalled())
    unsubscribe()
  })

  it('sends no logout with a token that is not its own', async () => {
    const fetchMock = mockFetch(async () => new Response(null, { status: 204 }))
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_mine')
    renderSidebar()
    await screen.findByText('VoidLLM 0.0.27')
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_other')
    await userEvent.click(screen.getByRole('button', { name: 'Logout' }))
    await act(() => new Promise((resolve) => setTimeout(resolve, 0)))
    expect(fetchMock.mock.calls.some((c) => String(c[0]).endsWith('/auth/logout'))).toBe(false)
    expect(localStorage.getItem(LOCAL_STORAGE_KEY)).toBe('vl_sk_other')
  })
})

describe('Sidebar version', () => {
  it('shows the current version but no update link for non-admins', async () => {
    mockFetch(async () => new Response(null, { status: 204 }))
    renderSidebar()
    expect(await screen.findByText('VoidLLM 0.0.27')).toBeInTheDocument()
    expect(screen.queryByText('Update available')).not.toBeInTheDocument()
  })

  it('hides cost reports for members', async () => {
    mockFetch(async () => new Response(null, { status: 204 }))
    renderSidebar()
    await screen.findByText('VoidLLM 0.0.27')
    expect(screen.queryByText('Cost Reports')).not.toBeInTheDocument()
  })
})

describe('Sidebar Teams entry', () => {
  const noop = async () => new Response(null, { status: 204 })

  it('is hidden for plain members', async () => {
    mockFetch(noop, { teams: [{ team_id: 't1', name: 'One', role: 'member' }] })
    renderSidebar()
    await screen.findByText('VoidLLM 0.0.27')
    expect(screen.queryByText('Teams')).not.toBeInTheDocument()
  })

  it('is hidden for a legacy org-level team_admin without team admin entries', async () => {
    mockFetch(noop, { role: 'team_admin', teams: [] })
    renderSidebar()
    await screen.findByText('VoidLLM 0.0.27')
    expect(screen.queryByText('Teams')).not.toBeInTheDocument()
  })

  it('is shown for a team admin of any team', async () => {
    mockFetch(noop, { teams: [{ team_id: 't1', name: 'One', role: 'team_admin' }] })
    renderSidebar()
    expect(await screen.findByText('Teams')).toBeInTheDocument()
  })

  it('is shown for org admins', async () => {
    mockFetch(noop, { role: 'org_admin' })
    renderSidebar()
    expect(await screen.findByText('Teams')).toBeInTheDocument()
  })
})

describe('Sidebar appearance', () => {
  it('opens the theme switcher accordion and changes the theme', async () => {
    mockFetch(async () => new Response(null, { status: 204 }))
    renderSidebar()
    await screen.findByText('VoidLLM 0.0.27')

    const toggle = screen.getByRole('button', { name: 'Appearance' })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    const panel = document.getElementById(toggle.getAttribute('aria-controls')!)
    expect(panel).not.toBeVisible()
    expect(screen.queryByRole('radiogroup', { name: 'Theme' })).not.toBeInTheDocument()

    await userEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(panel).toBeVisible()
    expect(screen.getByRole('radiogroup', { name: 'Theme' })).toBeInTheDocument()
    expect(screen.getByRole('radio', { name: 'Dark' })).toBeChecked()

    await userEvent.click(screen.getByRole('radio', { name: 'Light' }))
    expect(screen.getByRole('radio', { name: 'Light' })).toBeChecked()
    expect(document.documentElement.dataset.theme).toBe('light')
    expect(localStorage.getItem('voidllm_theme')).toBe('light')

    await userEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(panel).not.toBeVisible()
  })
})
