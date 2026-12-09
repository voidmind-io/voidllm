import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { useBudgetStatus, useUnpricedModels } from './useBudgetStatus'

let userId = 'u1'

function json(body: unknown): Response {
  return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
}

beforeEach(() => {
  userId = 'u1'
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      if (url.includes('/budgets/status')) {
        return json({ currency: 'USD', cost_enforced: true, unpriced_models: [`model-of-${userId}`], budgets: [], warnings: [] })
      }
      return json({ id: userId, email: 'a@b.c', display_name: 'A', role: 'member', is_system_admin: false })
    }),
  )
})

function setup() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  )
  return { queryClient, wrapper }
}

describe('budget status query keys', () => {
  it('includes the current user id in the key', async () => {
    const { queryClient, wrapper } = setup()
    const { result } = renderHook(() => useBudgetStatus(), { wrapper })
    await waitFor(() => expect(result.current.data).toBeDefined())
    expect(queryClient.getQueryData(['budget-status', 'u1'])).toBeDefined()
    expect(queryClient.getQueryData(['budget-status'])).toBeUndefined()
  })

  it('does not serve one user cached data to another', async () => {
    const { queryClient, wrapper } = setup()
    const first = renderHook(() => useUnpricedModels(), { wrapper })
    await waitFor(() => expect(first.result.current.unpriced).toEqual(['model-of-u1']))
    first.unmount()

    userId = 'u2'
    queryClient.setQueryData(['me'], { id: 'u2', email: 'b@b.c', display_name: 'B', role: 'member', is_system_admin: false })
    const second = renderHook(() => useUnpricedModels(), { wrapper })
    expect(second.result.current.unpriced).toEqual([])
    await waitFor(() => expect(second.result.current.unpriced).toEqual(['model-of-u2']))
  })
})
