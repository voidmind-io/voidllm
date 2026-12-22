import { act, render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { useState } from 'react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, afterEach } from 'vitest'
import { RequireAuth } from './App'
import apiClient from './api/client'
import { LOCAL_STORAGE_KEY } from './lib/constants'
import { queryClient } from './lib/queryClient'
import { ToastProvider, useToast } from './hooks/useToast'
import { sessionToken } from './lib/session'

let mounts = 0
vi.mock('./components/layout/Shell', () => ({
  Shell: function Shell() {
    const [mount] = useState(() => ++mounts)
    const { toast } = useToast()
    return (
      <div>
        shell {mount}
        <button type="button" onClick={() => toast({ variant: 'error', message: 'about the old user' })}>
          Toast
        </button>
        <button
          type="button"
          onClick={() =>
            void apiClient('/x', { method: 'PUT' }).catch((err: Error) =>
              toast({ variant: 'error', message: err.message }),
            )
          }
        >
          Write
        </button>
      </div>
    )
  },
}))

function changeToken(token: string) {
  localStorage.setItem(LOCAL_STORAGE_KEY, token)
  act(() => {
    window.dispatchEvent(new StorageEvent('storage', { key: LOCAL_STORAGE_KEY }))
  })
}

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
  queryClient.clear()
})

function renderSignedIn() {
  render(
    <ToastProvider>
      <MemoryRouter>
        <Routes>
          <Route path="/" element={<RequireAuth />} />
        </Routes>
      </MemoryRouter>
    </ToastProvider>,
  )
}

describe('session change in another tab', () => {
  it('does not send a request with the new token and remounts without a toast', async () => {
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
    const fetch = vi.fn()
    vi.stubGlobal('fetch', fetch)
    renderSignedIn()
    const before = screen.getByText(/shell/).textContent
    await userEvent.click(screen.getByRole('button', { name: 'Toast' }))
    expect(screen.getByText('about the old user')).toBeInTheDocument()

    // The other tab has written storage, the storage event is not here yet.
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_b')
    await userEvent.click(screen.getByRole('button', { name: 'Write' }))

    expect(fetch).not.toHaveBeenCalled()
    expect(screen.getByText(/shell/).textContent).not.toBe(before)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(sessionToken()).toBe('vl_sk_b')
  })

  it('checks the session again after reading an error body', async () => {
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => ({
        ok: false,
        status: 400,
        json: async () => {
          localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_b')
          return { error: { message: 'detail about the old user' } }
        },
      })),
    )
    await expect(apiClient('/x')).rejects.toThrow('Session changed')
  })


  it('clears the cache and remounts the signed-in tree', () => {
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
    render(
      <ToastProvider>
        <MemoryRouter>
          <Routes>
            <Route path="/" element={<RequireAuth />} />
          </Routes>
        </MemoryRouter>
      </ToastProvider>,
    )
    const before = screen.getByText(/shell/).textContent
    queryClient.setQueryData(['pii-policy'], { terms: ['previous user'] })

    changeToken('vl_sk_a')
    expect(screen.getByText(/shell/).textContent).toBe(before)
    expect(queryClient.getQueryData(['pii-policy'])).toBeDefined()

    changeToken('vl_sk_b')
    expect(screen.getByText(/shell/).textContent).not.toBe(before)
    expect(queryClient.getQueryData(['pii-policy'])).toBeUndefined()
  })

  it('drops a response that arrives after the token changed', async () => {
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
    for (const status of [200, 401]) {
      localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => {
          localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_b')
          return { ok: status === 200, status, json: () => Promise.resolve({ secret: 1 }) }
        }),
      )
      await expect(apiClient('/x')).rejects.toThrow('Session changed')
      // A 401 for the old token must not end the new session.
      expect(localStorage.getItem(LOCAL_STORAGE_KEY)).toBe('vl_sk_b')
    }
  })
})
