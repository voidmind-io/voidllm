import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ReactElement } from 'react'
import { describe, it, expect, vi, afterEach } from 'vitest'
import CostReportsPage from './CostReportsPage'
import DashboardPage from './DashboardPage'
import LLMUsagePage from './usage/LLMUsagePage'
import UsageOverviewPage from './usage/UsageOverviewPage'
import { formatCost } from '../lib/utils'

interface Failing {
  me: boolean
  statistics: boolean
}

function stubServer(failing: Failing) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      const isMe = /\/api\/v1\/me$/.test(url)
      const isStatistics = /usage|\/dashboard\/stats/.test(url)
      if ((isMe && failing.me) || (isStatistics && failing.statistics)) {
        return { ok: false, status: 500, json: () => Promise.resolve({}) }
      }
      let body: unknown = { data: [] }
      if (isMe) {
        body = { id: 'u1', email: 'a@b.c', display_name: 'A', role: 'org_admin', org_id: 'org-1', is_system_admin: false }
      } else if (url.includes('/license')) {
        body = { edition: 'enterprise', valid: true, features: ['cost_reports'] }
      } else if (url.includes('/dashboard/stats')) {
        body = { scope: 'org', active_keys: 1, requests_24h: 5, tokens_24h: 1200, cost_estimate_24h: 12.5 }
      } else if (url.includes('/budgets/status')) {
        body = { cost_enforced: true, unpriced_models: [], budgets: [], warnings: [] }
      } else if (url.includes('mcp-usage')) {
        body = { data: [{ group_key: 's', total_calls: 3, success_count: 3, avg_duration_ms: 1 }] }
      } else if (url.includes('/usage')) {
        body = {
          data: [
            { group_key: 'gpt-4o', total_requests: 5, prompt_tokens: 1000, completion_tokens: 200, total_tokens: 1200, cost_estimate: 12.5, avg_duration_ms: 100 },
          ],
        }
      }
      return { ok: true, status: 200, json: () => Promise.resolve(body) }
    }),
  )
}

function renderPage(element: ReactElement) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>{element}</MemoryRouter>
    </QueryClientProvider>,
  )
  return queryClient
}

afterEach(() => {
  vi.unstubAllGlobals()
})

const pages = [
  { name: 'Dashboard', element: <DashboardPage />, card: 'Est. Cost (24h)' },
  { name: 'Cost Reports', element: <CostReportsPage />, card: 'Total Cost' },
  { name: 'LLM Usage', element: <LLMUsagePage />, card: 'Est. Cost' },
  { name: 'Usage Overview', element: <UsageOverviewPage />, card: 'Cost 24h' },
]

/** Waits until nothing is under way any more. */
async function settled(queryClient: QueryClient) {
  await waitFor(() => {
    expect(queryClient.getQueryCache().getAll().length).toBeGreaterThan(0)
    expect(queryClient.isFetching()).toBe(0)
  })
}

describe.each(pages)('failed requests on $name', ({ element, card }) => {
  it('shows a load error and no amount or zero when the statistics failed, and retries', async () => {
    const failing = { me: false, statistics: true }
    stubServer(failing)
    const queryClient = renderPage(element)

    await screen.findAllByRole('alert')
    await settled(queryClient)
    expect(screen.queryByRole('group', { name: card })).not.toBeInTheDocument()
    expect(document.body.textContent).not.toMatch(/\$|No .*(data|usage)/)
    for (const stat of screen.queryAllByRole('group')) expect(stat.textContent).not.toMatch(/^0/)

    failing.statistics = false
    for (const button of screen.getAllByRole('button', { name: 'Retry' })) {
      if (button.isConnected) await userEvent.click(button)
    }
    await waitFor(() => expect(screen.getByRole('group', { name: card })).toHaveTextContent('$12.50'))
  })

  it('keeps loaded data when only a refresh fails', async () => {
    const failing = { me: false, statistics: false }
    stubServer(failing)
    const queryClient = renderPage(element)
    await waitFor(() => expect(screen.getByRole('group', { name: card })).toHaveTextContent('$12.50'))
    await settled(queryClient)

    failing.statistics = true
    await act(() => queryClient.refetchQueries())
    await waitFor(() => expect(queryClient.getQueryCache().getAll().some((q) => q.state.error)).toBe(true))
    // The pages hear of it in a later task, queued before this one.
    await act(() => new Promise((resolve) => setTimeout(resolve, 0)))

    expect(screen.getByRole('group', { name: card })).toHaveTextContent('$12.50')
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('shows the account load error when /me failed', async () => {
    stubServer({ me: true, statistics: false })
    renderPage(element)

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('Failed to load your account.')
    expect(within(alert).getByRole('button', { name: 'Retry' })).toBeInTheDocument()
  })
})

describe('the parts of LLM Usage', () => {
  /** Fails the requests grouped by model (the breakdown), by hour (the chart) or both. */
  function failGroups(...groups: string[]) {
    stubServer({ me: false, statistics: false })
    const server = globalThis.fetch
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        if (groups.some((group) => String(input).includes(`group_by=${group}`))) {
          return { ok: false, status: 500, json: () => Promise.resolve({}) }
        }
        return server(input, init)
      }),
    )
  }

  it('keeps the chart when only the breakdown failed', async () => {
    failGroups('model')
    const queryClient = renderPage(<LLMUsagePage />)
    expect(await screen.findByText('Failed to load the usage.')).toBeInTheDocument()
    await settled(queryClient)
    expect(screen.getByRole('heading', { name: 'Usage over Time' })).toBeInTheDocument()
    expect(screen.queryByText('Failed to load the usage over time.')).not.toBeInTheDocument()
  })

  it('shows both errors when both requests failed', async () => {
    failGroups('model', 'hour')
    renderPage(<LLMUsagePage />)
    expect(await screen.findByText('Failed to load the usage over time.')).toBeInTheDocument()
    expect(screen.getByText('Failed to load the usage.')).toBeInTheDocument()
  })
})

describe('formatCost near zero', () => {
  it('shows no minus sign for an amount that rounds to zero', () => {
    expect(formatCost(-1e-9)).toBe('$0.00')
    expect(formatCost(-0)).toBe('$0.00')
    expect(formatCost(-0.5)).toBe('-$0.50')
  })
})
