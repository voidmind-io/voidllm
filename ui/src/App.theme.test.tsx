import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { StrictMode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { queryClient as appQueryClient } from './lib/queryClient'
import { LOCAL_STORAGE_KEY } from './lib/constants'

/**
 * Reproduces signing in on a fresh browser: the page starts sessionless on the
 * login screen, then a login response carries the stored theme. The saved theme
 * must apply without a reload.
 */

const LOGIN_USER = {
  id: 'u1',
  email: 'a@example.com',
  display_name: 'A',
  role: 'member',
  is_system_admin: false,
  mcp_personal_servers_enabled: false,
  theme: 'light',
}

let queryClient: typeof appQueryClient

/** Loads the application anew; its router is created once per page load. */
async function openLogin() {
  window.history.replaceState(null, '', '/login')
  vi.resetModules()
  const { default: App } = await import('./App')
  ;({ queryClient } = await import('./lib/queryClient'))
  render(
    <StrictMode>
      <App />
    </StrictMode>,
  )
}

beforeEach(() => {
  localStorage.clear()
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/auth/providers')) {
        return new Response(JSON.stringify({ local: true, oidc: false }), { status: 200 })
      }
      if (url.endsWith('/auth/login') && init?.method === 'POST') {
        return new Response(
          JSON.stringify({
            token: 'vl_sk_new',
            expires_at: new Date(Date.now() + 60 * 60_000).toISOString(),
            user: LOGIN_USER,
          }),
          { status: 200 },
        )
      }
      return new Response(JSON.stringify({}), { status: 200 })
    }),
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
  queryClient?.clear()
})

describe('theme across sign-in', () => {
  it('applies the theme from the login response without a reload', async () => {
    await openLogin()
    expect(document.documentElement.dataset.theme).toBe('dark')

    await userEvent.type(screen.getByLabelText('Email'), 'a@example.com')
    await userEvent.type(screen.getByLabelText('Password'), 'hunter2batteries')
    await userEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    await waitFor(() => expect(localStorage.getItem(LOCAL_STORAGE_KEY)).toBe('vl_sk_new'))
    await act(async () => {})
    expect(document.documentElement.dataset.theme).toBe('light')
  })
})
