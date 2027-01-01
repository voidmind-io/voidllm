import { act, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { useState } from 'react'
import userEvent from '@testing-library/user-event'
import { useMutation } from '@tanstack/react-query'
import { describe, it, expect, vi, afterEach } from 'vitest'
import { RequireAuth } from './App'
import apiClient, { SessionEndedError } from './api/client'
import { LOCAL_STORAGE_KEY } from './lib/constants'
import { queryClient } from './lib/queryClient'
import { ToastProvider, useToast } from './hooks/useToast'
import { sessionToken } from './lib/session'

// These tests count fetches and toasts; the theme sync's own /me query is noise here.
vi.mock('./hooks/themeSync', () => ({
  ThemeSync: () => null,
}))

let mounts = 0
const finished = vi.fn()
vi.mock('./components/layout/Shell', () => ({
  Shell: function Shell() {
    const [mount] = useState(() => ++mounts)
    const { toast } = useToast()
    const write = useMutation({
      mutationFn: (path: string) => apiClient(path, { method: 'POST' }),
    })
    // Two steps with a rollback, like adding a model with deployments.
    const createBoth = async () => {
      try {
        await write.mutateAsync('/first')
        await write.mutateAsync('/second')
      } catch {
        await write.mutateAsync('/rollback').catch(() => {})
        toast({ variant: 'error', message: 'Failed to add model' })
      } finally {
        finished()
      }
    }
    return (
      <div>
        shell {mount}
        <button type="button" onClick={() => void createBoth()}>
          Create
        </button>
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
  finished.mockClear()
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

const sentTo = (fetch: ReturnType<typeof vi.fn>) =>
  fetch.mock.calls.map((c) => [c[0], (c[1] as RequestInit).headers])

describe('session change in another tab', () => {
  it('rejects a call of an ended session without retrying it', async () => {
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
    sessionToken()
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_b')
    const error = await apiClient('/x').catch((e: unknown) => e)
    expect(error).toBeInstanceOf(SessionEndedError)
    const retry = queryClient.getDefaultOptions().queries?.retry as (n: number, e: unknown) => boolean
    expect(retry(0, error)).toBe(false)
  })

  it('lets a multi-step handler finish but sends none of its follow-ups', async () => {
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
    let answer = () => {}
    const fetch = vi.fn(
      () =>
        new Promise((resolve) => {
          answer = () => resolve({ ok: true, status: 200, json: () => Promise.resolve({}) })
        }),
    )
    vi.stubGlobal('fetch', fetch)
    renderSignedIn()
    await userEvent.click(screen.getByRole('button', { name: 'Create' }))

    // The new session is adopted while the first step is still in flight.
    changeToken('vl_sk_b')
    await act(async () => answer())

    await waitFor(() => expect(finished).toHaveBeenCalled())
    expect(sentTo(fetch).map((c) => c[0])).toEqual(['/api/v1/first'])
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('sends no follow-up when the session is adopted between two steps', async () => {
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
    const fetch = vi.fn(async () => {
      // Adopted after the first answer was read, before the next step starts.
      return {
        ok: true,
        status: 200,
        json: async () => {
          queueMicrotask(() =>
            queueMicrotask(() => {
              localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_b')
              window.dispatchEvent(new StorageEvent('storage', { key: LOCAL_STORAGE_KEY }))
            }),
          )
          return {}
        },
      }
    })
    vi.stubGlobal('fetch', fetch)
    renderSignedIn()
    await userEvent.click(screen.getByRole('button', { name: 'Create' }))

    await waitFor(() => expect(finished).toHaveBeenCalled())
    expect(JSON.stringify(sentTo(fetch))).not.toContain('vl_sk_b')
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('keeps working when storage returns to the bound token before the sync', async () => {
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
    const fetch = vi.fn(async () => ({ ok: true, status: 200, json: () => Promise.resolve({}) }))
    vi.stubGlobal('fetch', fetch)
    renderSignedIn()
    const before = screen.getByText(/shell/).textContent
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_b')
    const dropped = apiClient('/x').catch((e: unknown) => e)
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
    expect(await dropped).toBeInstanceOf(SessionEndedError)

    await userEvent.click(screen.getByRole('button', { name: 'Create' }))
    await waitFor(() => expect(finished).toHaveBeenCalled())
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(screen.getByText(/shell/).textContent).toBe(before)
    await userEvent.click(screen.getByRole('button', { name: 'Toast' }))
    expect(screen.getByText('about the old user')).toBeInTheDocument()
  })

  it.each(['pageshow', 'visibilitychange'])('catches a missed storage event on %s', (name) => {
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
    renderSignedIn()
    const before = screen.getByText(/shell/).textContent
    queryClient.setQueryData(['pii-policy'], {})
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_b')
    act(() => {
      ;(name === 'pageshow' ? window : document).dispatchEvent(new Event(name))
    })
    expect(screen.getByText(/shell/).textContent).not.toBe(before)
    expect(queryClient.getQueryData(['pii-policy'])).toBeUndefined()
  })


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
    await expect(apiClient('/x')).rejects.toBeInstanceOf(SessionEndedError)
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
      await expect(apiClient('/x')).rejects.toBeInstanceOf(SessionEndedError)
      // A 401 for the old token must not end the new session.
      expect(localStorage.getItem(LOCAL_STORAGE_KEY)).toBe('vl_sk_b')
    }
  })
})
