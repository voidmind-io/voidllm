/** What the pages show when access, the connection or the data behind them changes. */
import { act, fireEvent, renderHook, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createElement, type ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useAddTeamMember, useRemoveTeamMember, useUpdateTeamMember } from '../../hooks/useTeamMembers'
import { useSetOrgMCPAccess, useSetTeamMCPAccess } from '../../hooks/useMCPAccess'
import { useDeleteMCPServer } from '../../hooks/useMCPServers'
import { useDeleteTeam, useUpdateTeam } from '../../hooks/useTeams'
import { flush, renderMCP, settled } from './testHarness'
import { loaded, mcpServer, orgAdmin, serve, type Backend, type Caller } from './testServer'

beforeEach(() => vi.restoreAllMocks())
afterEach(() => onlineManager.setOnline(true))

const member: Caller = { role: 'member', teams: [{ team_id: 'team-1', name: 'Alpha', role: 'member' }] }
const systemAdmin: Caller = { role: 'system_admin', systemAdmin: true }
const global = { scope: 'global', org_id: undefined }
const team = (id: string) => ({ scope: 'team', team_id: id })

const requests = (part: string) => vi.mocked(fetch).mock.calls.filter((c) => String(c[0]).includes(part))
const listKey = { queryKey: ['mcp-servers', 'manage'] }
const click = (name: string | RegExp) => userEvent.click(screen.getByRole('button', { name }))
const button = (name: string | RegExp) => screen.queryByRole('button', { name })
const row = (name: string) => screen.queryByRole('link', { name })

describe('the list after a failed or refused refetch', () => {
  it('drops the rows on 403 and does not bring them back', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { queryClient } = renderMCP('/mcp-servers')
    await screen.findByRole('link', { name: 'Docs MCP' })
    backend.listStatus = 403
    await act(() => queryClient.refetchQueries(listKey))
    expect(await screen.findByText('The list of MCP servers is not available to you.')).toBeInTheDocument()
    expect(row('Docs MCP')).toBeNull()
    backend.listStatus = 500
    await act(() => queryClient.refetchQueries(listKey))
    await flush()
    expect(row('Docs MCP')).toBeNull()
    backend.listStatus = undefined
    await click('Retry')
    expect(await screen.findByRole('link', { name: 'Docs MCP' })).toBeInTheDocument()
  })

  it('keeps the rows on another failure, says so and retries', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { queryClient } = renderMCP('/mcp-servers')
    await screen.findByRole('link', { name: 'Docs MCP' })
    backend.listStatus = 500
    await act(() => queryClient.refetchQueries(listKey))
    expect(await screen.findByText(/may be out of date/i)).toBeInTheDocument()
    expect(row('Docs MCP')).toBeInTheDocument()
    backend.listStatus = undefined
    await click('Retry')
    await waitFor(() => expect(screen.queryByText(/may be out of date/i)).toBeNull())
  })

  it.each<[string, Caller]>([
    ['the organization role', member],
    ['a team role', { role: 'member', teams: [] }],
  ])('loads again after %s changed, without the former rows', async (_, after) => {
    const backend = serve({
      caller: after.teams?.length ? orgAdmin : member,
      servers: [mcpServer({ name: 'Alpha MCP', ...team('team-1') })],
    })
    const { queryClient } = renderMCP('/mcp-servers')
    await screen.findByRole('link', { name: 'Alpha MCP' })
    let release = () => {}
    backend.hold = (_method, url) =>
      url.includes('view=manage') ? new Promise<void>((resolve) => (release = resolve)) : undefined
    backend.caller = after.teams?.length ? { role: 'member', teams: [] } : after
    await act(() => queryClient.refetchQueries({ queryKey: ['me'] }))
    await waitFor(() => expect(requests('view=manage')).toHaveLength(2))
    expect(row('Alpha MCP')).toBeNull()
    await act(async () => release())
    expect(await screen.findByText('No MCP servers configured')).toBeInTheDocument()
  })
})

describe('offline', () => {
  it.each(['/me', 'the list'])('claims neither no servers nor zero while %s waits', async (waiting) => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    if (waiting === '/me') onlineManager.setOnline(false)
    // Lost once /me has answered, before the list is asked for.
    else backend.hold = (_m, url) => (url.endsWith('/me') ? void onlineManager.setOnline(false) : undefined)
    renderMCP('/mcp-servers')
    expect(await screen.findByText(/you appear to be offline/i)).toBeInTheDocument()
    expect(screen.queryByText('No MCP servers configured')).toBeNull()
    expect(within(screen.getByRole('group', { name: 'Total Servers' })).queryByText('0')).toBeNull()
    act(() => onlineManager.setOnline(true))
    expect(await screen.findByRole('link', { name: 'Docs MCP' })).toBeInTheDocument()
  })

  it('sends a delete from the list at once', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP('/mcp-servers')
    await userEvent.click(await screen.findByTitle('Delete server'))
    act(() => onlineManager.setOnline(false))
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(backend.writes.map((w) => w.method)).toEqual(['DELETE']))
  })
})

describe('what a change refreshes', () => {
  it('reads the tools again after deactivate and activate', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP('/mcp-servers/s1')
    await screen.findByText('search')
    const toggle = () => screen.getByRole('switch', { name: 'Toggle Docs MCP active' })
    await userEvent.click(toggle())
    await waitFor(() => expect(requests('/s1/tools')).toHaveLength(2))
    await waitFor(() => expect(toggle()).toBeEnabled())
    await userEvent.click(toggle())
    await waitFor(() => expect(requests('/s1/tools')).toHaveLength(3))
  })

  async function mutate<T>(hook: () => { mutateAsync: (input: T) => Promise<unknown> }, input: T) {
    serve({ caller: orgAdmin, servers: [mcpServer()] })
    const client = new QueryClient()
    const spy = vi.spyOn(client, 'invalidateQueries')
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children)
    const { result } = renderHook(hook, { wrapper })
    await act(async () => {
      await result.current.mutateAsync(input)
    })
    return spy.mock.calls.map((c) => c[0]?.queryKey?.join('/'))
  }

  it('reads the tools again after a delete', async () => {
    expect(await mutate(() => useDeleteMCPServer(), 's1')).toContain('mcp-server-tools/s1')
  })

  it.each([
    ['organization', () => useSetOrgMCPAccess()],
    ['team', () => useSetTeamMCPAccess()],
  ])('refreshes tools and sign-in status after %s access changed', async (_, hook) => {
    const keys = await mutate(hook, { orgId: 'org-1', teamId: 'team-1', servers: ['s1'] })
    expect(keys).toEqual(expect.arrayContaining(['mcp-server-tools', 'mcp-oauth-connection']))
  })

  it('refreshes the list and the team names after a team was deleted', async () => {
    const keys = await mutate(() => useDeleteTeam('org-1'), 'team-1')
    expect(keys).toEqual(expect.arrayContaining(['mcp-servers', 'teams/org-1', 'me', 'mcp-server-tools']))
  })

  const viewerKeys = ['me', 'mcp-servers', 'mcp-server-tools', 'mcp-oauth-connection']

  it('refreshes what the viewer sees after a member was added', async () => {
    const keys = await mutate(() => useAddTeamMember('org-1', 'team-1'), { user_id: 'u', role: 'member' })
    expect(keys).toEqual(expect.arrayContaining(viewerKeys))
  })

  it('refreshes it after a member was removed', async () => {
    const keys = await mutate(() => useRemoveTeamMember('org-1', 'team-1'), 'm1')
    expect(keys).toEqual(expect.arrayContaining(viewerKeys))
  })

  it('refreshes it after a team role changed', async () => {
    const keys = await mutate(() => useUpdateTeamMember('org-1', 'team-1'), { membershipId: 'm1', role: 'member' })
    expect(keys).toEqual(expect.arrayContaining(viewerKeys))
  })

  it('refreshes them after a rename, and not after another team setting', async () => {
    const renamed = await mutate(() => useUpdateTeam('org-1', 'team-1'), { name: 'Gamma' })
    expect(renamed).toEqual(expect.arrayContaining(['mcp-servers', 'teams/org-1', 'me']))
    const limited = await mutate(() => useUpdateTeam('org-1', 'team-1'), { requests_per_day: 1 })
    expect(limited).not.toContain('mcp-servers')
  })
})

describe('tools that need a connected account', () => {
  const server = (over = {}) => mcpServer({ auth_type: 'oauth_user', ...over })
  const unavailable = /connecting one is not available to you/i

  it('says to connect first where Connect is offered, without Refresh', async () => {
    serve({ caller: orgAdmin, servers: [server()], toolsNeedAccount: true })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText(/connect your account under sign-in first/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Connect' })).toBeEnabled()
    expect(button(/refresh tools/i)).toBeNull()
    expect(screen.queryByText(/could not be loaded/i)).toBeNull()
  })

  it.each<[string, Parameters<typeof serve>[0]]>([
    ['a member of another team, by the bound key', { caller: { ...member, keyTeam: 'team-2' }, servers: [server(team('team-1'))] }],
    ['an unlicensed shared server', { caller: orgAdmin, servers: [server()], noPro: true }],
  ])('offers neither Connect advice nor Refresh to %s', async (_, backend) => {
    serve({ ...backend, toolsNeedAccount: true })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText(unavailable)).toBeInTheDocument()
    expect(screen.queryByText(/connect your account under/i)).toBeNull()
    expect(button(/refresh tools/i)).toBeNull()
  })
})

describe('the Code Mode flag', () => {
  const needs = 'Tool list needs Code Mode'

  it('does not hold back the stored tools of an inactive server', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer({ is_active: false })], codeModeOff: true })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText('search')).toBeInTheDocument()
    expect(screen.queryByText(needs)).toBeNull()
    expect(button(/refresh tools/i)).toBeNull()
  })

  it('claims Code Mode is needed only when the tool request says so', async () => {
    serve({
      caller: orgAdmin,
      servers: [mcpServer()],
      flagFails: true,
      toolsStatus: 503,
      toolsCode: 'code_mode_disabled',
    })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText(needs)).toBeInTheDocument()
  })

  it('loads the tools when the flag cannot be read', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer()], flagFails: true })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText('search')).toBeInTheDocument()
    expect(screen.queryByText(needs)).toBeNull()
  })
})

describe('health of servers the API does not report', () => {
  it('says not checked and counts them neither way', async () => {
    serve({
      caller: orgAdmin,
      servers: [mcpServer({ name: 'Probed' }), mcpServer({ id: 's2', name: 'Left out' })],
      health: [{ server_id: 's1', status: 'healthy' }],
    })
    renderMCP('/mcp-servers')
    const left = (await screen.findByRole('link', { name: 'Left out' })).closest('tr') as HTMLElement
    expect(await within(left).findByText('Not checked')).toBeInTheDocument()
    expect(screen.queryByText('...')).toBeNull()
    expect(screen.queryByText('Unhealthy')).toBeNull()
    expect(within(screen.getByRole('group', { name: 'Healthy' })).getByText('1')).toBeInTheDocument()
  })
})

describe('team names page by page', () => {
  const teams = Array.from({ length: 25 }, (_, i) => ({ id: `t${i}`, name: `Team ${i}` }))
  const servers = [
    mcpServer({ id: 'a', name: 'First', ...team('t0') }),
    mcpServer({ id: 'b', name: 'Last', ...team('t24') }),
  ]

  it('keeps the names read before a page fails', async () => {
    serve({ caller: orgAdmin, servers, teams, teamPage: 1, teamPagesFail: true })
    renderMCP('/mcp-servers')
    expect(await screen.findByText('Team: Team 0')).toBeInTheDocument()
    expect(screen.getByText('Team (name unavailable)')).toBeInTheDocument()
  })

  it('stops after twenty pages', async () => {
    serve({ caller: orgAdmin, servers, teams, teamPage: 1 })
    renderMCP('/mcp-servers')
    expect(await screen.findByText('Team: Team 0')).toBeInTheDocument()
    expect(requests('/orgs/org-1/teams?')).toHaveLength(20)
  })
})

describe('the way back to the filtered list', () => {
  const servers = [mcpServer({ name: 'Org MCP' }), mcpServer({ id: 'g1', name: 'Global MCP', ...global })]
  const back = () => screen.getByRole('link', { name: /mcp servers/i })
  const filtered = '/mcp-servers?scope=org'

  async function openFromFilter(caller: Caller = orgAdmin) {
    const backend = serve({ caller, servers: [...servers] })
    const view = renderMCP(filtered)
    await userEvent.click(await screen.findByRole('link', { name: 'Org MCP' }))
    await screen.findByRole('navigation', { name: 'Server sections' })
    return { backend, ...view }
  }

  it('is kept by the back link and after a delete', async () => {
    const { router } = await openFromFilter()
    expect(back()).toHaveAttribute('href', filtered)
    await click(/^delete$/i)
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(router.state.location.search).toBe('?scope=org'))
    expect(router.state.location.pathname).toBe('/mcp-servers')
  })

  it('is kept by the unavailable page', async () => {
    const { backend, queryClient } = await openFromFilter()
    backend.getStatus = 404
    await act(() => queryClient.refetchQueries({ queryKey: ['mcp-servers', 'detail'] }))
    await screen.findByText(/mcp server not found/i)
    expect(back()).toHaveAttribute('href', filtered)
  })

  it('is kept by the create page and its Cancel', async () => {
    serve({ caller: orgAdmin, servers })
    const { router } = renderMCP(filtered)
    await userEvent.click(await screen.findByRole('button', { name: /add server/i }))
    await loaded()
    expect(back()).toHaveAttribute('href', filtered)
    await click('Cancel')
    expect(router.state.location.search).toBe('?scope=org')
  })

  it('is the whole list on a direct visit', async () => {
    serve({ caller: systemAdmin, servers })
    renderMCP('/mcp-servers/s1')
    await loaded()
    expect(back()).toHaveAttribute('href', '/mcp-servers')
  })
})

describe('the URL column', () => {
  it('is cut off on screen and keeps the whole address for tooltip and screen readers', async () => {
    const url = 'https://mcp.internal.example.com/servers/docs'
    serve({ caller: orgAdmin, servers: [mcpServer({ url })] })
    renderMCP('/mcp-servers')
    const cell = await screen.findByText(url)
    expect(cell).toHaveAttribute('title', url)
    expect(cell).toHaveClass('truncate', 'max-w-28')
  })
})

describe('trying again', () => {
  it.each([403, 404])('loads the server and /me again from the page a %i leads to', async (status) => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()], getStatus: status })
    renderMCP('/mcp-servers/s1')
    const again = await screen.findByRole('button', { name: 'Try again' })
    const asked = requests('/api/v1/me').length
    backend.getStatus = undefined
    await userEvent.click(again)
    expect(await loaded()).toHaveValue('Docs MCP')
    expect(requests('/api/v1/me').length).toBeGreaterThan(asked)
  })

  it('reads /me again with the list', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()], listStatus: 403 })
    renderMCP('/mcp-servers')
    const retry = await screen.findByRole('button', { name: 'Retry' })
    const me = () => requests('/api/v1/me').filter((c) => c[0] === '/api/v1/me')
    expect(me()).toHaveLength(1)
    backend.listStatus = undefined
    await userEvent.click(retry)
    await screen.findByRole('link', { name: 'Docs MCP' })
    expect(me()).toHaveLength(2)
  })
})

describe('actions and requests while offline', () => {
  it('sends activate, Code Mode, Refresh Tools and Test at once', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await settled(queryClient)
    act(() => onlineManager.setOnline(false))
    await click(/refresh tools/i)
    await click(/test connection/i)
    await userEvent.click(screen.getByRole('switch', { name: 'Toggle Docs MCP Code Mode' }))
    await userEvent.click(screen.getByRole('switch', { name: 'Toggle Docs MCP active' }))
    await waitFor(() =>
      expect(backend.writes.map((w) => w.url).sort()).toEqual([
        '/mcp-servers/s1',
        '/mcp-servers/s1/deactivate',
        '/mcp-servers/s1/refresh-tools',
        '/mcp-servers/s1/test',
      ]),
    )
  })

  /** The connection is lost once the server has been read, before anything else is asked. */
  function offlineAfterDetail(backend: Backend) {
    backend.hold = async (_m, url) => {
      if (!url.endsWith('/mcp-servers/s1')) return
      // /me is on its way by then and still answers.
      await flush()
      onlineManager.setOnline(false)
    }
  }

  it.each([
    ['the Code Mode flag', true],
    ['the tools', false],
  ])('shows an offline note while %s waits', async (_, active) => {
    offlineAfterDetail(serve({ caller: orgAdmin, servers: [mcpServer({ is_active: active })] }))
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText(/the tools load once the connection is back/i)).toBeInTheDocument()
    expect(screen.queryByLabelText('Loading tools')).toBeNull()
  })

  it('shows an offline note for a waiting sign-in status', async () => {
    offlineAfterDetail(serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'oauth_user' })] }))
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText('You appear to be offline.')).toBeInTheDocument()
    expect(screen.queryByText('Status unavailable')).toBeNull()
  })

  it('says that the rows may be out of date while their refetch waits', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { queryClient } = renderMCP('/mcp-servers')
    await settled(queryClient)
    act(() => onlineManager.setOnline(false))
    act(() => void queryClient.invalidateQueries(listKey))
    expect(await screen.findByText(/may be out of date/i)).toBeInTheDocument()
    expect(row('Docs MCP')).toBeInTheDocument()
  })
})

describe('the tools text after a 409 follows the sign-in', () => {
  const servers = [mcpServer({ auth_type: 'oauth_user' })]
  const neutral = 'Tools of this server are listed for each connected account.'
  const first = /^\s*connect your account under sign-in first/i

  it('claims nothing while the status loads', async () => {
    const backend = serve({ caller: orgAdmin, servers, toolsNeedAccount: true })
    backend.hold = (_m, url) => (url.endsWith('/oauth/connection') ? new Promise(() => {}) : undefined)
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText(neutral)).toBeInTheDocument()
    expect(screen.queryByText(first)).toBeNull()
    expect(screen.queryByText(/not available to you/i)).toBeNull()
  })

  it.each([
    [{ connection: 'refresh_failed' as const }, /reconnect your account under sign-in first/i],
    [{ connection: 'connected' as const }, /could not be loaded\. connect your account/i],
    [{ connectionFails: true }, /could not be loaded\. connect your account/i],
  ])('with %o', async (state, text) => {
    serve({ caller: orgAdmin, servers, toolsNeedAccount: true, ...state })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(screen.queryByText(first)).toBeNull()
  })

  it('offers no Refresh once the tools request says Code Mode is off', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer()], toolsStatus: 503, toolsCode: 'code_mode_disabled' })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await settled(queryClient)
    expect(screen.getByText('Tool list needs Code Mode')).toBeInTheDocument()
    expect(button(/refresh tools/i)).toBeNull()
  })
})

describe('the remembered scope', () => {
  const servers = [mcpServer(), mcpServer({ id: 'g1', name: 'Global MCP', ...global })]
  const KEY = 'voidllm_mcp_list_scope'
  const back = () => screen.getByRole('link', { name: /mcp servers/i })

  it.each([
    ['user-1', '/mcp-servers?scope=org'],
    ['somebody-else', '/mcp-servers'],
  ])('of %s leads back to %s', async (owner, href) => {
    serve({ caller: orgAdmin, servers })
    const { router } = renderMCP('/elsewhere')
    sessionStorage.setItem(KEY, JSON.stringify([owner, 'org']))
    await act(() => router.navigate('/mcp-servers/s1'))
    await loaded()
    expect(back()).toHaveAttribute('href', href)
  })

  it('drops an unknown value from the URL', async () => {
    serve({ caller: orgAdmin, servers })
    renderMCP('/mcp-servers?scope=nothing')
    await screen.findByRole('link', { name: 'Docs MCP' })
    await waitFor(() => expect(screen.getByTestId('search')).toHaveTextContent(/^$/))
  })

  it('survives the return of a sign-in', async () => {
    serve({ caller: orgAdmin, servers })
    const { router, queryClient } = renderMCP('/elsewhere')
    sessionStorage.setItem(KEY, JSON.stringify(['user-1', 'org']))
    await act(() => router.navigate('/mcp-servers?oauth=error&code=access_denied'))
    await settled(queryClient)
    await userEvent.click(screen.getByRole('link', { name: 'Docs MCP' }))
    await loaded()
    expect(back()).toHaveAttribute('href', '/mcp-servers?scope=org')
  })
})

describe('the read after a save', () => {
  it('does not bring back a server that was refused meanwhile', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await loaded()
    let release = () => {}
    backend.hold = (method) =>
      method === 'PATCH' ? new Promise<void>((resolve) => (release = resolve)) : undefined
    fireEvent.change(screen.getByRole('textbox', { name: /^name$/i }), { target: { value: 'Renamed' } })
    await click(/save changes/i)
    backend.getStatus = 404
    await act(() => queryClient.refetchQueries({ queryKey: ['mcp-servers', 'detail'] }))
    await screen.findByText(/mcp server not found/i)
    // The read that follows the save fails for another reason.
    backend.getStatus = 500
    await act(async () => release())
    await screen.findByText('MCP server updated')
    await settled(queryClient)
    expect(screen.getByText(/mcp server not found/i)).toBeInTheDocument()
    expect(screen.queryByRole('textbox')).toBeNull()
  })
})

describe('sign-in to a global server without a grant', () => {
  it('says that it is not available instead of an unknown status', async () => {
    serve({ caller: member, servers: [mcpServer({ auth_type: 'oauth_user', ...global })], noGrant: true })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText(/connecting an account to this server is not available to you/i)).toBeInTheDocument()
    expect(screen.queryByText('Status unavailable')).toBeNull()
  })
})
