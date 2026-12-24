/** The MCP server list and the privacy statistics read the team names from one cache. */
import { render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { PIIStatsSection } from '../../components/features/privacy/PIIStatsSection'
import { renderMCP } from './testHarness'
import { mcpServer, orgAdmin, serve } from './testServer'

beforeEach(() => vi.restoreAllMocks())

/** The mocked MCP API, and replacement statistics grouped by team. */
function serveBoth() {
  serve({ caller: orgAdmin, servers: [mcpServer({ scope: 'team', team_id: 'team-2' })] })
  const api = fetch
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (!String(input).includes('/pii/stats')) return api(input, init)
      const byTeam = String(input).includes('group_by=team')
      const stats = {
        from: '2026-01-01T00:00:00Z',
        to: '2026-01-02T00:00:00Z',
        total: 3,
        totals: [{ key: byTeam ? 'team-2' : 'email', count: 3 }],
        daily: [],
      }
      return { ok: true, status: 200, json: () => Promise.resolve(stats) }
    }),
  )
}

const newClient = () => new QueryClient({ defaultOptions: { queries: { retry: false } } })

function renderStatistics(client: QueryClient) {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <PIIStatsSection scope="org" id="org-1" onUnavailable={() => {}} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('team names shared between pages', () => {
  it('names the team in the server list after the statistics were open', async () => {
    serveBoth()
    const client = newClient()
    const statistics = renderStatistics(client)
    expect(await screen.findByText('Beta')).toBeInTheDocument()
    statistics.unmount()
    renderMCP('/mcp-servers', client)
    expect(await screen.findByText('Team: Beta')).toBeInTheDocument()
  })

  it('names the team in the statistics after the server list was open', async () => {
    serveBoth()
    const client = newClient()
    const list = renderMCP('/mcp-servers', client)
    expect(await screen.findByText('Team: Beta')).toBeInTheDocument()
    list.unmount()
    renderStatistics(client)
    expect(await screen.findByText('Beta')).toBeInTheDocument()
  })
})
