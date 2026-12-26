import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ReactElement } from 'react'
import { describe, it, expect, vi, afterEach } from 'vitest'
import CostReportsPage from './CostReportsPage'
import DashboardPage from './DashboardPage'
import LLMUsagePage from './usage/LLMUsagePage'
import UsageOverviewPage from './usage/UsageOverviewPage'
import { ToastProvider } from '../hooks/useToast'

interface PageCase {
  name: string
  element: ReactElement
  /** The stat card holding a cost of 12.5. */
  card: string
  role: string
}

const pages: PageCase[] = [
  { name: 'Cost Reports', element: <CostReportsPage />, card: 'Total Cost', role: 'org_admin' },
  { name: 'LLM Usage', element: <LLMUsagePage />, card: 'Est. Cost', role: 'member' },
  { name: 'Usage Overview', element: <UsageOverviewPage />, card: 'Cost 24h', role: 'team_admin' },
  { name: 'Dashboard', element: <DashboardPage />, card: 'Est. Cost (24h)', role: 'member' },
]

const usageRow = {
  group_key: 'gpt-4o',
  total_requests: 5,
  prompt_tokens: 1000,
  completion_tokens: 200,
  total_tokens: 1200,
  cost_estimate: 12.5,
  cache_savings: 0.25,
  avg_duration_ms: 100,
}

/** Serves the pages; `me` holds /me back until the test releases it. */
function stubServer(role: string, currency: string, me: Promise<void> = Promise.resolve()) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      let body: unknown = { data: [] }
      if (/\/api\/v1\/me$/.test(url)) {
        await me
        body = { id: 'u1', email: 'a@b.c', display_name: 'A', role, org_id: 'org-1', is_system_admin: false, currency }
      } else if (url.includes('/license')) {
        body = { edition: 'enterprise', valid: true, features: ['cost_reports'] }
      } else if (url.includes('/dashboard/stats')) {
        body = { scope: 'user', active_keys: 1, requests_24h: 5, tokens_24h: 1200, cost_estimate_24h: 12.5 }
      } else if (url.includes('/budgets/status')) {
        body = { currency, cost_enforced: true, unpriced_models: [], budgets: [], warnings: [] }
      } else if (url.includes('/mcp')) {
        body = { data: [] }
      } else if (url.includes('/usage')) {
        body = { org_id: 'org-1', from: '', to: '', group_by: 'model', data: [usageRow] }
      }
      return { ok: true, status: 200, json: () => Promise.resolve(body) }
    }),
  )
}

function renderPage(element: ReactElement) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <MemoryRouter>{element}</MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  )
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe.each(pages)('cost currency on $name', ({ element, card, role }) => {
  it.each([
    ['EUR', '\u20ac12.50'],
    ['USD', '$12.50'],
    ['JPY', '\u00a512.50'],
    ['XYZ', 'XYZ\u00a012.50'],
    ['', '$12.50'],
  ])('shows %s amounts', async (currency, expected) => {
    stubServer(role, currency)
    renderPage(element)
    const stat = await screen.findByRole('group', { name: card })
    await waitFor(() => expect(stat.textContent).toContain(expected))
    if (currency !== 'USD' && currency !== '') expect(document.body.textContent).not.toContain('$')
  })

  it('shows no amount in any currency before /me has answered', async () => {
    let release = () => {}
    stubServer(role, 'EUR', new Promise<void>((resolve) => (release = resolve)))
    renderPage(element)
    const stat = await screen.findByRole('group', { name: card })
    // The dashboard gets its figure without /me, so wait for it to be there.
    if (card === 'Est. Cost (24h)') {
      const requests = screen.getByRole('group', { name: 'Requests (24h)' })
      await waitFor(() => expect(within(requests).getByText('5')).toBeInTheDocument())
    }
    expect(within(stat).getByText('...')).toBeInTheDocument()
    expect(document.body.textContent).not.toMatch(/[$\u20ac]/)

    release()
    await waitFor(() => expect(screen.getByRole('group', { name: card }).textContent).toContain('\u20ac12.50'))
  })
})

describe.each([
  ['Cost Reports', <CostReportsPage />, 'org_admin'],
  ['LLM Usage', <LLMUsagePage />, 'member'],
])('cost exports on %s', (_name, element, role) => {
  it.each(['CSV', 'JSON'])('writes plain numbers without a currency sign to %s', async (format) => {
    const blobs: Blob[] = []
    vi.stubGlobal(
      'URL',
      class extends URL {
        static createObjectURL(blob: Blob) {
          blobs.push(blob)
          return 'blob:test'
        }
        static revokeObjectURL() {}
      },
    )
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    stubServer(role, 'EUR')
    renderPage(element)

    const button = await screen.findByRole('button', { name: format })
    await waitFor(() => expect(button).toBeEnabled())
    await userEvent.click(button)

    const text = await blobs[0].text()
    expect(text).toContain('12.5')
    expect(text).not.toMatch(/[$\u20ac]|USD/)
  })
})
