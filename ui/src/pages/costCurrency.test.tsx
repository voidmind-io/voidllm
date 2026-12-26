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

/** Serves the pages. `me` holds /me back; while `meFails` says so it answers with a server error. */
function stubServer(
  role: string,
  meFails: () => boolean = () => false,
  me: Promise<void> = Promise.resolve(),
) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      let body: unknown = { data: [] }
      if (/\/api\/v1\/me$/.test(url)) {
        await me
        if (meFails()) return { ok: false, status: 500, json: () => Promise.resolve({}) }
        body = { id: 'u1', email: 'a@b.c', display_name: 'A', role, org_id: 'org-1', is_system_admin: false }
      } else if (url.includes('/license')) {
        body = { edition: 'enterprise', valid: true, features: ['cost_reports'] }
      } else if (url.includes('/dashboard/stats')) {
        body = { scope: 'user', active_keys: 1, requests_24h: 5, tokens_24h: 1200, cost_estimate_24h: 12.5 }
      } else if (url.includes('/budgets/status')) {
        body = { cost_enforced: true, unpriced_models: [], budgets: [], warnings: [] }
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
  render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <MemoryRouter>{element}</MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  )
  return queryClient
}

/** The table rows naming the model, one per table. */
async function findModelRows(tables: number): Promise<HTMLElement[]> {
  let rows: HTMLElement[] = []
  await waitFor(() => {
    rows = screen.queryAllByRole('row').filter((tr) => within(tr).queryByText('gpt-4o') !== null)
    expect(rows).toHaveLength(tables)
  })
  return rows
}

/** The texts of a row's cells under the given column headers. */
function cells(row: HTMLElement, headers: string[]): (string | null)[] {
  const table = row.closest('table')
  if (!table) throw new Error('row outside a table')
  const names = within(table).getAllByRole('columnheader').map((th) => th.textContent)
  const all = within(row).getAllByRole('cell')
  return headers.map((h) => all[names.indexOf(h)]?.textContent ?? null)
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe.each(pages)('cost amounts on $name', ({ element, card, role }) => {
  it('shows dollars', async () => {
    stubServer(role)
    renderPage(element)
    const stat = await screen.findByRole('group', { name: card })
    await waitFor(() => expect(stat.textContent).toContain('$12.50'))
  })
})

describe('cost amounts beside the main card', () => {
  it('shows averages, cache savings and table amounts on Cost Reports', async () => {
    stubServer('org_admin')
    renderPage(<CostReportsPage />)
    const [model, day] = await findModelRows(2)
    await waitFor(() =>
      expect(cells(model, ['Total Cost', 'Avg Cost / Request', 'Cache Savings'])).toEqual([
        '$12.50',
        '$2.50',
        '$0.25',
      ]),
    )
    expect(cells(day, ['Cost', 'Avg Cost / Request'])).toEqual(['$12.50', '$2.50'])
    // 12.5 over the 30 days of the default range.
    expect(screen.getByRole('group', { name: 'Avg Cost / Day' })).toHaveTextContent('$0.4167')
    expect(screen.getByRole('group', { name: 'Est. Cache Savings' })).toHaveTextContent('$0.25')
  })

  it('shows the table amount on LLM Usage', async () => {
    stubServer('member')
    renderPage(<LLMUsagePage />)
    const [row] = await findModelRows(1)
    await waitFor(() => expect(cells(row, ['Cost'])).toEqual(['$12.50']))
  })
})

describe('failed /me', () => {
  it('keeps the dashboard amount visible in dollars', async () => {
    stubServer('member', () => true)
    const queryClient = renderPage(<DashboardPage />)
    await waitFor(() => expect(queryClient.getQueryState(['me'])?.status).toBe('error'))
    const stat = screen.getByRole('group', { name: 'Est. Cost (24h)' })
    await waitFor(() => expect(within(stat).getByText('$12.50')).toBeInTheDocument())
  })
})

describe('Cost Reports without /me', () => {
  const figures = ['Total Cost', 'Avg Cost / Day', 'Est. Cache Savings']

  it('shows no amount while /me is slow', async () => {
    let release = () => {}
    stubServer('org_admin', () => false, new Promise<void>((resolve) => (release = resolve)))
    renderPage(<CostReportsPage />)
    await screen.findByRole('group', { name: 'Total Cost' })
    for (const name of figures) expect(screen.getByRole('group', { name })).not.toHaveTextContent('$')
    expect(screen.queryByText(/No .*cost data/)).not.toBeInTheDocument()

    release()
    await waitFor(() => expect(screen.getByRole('group', { name: 'Total Cost' })).toHaveTextContent('$12.50'))
  })

  it('shows a load error with retry, and no amount, when /me failed', async () => {
    let failing = true
    stubServer('org_admin', () => failing)
    renderPage(<CostReportsPage />)
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('Failed to load your account.')
    expect(document.body.textContent).not.toContain('$')

    failing = false
    await userEvent.click(within(alert).getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(screen.getByRole('group', { name: 'Total Cost' })).toHaveTextContent('$12.50'))
  })
})

type ExportRow = Record<string, unknown>

describe.each([
  {
    name: 'Cost Reports',
    element: <CostReportsPage />,
    role: 'org_admin',
    amounts: { cost_estimate: 12.5, avg_cost_per_request: 2.5, cache_savings: 0.25 },
  },
  { name: 'LLM Usage', element: <LLMUsagePage />, role: 'member', amounts: { cost_estimate: 12.5 } },
])('cost exports on $name', ({ element, role, amounts }) => {
  async function download(format: 'CSV' | 'JSON'): Promise<string> {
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
    stubServer(role)
    renderPage(element)

    const button = await screen.findByRole('button', { name: format })
    await waitFor(() => expect(button).toBeEnabled())
    await userEvent.click(button)

    const text = await blobs[0].text()
    expect(text).not.toMatch(/\$|USD/)
    return text
  }

  it('writes amounts as numbers to JSON', async () => {
    const rows = JSON.parse(await download('JSON')) as ExportRow[]
    expect(rows).toHaveLength(1)
    expect(rows[0]).toMatchObject(amounts)
  })

  it('writes bare amounts to CSV', async () => {
    const cellsOfRow = (await download('CSV')).split('\n')[1].split(',')
    expect(cellsOfRow).toEqual(expect.arrayContaining(Object.values(amounts).map(String)))
  })
})
