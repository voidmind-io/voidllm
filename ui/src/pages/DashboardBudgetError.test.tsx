import { render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import DashboardPage from './DashboardPage'

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

beforeEach(() => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      if (url.includes('/budgets/status')) return json({ error: { code: 'internal', message: 'boom' } }, 500)
      if (url.endsWith('/me')) {
        return json({ id: 'u1', email: 'a@b.c', display_name: 'A', role: 'member', org_id: 'org-1', is_system_admin: false })
      }
      return json({})
    }),
  )
})

describe('DashboardPage budget status failure', () => {
  it('shows a compact unavailable note instead of hiding the section silently', async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <DashboardPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByText('Budget status unavailable')).toBeInTheDocument()
  })
})
