import { act, render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { useState } from 'react'
import { describe, it, expect, vi, afterEach } from 'vitest'
import { RequireAuth } from './App'
import apiClient from './api/client'
import { LOCAL_STORAGE_KEY } from './lib/constants'
import { queryClient } from './lib/queryClient'
import { ToastProvider } from './hooks/useToast'

let mounts = 0
vi.mock('./components/layout/Shell', () => ({
  Shell: function Shell() {
    const [mount] = useState(() => ++mounts)
    return <div>shell {mount}</div>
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

describe('session change in another tab', () => {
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
