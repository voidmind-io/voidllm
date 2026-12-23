import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import LLMUsagePage from './LLMUsagePage'
import { exportData } from '../../lib/export'

vi.mock('../../lib/export', () => ({ exportData: vi.fn() }))

// Recharts draws nothing without a layout, so the chart is replaced by its data.
vi.mock('../../components/ui/charts/AreaChart', () => ({
  AreaChart: ({ data }: { data: unknown }) => <output data-testid="trend">{JSON.stringify(data)}</output>,
}))

function row(overrides: Record<string, unknown>) {
  return {
    group_key: 'gpt-4o',
    total_requests: 10,
    prompt_tokens: 1000,
    completion_tokens: 200,
    total_tokens: 1200,
    cost_estimate: 0.5,
    avg_duration_ms: 100,
    cached_read_tokens: 250,
    cache_write_tokens: 40,
    ...overrides,
  }
}

function stubFetch(data: unknown[], role = 'org_admin') {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      const body = url.includes('/api/v1/me')
        ? { id: 'u1', email: 'a@b.c', display_name: 'A', role, org_id: 'org-1', is_system_admin: false }
        : { org_id: 'org-1', from: '', to: '', group_by: 'model', data }
      return { ok: true, status: 200, json: () => Promise.resolve(body) }
    }),
  )
}

function renderPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <LLMUsagePage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('LLMUsagePage cache columns', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.mocked(exportData).mockClear()
  })

  it('renders cache column headers', async () => {
    stubFetch([row({})])
    renderPage()
    expect(await screen.findByText('Cached Read Tokens')).toBeInTheDocument()
    expect(screen.getByText('Cache Write Tokens')).toBeInTheDocument()
  })

  it('shows the cache hit rate', async () => {
    stubFetch([row({})])
    renderPage()
    const card = await screen.findByRole('group', { name: 'Cache Hit Rate' })
    await waitFor(() => expect(card).toHaveTextContent('25.0%'))
  })

  it('shows a hyphen when there are no prompt tokens', async () => {
    stubFetch([row({ prompt_tokens: 0, total_tokens: 200, cached_read_tokens: 0, cache_write_tokens: 0 })])
    renderPage()
    const card = await screen.findByRole('group', { name: 'Cache Hit Rate' })
    await screen.findAllByText('gpt-4o')
    expect(card).toHaveTextContent('-')
    expect(card).not.toHaveTextContent('%')
  })

  it('includes cache fields in export headers', async () => {
    stubFetch([row({})])
    renderPage()
    await screen.findAllByText('gpt-4o')
    const csv = screen.getByRole('button', { name: /csv/i })
    await waitFor(() => expect(csv).toBeEnabled())
    await userEvent.click(csv)
    const headers = vi.mocked(exportData).mock.calls[0][1]
    const keys = headers.map((h) => h.key)
    expect(keys).toContain('cached_read_tokens')
    expect(keys).toContain('cache_write_tokens')
  })
})

describe('LLMUsagePage role-aware data', () => {
  it('uses /usage/me and never the org endpoint for members', async () => {
    stubFetch([row({})], 'member')
    renderPage()
    expect(await screen.findByText('Your usage')).toBeInTheDocument()
    await screen.findAllByText('gpt-4o')
    const urls = vi.mocked(fetch).mock.calls.map((c) => String(c[0]))
    expect(urls.some((u) => u.includes('/usage/me'))).toBe(true)
    expect(urls.some((u) => /\/orgs\/org-1\/usage/.test(u))).toBe(false)
  })

  it('uses the org endpoint for org admins', async () => {
    stubFetch([row({})], 'org_admin')
    renderPage()
    await screen.findAllByText('gpt-4o')
    const urls = vi.mocked(fetch).mock.calls.map((c) => String(c[0]))
    expect(urls.some((u) => /\/orgs\/org-1\/usage/.test(u))).toBe(true)
    expect(urls.some((u) => u.includes('/usage/me'))).toBe(false)
  })
})

describe('LLMUsagePage trend grouping', () => {
  it('requests hours for 24h and days for 7d', async () => {
    stubFetch([])
    renderPage()
    const requested = (groupBy: string, spanHours: number) =>
      vi.mocked(fetch).mock.calls.some((c) => {
        const url = new URL(String(c[0]), 'http://localhost')
        const from = Date.parse(url.searchParams.get('from') ?? '')
        const to = Date.parse(url.searchParams.get('to') ?? '')
        return url.searchParams.get('group_by') === groupBy && to - from === spanHours * 3_600_000
      })

    await waitFor(() => expect(requested('hour', 24)).toBe(true))
    expect(requested('day', 24)).toBe(false)

    await userEvent.click(screen.getByRole('button', { name: '7d' }))
    await waitFor(() => expect(requested('day', 168)).toBe(true))
    expect(requested('hour', 168)).toBe(false)
  })
})

describe('LLMUsagePage trend chart', () => {
  afterEach(() => {
    vi.unstubAllEnvs()
  })

  it('draws the trend answer over the window the API queried', async () => {
    vi.stubEnv('TZ', 'UTC')
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        const hourly = url.includes('group_by=hour')
        const body = url.includes('/api/v1/me')
          ? { id: 'u1', role: 'org_admin', org_id: 'org-1', is_system_admin: false }
          : {
              org_id: 'org-1',
              // Ends just before a full hour, long before the answer arrives.
              from: '2026-03-09T10:59:59Z',
              to: '2026-03-10T10:59:59Z',
              group_by: hourly ? 'hour' : 'model',
              data: [
                hourly
                  ? row({ group_key: '2026-03-10T08:00:00Z', total_requests: 77 })
                  : row({ total_requests: 10 }),
              ],
            }
        return { ok: true, status: 200, json: () => Promise.resolve(body) }
      }),
    )
    renderPage()

    await waitFor(() => expect(screen.getByTestId('trend')).toHaveTextContent('77'))
    const points: { tooltipLabel: string; value: number }[] = JSON.parse(
      screen.getByTestId('trend').textContent ?? '',
    )
    expect(points).toHaveLength(25)
    expect(points[0].tooltipLabel).toBe('2026-03-09 10:00')
    expect(points[24].tooltipLabel).toBe('2026-03-10 10:00')
    expect(points.filter((p) => p.value !== 0).map((p) => p.value)).toEqual([77])
  })
})
