import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { describe, it, expect, vi, afterEach } from 'vitest'
import { useTeamNames } from './usePIIPolicy'

afterEach(() => vi.unstubAllGlobals())

describe('useTeamNames', () => {
  it('stops paging when the server keeps offering more', async () => {
    const fetch = vi.fn(async () => ({
      ok: true,
      status: 200,
      json: () =>
        Promise.resolve({ data: [{ id: 't1', name: 'T' }], has_more: true, next_cursor: 't1' }),
    }))
    vi.stubGlobal('fetch', fetch)
    const client = new QueryClient()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    )
    const { result } = renderHook(() => useTeamNames('o1', true), { wrapper })
    await waitFor(() => expect(result.current.data).toEqual({ t1: 'T' }))
    expect(fetch).toHaveBeenCalledTimes(50)
  })
})
