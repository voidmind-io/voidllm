import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ConnectedAccountsSection } from '../../components/features/ConnectedAccountsSection'
import { ToastProvider } from '../../hooks/useToast'
import { renderMCP } from './testHarness'
import { mcpServer, orgAdmin, serve, type Caller } from './testServer'

beforeEach(() => vi.restoreAllMocks())

const alpha = (role: 'team_admin' | 'member') => [{ team_id: 'team-1', name: 'Alpha', role }]
const systemAdmin: Caller = { role: 'system_admin', systemAdmin: true }
const teamAdmin: Caller = { role: 'team_admin', teams: alpha('team_admin') }
const member: Caller = { role: 'member', teams: alpha('member') }

const global = { scope: 'global', org_id: undefined }
const team = (id: string) => ({ scope: 'team', team_id: id })

/** One active and one inactive server of every scope. */
const every = [
  mcpServer({ id: 'g1', name: 'Global on', ...global }),
  mcpServer({ id: 'g2', name: 'Global off', ...global, is_active: false }),
  mcpServer({ id: 'o1', name: 'Org on' }),
  mcpServer({ id: 'o2', name: 'Org off', is_active: false }),
  mcpServer({ id: 'a1', name: 'Alpha on', ...team('team-1') }),
  mcpServer({ id: 'a2', name: 'Alpha off', ...team('team-1'), is_active: false }),
  mcpServer({ id: 'b1', name: 'Beta on', ...team('team-2') }),
  mcpServer({ id: 'p1', name: 'Mine off', scope: 'user', owner_user_id: 'user-1', is_active: false }),
]

const listUrls = () =>
  vi
    .mocked(fetch)
    .mock.calls.filter((c) => (c[1]?.method ?? 'GET') === 'GET')
    .map((c) => String(c[0]))
    .filter((u) => /\/mcp-servers(\?|$)/.test(u) && !u.includes('/me/'))

const teamRequests = () =>
  vi.mocked(fetch).mock.calls.filter((c) => String(c[0]).includes('/orgs/org-1/teams'))

const rowOf = async (name: string) => (await screen.findByRole('link', { name })).closest('tr') as HTMLElement
const names = () =>
  screen
    .getAllByRole('row')
    .slice(1)
    .map((r) => within(r).queryAllByRole('link')[0]?.textContent)

describe('rows of the list by role', () => {
  const orgScopes = [
    ['Global on', 'Global', 'Active'],
    ['Org on', 'Organization', 'Active'],
    ['Alpha on', 'Team: Alpha', 'Active'],
  ]
  const mine = ['Mine off', 'Personal', 'Inactive']

  it.each<[string, Caller, string[][]]>([
    [
      'system admin',
      systemAdmin,
      [
        ...orgScopes,
        ['Global off', 'Global', 'Inactive'],
        ['Org off', 'Organization', 'Inactive'],
        ['Alpha off', 'Team: Alpha', 'Inactive'],
        ['Beta on', 'Team: Beta', 'Active'],
        mine,
      ],
    ],
    [
      'org admin',
      orgAdmin,
      [
        ...orgScopes,
        ['Org off', 'Organization', 'Inactive'],
        ['Alpha off', 'Team: Alpha', 'Inactive'],
        ['Beta on', 'Team: Beta', 'Active'],
        mine,
      ],
    ],
    ['team admin', teamAdmin, [...orgScopes, ['Alpha off', 'Team: Alpha', 'Inactive'], mine]],
    ['member', member, [...orgScopes, mine]],
  ])('%s sees scope and state of each server as text', async (_, caller, expected) => {
    serve({ caller, servers: every })
    renderMCP('/mcp-servers')
    await screen.findByRole('link', { name: 'Global on' })
    await waitFor(() => expect(names().sort()).toEqual(expected.map(([name]) => name).sort()))
    for (const [name, scope, state] of expected) {
      const row = await rowOf(name)
      await waitFor(() => expect(within(row).getByText(scope)).toBeInTheDocument())
      expect(within(row).getByText(state)).toBeInTheDocument()
    }
  })

  it('asks for the management view only', async () => {
    serve({ caller: orgAdmin, servers: every })
    renderMCP('/mcp-servers')
    await screen.findByRole('link', { name: 'Org on' })
    expect(listUrls()).toEqual(['/api/v1/orgs/org-1/mcp-servers?view=manage'])
  })

  it('asks for the global management view as a system admin without an organization', async () => {
    serve({ caller: { ...systemAdmin, noOrg: true }, servers: [every[0], every[1]] })
    renderMCP('/mcp-servers')
    await screen.findByRole('link', { name: 'Global off' })
    expect(listUrls()).toEqual(['/api/v1/mcp-servers?view=manage'])
    expect(teamRequests()).toHaveLength(0)
  })

  it('keeps a deactivated server in the list and can activate it again', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP('/mcp-servers')
    const state = async () => within(await rowOf('Docs MCP'))
    await userEvent.click((await state()).getByRole('switch', { name: 'Toggle Docs MCP active' }))
    expect(await screen.findByText('Inactive', { selector: 'td span' })).toBeInTheDocument()
    await userEvent.click((await state()).getByRole('switch', { name: 'Toggle Docs MCP active' }))
    expect(await screen.findByText('Active', { selector: 'td span' })).toBeInTheDocument()
  })
})

describe('team names', () => {
  const servers = [mcpServer({ id: 'b1', name: 'Beta on', ...team('team-2') })]

  it('reads every page of teams', async () => {
    serve({ caller: orgAdmin, servers, teamPage: 1 })
    renderMCP('/mcp-servers')
    expect(await screen.findByText('Team: Beta')).toBeInTheDocument()
    expect(teamRequests()).toHaveLength(2)
  })

  it.each([
    ['the team list fails', { teamsFail: true }],
    ['the team is not in the list', { teams: [] }],
  ])('shows a neutral label when %s', async (_, broken) => {
    serve({ caller: orgAdmin, servers, ...broken })
    renderMCP('/mcp-servers')
    expect(await screen.findByText('Team (name unavailable)')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Beta on' })).toBeInTheDocument()
    expect(screen.queryByText(/team-2/)).toBeNull()
    expect(screen.queryByRole('button', { name: /retry/i })).toBeNull()
  })

  it('does not read the team list for the teams of the caller', async () => {
    serve({ caller: member, servers: [mcpServer(team('team-1'))] })
    renderMCP('/mcp-servers')
    expect(await screen.findByText('Team: Alpha')).toBeInTheDocument()
    expect(teamRequests()).toHaveLength(0)
  })
})

describe('scope filter', () => {
  const combobox = () => screen.getByRole('combobox', { name: 'Scope' })
  const search = () => screen.getByTestId('search')
  async function choose(option: string) {
    await userEvent.click(combobox())
    await userEvent.click(screen.getByRole('option', { name: option }))
  }

  it('offers the scopes that occur, filters and keeps the choice in the URL', async () => {
    serve({ caller: orgAdmin, servers: [every[2], every[4], every[6]] })
    renderMCP('/mcp-servers')
    await screen.findByRole('link', { name: 'Org on' })
    await userEvent.click(combobox())
    expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual(['All', 'Organization', 'Team'])
    await userEvent.click(screen.getByRole('option', { name: 'Team' }))
    expect(names()).toEqual(['Alpha on', 'Beta on'])
    expect(search()).toHaveTextContent('?scope=team')
    await choose('All')
    expect(names()).toHaveLength(3)
    expect(search()).toHaveTextContent(/^$/)
  })

  it('starts with the scope of the URL', async () => {
    serve({ caller: orgAdmin, servers: every })
    renderMCP('/mcp-servers?scope=global')
    await screen.findByRole('link', { name: 'Global on' })
    expect(names()).toEqual(['Global on'])
  })

  it('is absent with a single scope, and an unknown value in the URL shows everything', async () => {
    serve({ caller: orgAdmin, servers: [every[2], every[3]] })
    renderMCP('/mcp-servers?scope=nothing')
    await screen.findByRole('link', { name: 'Org on' })
    expect(names()).toHaveLength(2)
    expect(screen.queryByRole('combobox', { name: 'Scope' })).toBeNull()
  })

  it('says that the scope is empty and resets it', async () => {
    serve({ caller: orgAdmin, servers: [every[2]] })
    renderMCP('/mcp-servers?scope=team')
    expect(await screen.findByText('No servers in this scope.')).toBeInTheDocument()
    expect(screen.queryByText('No MCP servers configured')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Show all scopes' }))
    expect(names()).toEqual(['Org on'])
    expect(search()).toHaveTextContent(/^$/)
  })

  it('keeps the link of a finished sign-in when the filter changes', async () => {
    serve({ caller: orgAdmin, servers: [every[0], every[2]] })
    renderMCP('/mcp-servers?oauth=error&code=access_denied&server=o1')
    await screen.findByRole('link', { name: 'Open Org on' })
    await choose('Global')
    expect(screen.getByRole('link', { name: 'Open Org on' })).toBeInTheDocument()
  })

  it('says that there are no servers at all, without a filter', async () => {
    serve({ caller: orgAdmin, servers: [] })
    renderMCP('/mcp-servers?scope=team')
    expect(await screen.findByText('No MCP servers configured')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Show all scopes' })).toBeNull()
  })

  it('offers a retry when the list cannot be loaded', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()], listStatus: 500 })
    renderMCP('/mcp-servers')
    const retry = await screen.findByRole('button', { name: /retry/i })
    expect(screen.queryByText('No MCP servers configured')).toBeNull()
    backend.listStatus = undefined
    await userEvent.click(retry)
    expect(await screen.findByRole('link', { name: 'Docs MCP' })).toBeInTheDocument()
  })
})

describe('tools of a server', () => {
  const notEnabled = /usually this means it is not enabled for your organization/i

  it.each([
    ['org admin', orgAdmin],
    ['member', member],
  ])('tells the %s that a global server without a grant is not enabled', async (_, caller) => {
    serve({ caller, servers: [mcpServer(global)], noGrant: true })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText(notEnabled)).toBeInTheDocument()
    expect(screen.queryByText(/could not be loaded/i)).toBeNull()
    expect(screen.queryByRole('button', { name: /refresh tools/i })).toBeNull()
  })

  it('shows them to a system admin without a grant', async () => {
    serve({ caller: systemAdmin, servers: [mcpServer(global)], noGrant: true })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText('search')).toBeInTheDocument()
    expect(screen.queryByText(notEnabled)).toBeNull()
  })

  it.each([
    [true, false],
    [false, true],
  ])('explains the stored list only for an inactive server (active: %s)', async (active, explained) => {
    serve({ caller: orgAdmin, servers: [mcpServer({ is_active: active })] })
    renderMCP('/mcp-servers/s1')
    await screen.findByText('search')
    expect(screen.queryByText(/this server is inactive\. the stored tool list/i) !== null).toBe(explained)
  })
})

describe('sign-in to a team server', () => {
  const servers = [mcpServer({ ...team('team-1'), auth_type: 'oauth_user' })]
  const refused = /connecting an account to this team server is not available to you/i

  const hint = 'To call this server, use an API key bound to its team.'
  /** A member of the team whose key is bound to another one. */
  const outsider: Caller = { ...member, keyTeam: 'team-2' }

  it.each([
    ['team admin', teamAdmin],
    ['member', member],
  ])('offers Connect to the %s, in the list and on the page', async (_, caller) => {
    serve({ caller, servers, toolsNeedAccount: true })
    renderMCP('/mcp-servers')
    expect(await screen.findByRole('button', { name: 'Connect' })).toBeInTheDocument()
    expect(screen.queryByText(refused)).toBeNull()
    await userEvent.click(screen.getByRole('link', { name: 'Docs MCP' }))
    await screen.findByRole('navigation', { name: 'Server sections' })
    expect(await screen.findByRole('button', { name: 'Connect' })).toBeInTheDocument()
    expect(await screen.findByText(/connect your account under sign-in first/i)).toBeInTheDocument()
    expect(screen.queryByText(refused)).toBeNull()
  })

  it('tells someone outside the team who can connect, in the list and on the page', async () => {
    serve({ caller: outsider, servers, toolsNeedAccount: true })
    renderMCP('/mcp-servers')
    const text =
      'Connecting an account to this team server is not available to you. Only members of the team and organization ' +
      'admins can do that; ask a team admin or an organization admin.'
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Connect' })).toBeNull()
    await userEvent.click(screen.getByRole('link', { name: 'Docs MCP' }))
    await screen.findByRole('navigation', { name: 'Server sections' })
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(await screen.findByText(/connecting one is not available to you/i)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Connect' })).toBeNull()
    expect(screen.queryByText(/status unavailable|could not be loaded/i)).toBeNull()
  })

  it('says once which key calls a connected team server, in the list and on the page', async () => {
    serve({ caller: member, servers, connection: 'connected' })
    renderMCP('/mcp-servers')
    expect(await screen.findAllByText(hint)).toHaveLength(1)
    await userEvent.click(screen.getByRole('link', { name: 'Docs MCP' }))
    await screen.findByRole('navigation', { name: 'Server sections' })
    expect(await screen.findAllByText(hint)).toHaveLength(1)
  })

  it.each(['not_connected', 'refresh_failed'] as const)('gives no key hint while %s', async (connection) => {
    serve({ caller: member, servers, connection })
    renderMCP('/mcp-servers/s1')
    await screen.findByRole('button', { name: /^(re)?connect$/i })
    expect(screen.queryByText(hint)).toBeNull()
  })

  it.each([
    ['organization', {}],
    ['global', global],
    ['personal', { scope: 'user', owner_user_id: 'user-1' }],
  ])('gives no key hint for a connected %s server', async (_, scope) => {
    serve({ caller: member, servers: [mcpServer({ ...scope, auth_type: 'oauth_user' })], connection: 'connected' })
    renderMCP('/mcp-servers/s1')
    await screen.findByRole('button', { name: 'Disconnect' })
    expect(screen.queryByText(hint)).toBeNull()
  })

  it('removes the own account from the profile after leaving the team', async () => {
    const backend = serve({ caller: { role: 'member', teams: [] }, servers, connection: 'connected' })
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ToastProvider>
          <ConnectedAccountsSection />
        </ToastProvider>
      </QueryClientProvider>,
    )
    await userEvent.click(await screen.findByRole('button', { name: 'Disconnect' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Disconnect' }))
    expect(await screen.findByText('Disconnected from Docs MCP')).toBeInTheDocument()
    expect(await screen.findByText('No connected accounts')).toBeInTheDocument()
    expect(backend.writes).toEqual([{ method: 'DELETE', url: '/mcp-servers/s1/oauth/connection', body: {} }])
  })

  it.each([
    ['org admin', orgAdmin],
    ['system admin', systemAdmin],
  ])('offers Connect to the %s', async (_, caller) => {
    serve({ caller, servers })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByRole('button', { name: 'Connect' })).toBeInTheDocument()
    expect(screen.queryByText(refused)).toBeNull()
  })
})
