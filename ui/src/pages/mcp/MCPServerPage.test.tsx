import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { onlineManager } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mcpServerQueryKey } from '../../hooks/useMCPServers'
import { flush, renderMCP, settled } from './testHarness'
import {
  loaded,
  mcpServer,
  nameBox,
  orgAdmin,
  question,
  saveButton,
  serve,
  urlBox,
  box,
  type Caller,
} from './testServer'

beforeEach(() => vi.restoreAllMocks())
afterEach(() => onlineManager.setOnline(true))

const type = (el: HTMLElement, value: string) => fireEvent.change(el, { target: { value } })
const tab = (name: RegExp) => userEvent.click(screen.getByRole('tab', { name }))
const click = (name: string | RegExp) => userEvent.click(screen.getByRole('button', { name }))
const button = (name: string | RegExp) => screen.queryByRole('button', { name })
const toggle = (what: 'active' | 'Code Mode') => screen.getByRole('switch', { name: `Toggle Docs MCP ${what}` })

// ---------------------------------------------------------------------------
// Permission matrix
// ---------------------------------------------------------------------------

const alpha = (role: 'team_admin' | 'member') => [{ team_id: 'team-1', name: 'Alpha', role }]
const callers: Record<string, Caller> = {
  system_admin: { role: 'system_admin', systemAdmin: true },
  org_admin: orgAdmin,
  team_admin: { role: 'team_admin', teams: alpha('team_admin') },
  other_team_admin: { role: 'team_admin', teams: [{ team_id: 'team-2', name: 'Beta', role: 'team_admin' }] },
  member: { role: 'member', teams: alpha('member') },
  member_without_personal: { role: 'member', personal: false, teams: alpha('member') },
}

const scopes = {
  global: { scope: 'global', org_id: undefined },
  org: { scope: 'org' },
  team: { scope: 'team', team_id: 'team-1' },
  personal: { scope: 'user', owner_user_id: 'user-1' },
}

/** Who may manage a server of each scope. Everyone else who sees it may only read. */
const managers: Record<keyof typeof scopes, string[]> = {
  global: ['system_admin'],
  org: ['system_admin', 'org_admin'],
  team: ['system_admin', 'org_admin', 'team_admin'],
  personal: Object.keys(callers),
}

/** A team server is neither listed for nor readable by the members of other teams. */
const unreadable = (who: string, scope: string) => scope === 'team' && who === 'other_team_admin'

const cases = Object.keys(callers).flatMap((who) =>
  (Object.keys(scopes) as (keyof typeof scopes)[]).flatMap((scope) =>
    (['api', 'yaml', 'builtin'] as const).map((source) => ({ who, scope, source })),
  ),
)

describe('permission matrix of the server page', () => {
  it.each(cases)('$who on a $source server of scope $scope', async ({ who, scope, source }) => {
    serve({
      caller: callers[who],
      servers: [mcpServer({ ...scopes[scope], source, auth_type: 'oauth_user', oauth_issuer: 'https://id.example' })],
    })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await settled(queryClient)
    if (unreadable(who, scope)) {
      expect(screen.getByText(/do not have permission to view this server/i)).toBeInTheDocument()
      return
    }
    const manages = managers[scope].includes(who)
    const edits = manages && source === 'api'

    // A browser session cannot sign in to a team server below org admin.
    const signsIn = scope !== 'team' || who === 'system_admin' || who === 'org_admin'
    if (signsIn) expect(button('Connect')).toBeInTheDocument()
    else {
      expect(screen.getByText(/connecting an account to this team server is not available to you/i)).toBeInTheDocument()
      expect(button('Connect')).toBeNull()
    }
    expect(screen.getByText('search')).toBeInTheDocument()
    if (manages) expect(toggle('Code Mode')).toBeEnabled()
    else expect(toggle('Code Mode')).toBeDisabled()
    expect(screen.queryByRole('textbox', { name: /^name$/i }) !== null).toBe(edits)
    expect(button(/^delete$/i) !== null).toBe(edits)
    expect(!toggle('active').hasAttribute('disabled')).toBe(edits)
    expect(button(/^block$/i) !== null).toBe(manages)
    expect(button('Rediscover') !== null).toBe(manages)
    // Testing needs the right to manage. Refreshing a global server is for
    // system admins, a team server for those who manage it.
    if (manages) expect(button(/test connection/i)).toBeEnabled()
    else expect(button(/test connection/i)).toBeNull()
    const refreshes = scope === 'global' ? who === 'system_admin' : scope !== 'team' || manages
    if (refreshes) expect(button(/refresh tools/i)).toBeEnabled()
    else expect(button(/refresh tools/i)).toBeNull()
    expect(button(/client config/i)).toBeInTheDocument()
    expect(saveButton()).toBeNull()
  })

  it.each(cases)(
    'list actions for $who on a $source server of scope $scope',
    async ({ who, scope, source }) => {
      serve({ caller: callers[who], servers: [mcpServer({ ...scopes[scope], source })] })
      const { queryClient } = renderMCP('/mcp-servers')
      await settled(queryClient)
      if (unreadable(who, scope)) {
        expect(screen.getByText('No MCP servers configured')).toBeInTheDocument()
        return
      }
      const link = screen.getByRole('link', { name: 'Docs MCP' })
      expect(link).toHaveAttribute('href', '/mcp-servers/s1')
      const row = link.closest('tr') as HTMLElement
      const manages = managers[scope].includes(who)
      const edits = manages && source === 'api'
      const codeMode = () => within(row).queryByRole('switch', { name: 'Toggle Docs MCP Code Mode' })
      if (manages) expect(codeMode()).toBeEnabled()
      else {
        expect(codeMode()).toBeNull()
        expect(within(row).getByText('Off')).toBeInTheDocument()
      }
      expect(within(row).queryByTitle('Edit server') !== null).toBe(edits)
      expect(within(row).queryByTitle('Delete server') !== null).toBe(edits)
      expect(within(row).queryByRole('switch', { name: 'Toggle Docs MCP active' }) !== null).toBe(edits)
      expect(within(row).getByText('Active')).toBeInTheDocument()
      if (manages) expect(within(row).getByTitle('Test connection')).toBeEnabled()
      else expect(within(row).queryByTitle('Test connection')).toBeNull()
    },
  )

  it.each([
    ['system_admin', ['Global', 'Organization', 'Team', 'Only me']],
    ['org_admin', ['Organization', 'Team', 'Only me']],
    ['team_admin', ['Team', 'Only me']],
    ['other_team_admin', ['Team', 'Only me']],
    ['member', ['Only me']],
    ['member_without_personal', []],
  ])('scopes %s can create', async (who, options) => {
    serve({ caller: callers[who], servers: [] })
    renderMCP('/mcp-servers/new')
    if (options.length === 0) {
      expect(await screen.findByText(/do not have permission to add/i)).toBeInTheDocument()
      return
    }
    await loaded()
    if (options.length === 1) {
      expect(screen.queryByRole('combobox', { name: /scope/i })).toBeNull()
      return
    }
    await userEvent.click(screen.getByRole('combobox', { name: /scope/i }))
    expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual(options)
  })
})

// ---------------------------------------------------------------------------
// Loading and refetching
// ---------------------------------------------------------------------------

describe('loading one server', () => {
  it('says that an unknown id does not exist and links back', async () => {
    serve({ caller: orgAdmin, servers: [] })
    renderMCP('/mcp-servers/nope')
    expect(await screen.findByText(/mcp server not found/i)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /back to mcp servers/i })).toHaveAttribute('href', '/mcp-servers')
  })

  it("does not show another user's personal server", async () => {
    serve({ caller: orgAdmin, servers: [] })
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => ({
      ok: true,
      status: 200,
      json: () =>
        Promise.resolve(
          String(input).endsWith('/mcp-servers/s1')
            ? { id: 's1', name: 'Theirs', alias: 't', owner_user_id: 'user-2', is_active: true }
            : String(input).endsWith('/me')
              ? { id: 'user-1', role: 'org_admin', org_id: 'org-1' }
              : [],
        ),
    })))
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText(/do not have permission to view/i)).toBeInTheDocument()
    expect(screen.queryByText('Theirs')).toBeNull()
  })

  it('offers a retry after a server error', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()], getStatus: 500 })
    renderMCP('/mcp-servers/s1')
    const retry = await screen.findByRole('button', { name: /retry/i })
    backend.getStatus = undefined
    await userEvent.click(retry)
    expect(await loaded()).toHaveValue('Docs MCP')
  })

  it('reads a global server by id for a member, without asking any list', async () => {
    serve({ caller: callers.member, servers: [mcpServer(scopes.global)] })
    renderMCP('/mcp-servers/s1')
    await screen.findByRole('heading', { level: 1, name: 'Docs MCP' })
    await screen.findByText('search')
    const urls = vi.mocked(fetch).mock.calls.map((c) => String(c[0]))
    expect(urls).toContain('/api/v1/mcp-servers/s1')
    expect(urls.filter((u) => /\/api\/v1(\/orgs\/org-1)?\/mcp-servers(\?|$)/.test(u))).toEqual([])
  })

  it.each([
    [403, /do not have permission to view this server/i],
    [404, /mcp server not found/i],
  ])('shows the unavailable state for a %i, also when the list has the server', async (status, text) => {
    serve({ caller: callers.member, servers: [mcpServer()], getStatus: status })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(screen.queryByRole('heading', { level: 1, name: 'Docs MCP' })).toBeNull()
  })

  it.each([
    [403, /do not have permission to view this server/i],
    [404, /mcp server not found/i],
  ])('removes the server, its draft and the question when a read answers %i', async (status, text) => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'bearer' })] })
    const { queryClient, router } = renderMCP('/mcp-servers/s1')
    await loaded()
    await screen.findByText('search')
    await click(/client config/i)
    type(nameBox(), 'Mine')
    type(screen.getByLabelText(/auth token/i), 'typed-secret')
    backend.getStatus = status
    await act(() => queryClient.refetchQueries({ queryKey: mcpServerQueryKey('s1') }))
    expect(await screen.findByText(text)).toBeInTheDocument()
    for (const gone of ['Docs MCP', 'search']) expect(screen.queryByText(gone)).toBeNull()
    expect(document.body.textContent).not.toContain('docs.example.com')
    expect(screen.queryByRole('textbox')).toBeNull()
    // A later failure does not bring the server back.
    backend.getStatus = 500
    await act(() => queryClient.refetchQueries({ queryKey: mcpServerQueryKey('s1') }))
    expect(screen.getByText(text)).toBeInTheDocument()
    await act(() => router.navigate('/mcp-servers'))
    expect(router.state.location.pathname).toBe('/mcp-servers')
    expect(question()).toBeNull()
    expect(backend.writes).toHaveLength(0)
  })

  it.each([500, 503])('keeps the server and the draft when a read answers %i', async (status) => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await loaded()
    type(nameBox(), 'Mine')
    backend.getStatus = status
    await act(() => queryClient.refetchQueries({ queryKey: mcpServerQueryKey('s1') }))
    await flush()
    expect(nameBox()).toHaveValue('Mine')
    expect(saveButton()).toBeEnabled()
  })

  it.each([403, 404])('drops the cached tools when their request answers %i', async (status) => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await screen.findByText('search')
    const reread = () => act(() => queryClient.refetchQueries({ queryKey: ['mcp-server-tools', 's1'] }))
    backend.toolsStatus = status
    await reread()
    expect(await screen.findByText('The tools of this server are not available to you.')).toBeInTheDocument()
    expect(screen.queryByText('search')).toBeNull()
    expect(button(/refresh tools/i)).toBeNull()
    backend.toolsStatus = 500
    await reread()
    await flush()
    expect(screen.queryByText('search')).toBeNull()
  })

  it('keeps the draft and blocks saving when the right to edit is lost', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await loaded()
    type(nameBox(), 'Mine')
    backend.caller = callers.member
    await act(() => queryClient.refetchQueries({ queryKey: ['me'] }))
    expect(await screen.findByText(/no longer have permission to manage/i)).toBeInTheDocument()
    expect(nameBox()).toHaveValue('Mine')
    expect(saveButton()).toBeDisabled()
    expect(button(/^delete$/i)).toBeNull()
  })

  it('takes over server changes and keeps the edited fields', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await loaded()
    type(urlBox(), 'https://mine.example/mcp')
    backend.servers = [mcpServer({ name: 'Renamed', url: 'https://theirs.example/mcp' })]
    await act(() => queryClient.refetchQueries({ queryKey: mcpServerQueryKey('s1') }))
    await waitFor(() => expect(nameBox()).toHaveValue('Renamed'))
    expect(urlBox()).toHaveValue('https://mine.example/mcp')
    await click(/save changes/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
    expect(backend.writes[0].body).toEqual({ url: 'https://mine.example/mcp' })
  })

  it('drops a typed token when the destination changes on the server', async () => {
    const stored = mcpServer({ auth_type: 'bearer', has_auth_token: true })
    const backend = serve({ caller: orgAdmin, servers: [stored] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await loaded()
    type(screen.getByLabelText(/auth token/i), 'secret')
    backend.servers = [{ ...stored, url: 'https://elsewhere.example/mcp' }]
    await act(() => queryClient.refetchQueries({ queryKey: mcpServerQueryKey('s1') }))
    expect(await screen.findByText(/secret you typed was removed/i)).toBeInTheDocument()
    expect(screen.getByLabelText(/auth token/i)).toHaveValue('')
    expect(saveButton()).toBeNull()
  })
})

// ---------------------------------------------------------------------------
// Secrets
// ---------------------------------------------------------------------------

describe('a typed secret stays with its auth type', () => {
  it('is not sent as a header token after it was typed as a bearer token', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'bearer', has_auth_token: true })] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(screen.getByLabelText(/auth token/i), 'for-bearer')
    await tab(/custom header/i)
    expect(screen.getByLabelText(/auth token/i)).toHaveValue('')
    type(box(/header name/i), 'X-Key')
    await click(/save changes/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
    expect(backend.writes[0].body).toEqual({ auth_type: 'header', auth_header: 'X-Key' })
  })

  it('is not sent as the other OAuth client secret', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    await tab(/client credentials/i)
    type(box(/client id/i), 'cid')
    type(screen.getByLabelText(/client secret/i), 'shared-secret')
    await tab(/each user/i)
    await click(/save changes/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
    expect(backend.writes[0].body).not.toHaveProperty('oauth_client_secret')
    expect(JSON.stringify(backend.writes[0].body)).not.toContain('shared-secret')
  })

  it('shows a client ID kept from client credentials before it is sent', async () => {
    const backend = serve({
      caller: orgAdmin,
      servers: [mcpServer({ auth_type: 'oauth', oauth_client_id: 'old-client', oauth_token_url: 'https://idp.example/token' })],
    })
    renderMCP('/mcp-servers/s1')
    await loaded()
    await tab(/each user/i)
    expect(screen.getByRole('button', { name: /hide advanced/i })).toHaveAttribute('aria-expanded', 'true')
    expect(box(/client id/i)).toHaveValue('old-client')
    await click(/save changes/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
    expect(backend.writes[0].body).toEqual({ auth_type: 'oauth_user', oauth_client_id: 'old-client' })
  })

  it('is dropped on the create page too', async () => {
    const backend = serve({ caller: orgAdmin, servers: [] })
    renderMCP('/mcp-servers/new')
    await loaded()
    type(nameBox(), 'N')
    type(box(/alias/i), 'n')
    type(urlBox(), 'https://n.example/mcp')
    await tab(/bearer/i)
    type(screen.getByLabelText(/auth token/i), 'for-bearer')
    await tab(/custom header/i)
    type(box(/header name/i), 'X-Key')
    await click(/add server/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
    expect(backend.writes[0].body).not.toHaveProperty('auth_token')
  })

  it('is never prefilled', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'oauth', has_oauth_client_secret: true })] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    expect(screen.getByLabelText(/client secret/i)).toHaveValue('')
    expect(screen.getByLabelText(/client secret/i)).toHaveAttribute('autocomplete', 'new-password')
  })
})

// ---------------------------------------------------------------------------
// Saving
// ---------------------------------------------------------------------------

describe('saving on the server page', () => {
  it('shows the save bar only while something differs, and discards', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    expect(saveButton()).toBeNull()
    type(nameBox(), 'x')
    expect(screen.getByText('Unsaved changes (1)')).toBeInTheDocument()
    await click(/discard/i)
    expect(nameBox()).toHaveValue('Docs MCP')
    expect(saveButton()).toBeNull()
  })

  it('keeps the input after a failed save', async () => {
    serve({
      caller: orgAdmin,
      servers: [mcpServer()],
      writeError: { status: 409, code: 'conflict', message: 'alias taken' },
    })
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(box(/alias/i), 'taken')
    await click(/save changes/i)
    expect(await screen.findByText('alias taken')).toBeInTheDocument()
    expect(box(/alias/i)).toHaveValue('taken')
    expect(saveButton()).toBeEnabled()
  })

  it('counts the errors per section and moves to the first', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(nameBox(), '')
    await tab(/custom header/i)
    await click(/save changes/i)
    const nav = screen.getByRole('navigation', { name: 'Server sections' })
    expect(within(nav).getByRole('link', { name: /general ?1 error/i })).toBeInTheDocument()
    expect(within(nav).getByRole('link', { name: /authentication ?1 error/i })).toBeInTheDocument()
    expect(nameBox()).toHaveFocus()
    expect(backend.writes).toHaveLength(0)
  })

  it('asks before leaving with unsaved changes', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { router } = renderMCP('/mcp-servers/s1')
    await loaded()
    type(nameBox(), 'x')
    await userEvent.click(screen.getByRole('link', { name: /mcp servers/i }))
    expect(question()).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/mcp-servers/s1')
    await click('Discard changes')
    await waitFor(() => expect(router.state.location.pathname).toBe('/mcp-servers'))
  })

  it('holds a navigation until the running save has succeeded', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    let release = () => {}
    backend.hold = (method) => (method === 'PATCH' ? new Promise<void>((r) => (release = r)) : undefined)
    const { router } = renderMCP('/mcp-servers/s1')
    await loaded()
    type(nameBox(), 'x')
    await click(/save changes/i)
    expect(nameBox()).toBeDisabled()
    await act(() => router.navigate('/mcp-servers'))
    expect(screen.getByRole('dialog', { name: 'Saving changes' })).toBeInTheDocument()
    await act(async () => release())
    await waitFor(() => expect(router.state.location.pathname).toBe('/mcp-servers'))
    expect(backend.writes).toHaveLength(1)
  })

  it('sends the save while offline instead of waiting', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(nameBox(), 'x')
    onlineManager.setOnline(false)
    await click(/save changes/i)
    expect(await screen.findByText('MCP server updated')).toBeInTheDocument()
    expect(backend.writes).toHaveLength(1)
    expect(nameBox()).toBeEnabled()
  })

  it('takes the form from the read after the save', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    let release = () => {}
    backend.hold = (method) => (method === 'PATCH' ? new Promise<void>((r) => (release = r)) : undefined)
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(nameBox(), 'x')
    await click(/save changes/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
    backend.servers = [mcpServer({ name: 'x', alias: 'changed-meanwhile' })]
    await act(async () => release())
    await waitFor(() => expect(box(/alias/i)).toHaveValue('changed-meanwhile'))
    expect(saveButton()).toBeNull()
  })

  it('shows the saved values when the read after the save fails', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    backend.getStatus = 500
    type(nameBox(), 'Saved name')
    await click(/save changes/i)
    expect(await screen.findByText('MCP server updated')).toBeInTheDocument()
    expect(nameBox()).toHaveValue('Saved name')
    expect(nameBox()).toBeEnabled()
    expect(saveButton()).toBeNull()
  })

  it('switches active and Code Mode at once', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    await userEvent.click(toggle('active'))
    await waitFor(() => expect(toggle('active')).not.toBeChecked())
    // A deactivated server keeps its page.
    expect(screen.queryByText(/no longer exists/i)).toBeNull()
    await waitFor(() => expect(toggle('Code Mode')).toBeEnabled())
    await userEvent.click(toggle('Code Mode'))
    await waitFor(() => expect(backend.writes).toHaveLength(2))
    expect(backend.writes.map((w) => [w.url, w.body])).toEqual([
      ['/mcp-servers/s1/deactivate', {}],
      ['/mcp-servers/s1', { code_mode_enabled: true }],
    ])
  })

  it('deletes after confirmation and returns to the list without the question', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { router } = renderMCP('/mcp-servers/s1')
    await loaded()
    type(nameBox(), 'x')
    await click(/^delete$/i)
    const confirm = screen.getByRole('dialog', { name: 'Delete MCP Server' })
    await userEvent.click(within(confirm).getByRole('button', { name: /^delete$/i }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/mcp-servers'))
    expect(backend.writes[0]).toMatchObject({ method: 'DELETE', url: '/mcp-servers/s1' })
    expect(question()).toBeNull()
  })
})

// ---------------------------------------------------------------------------
// Creating
// ---------------------------------------------------------------------------

async function fillCreate() {
  await loaded()
  type(nameBox(), 'New MCP')
  type(box(/alias/i), 'new')
  type(urlBox(), 'https://new.example/mcp')
}

async function pick(label: RegExp, option: string) {
  await userEvent.click(screen.getByRole('combobox', { name: label }))
  await userEvent.click(await screen.findByRole('option', { name: option }))
}

const base = { name: 'New MCP', alias: 'new', url: 'https://new.example/mcp', protocol_version: 'auto' }

describe('create page', () => {
  it.each([
    ['Global', '/mcp-servers'],
    ['Organization', '/orgs/org-1/mcp-servers'],
    ['Team', '/orgs/org-1/teams/team-1/mcp-servers'],
    ['Only me', '/me/mcp-servers'],
  ])('creates for scope %s and goes to the new page without the question', async (scope, endpoint) => {
    const backend = serve({ caller: callers.system_admin, servers: [] })
    const { router } = renderMCP('/mcp-servers/new')
    await fillCreate()
    await pick(/scope/i, scope)
    if (scope === 'Team') await pick(/^team$/i, 'Alpha')
    await click(/add server/i)
    await waitFor(() => expect(router.state.location.pathname).toBe('/mcp-servers/new-1'))
    expect(await screen.findByRole('heading', { level: 1, name: 'New MCP' })).toBeInTheDocument()
    expect(question()).toBeNull()
    expect(backend.writes).toEqual([{ method: 'POST', url: endpoint, body: { ...base, auth_type: 'none' } }])
  })

  const authCases: [string, RegExp, () => void, Record<string, unknown>][] = [
    ['bearer', /bearer/i, () => type(screen.getByLabelText(/auth token/i), ' tok '), { auth_token: 'tok' }],
    [
      'header',
      /custom header/i,
      () => {
        type(screen.getByLabelText(/auth token/i), 'tok')
        type(box(/header name/i), 'X-Key')
      },
      { auth_token: 'tok', auth_header: 'X-Key' },
    ],
    [
      'oauth',
      /client credentials/i,
      () => {
        type(box(/token url/i), 'https://id.example/token')
        type(box(/client id/i), 'cid')
        type(screen.getByLabelText(/client secret/i), 'sec')
        type(box(/scopes/i), 'read')
      },
      {
        oauth_token_url: 'https://id.example/token',
        oauth_client_id: 'cid',
        oauth_client_secret: 'sec',
        oauth_scopes: 'read',
      },
    ],
    ['oauth_user', /each user/i, () => {}, { oauth_client_registration: 'auto' }],
  ]

  it.each(authCases)('sends the fields of auth type %s', async (authType, name, fill, extra) => {
    const backend = serve({ caller: orgAdmin, servers: [] })
    renderMCP('/mcp-servers/new')
    await fillCreate()
    await tab(name)
    fill()
    await click(/add server/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
    expect(backend.writes[0].body).toEqual({ ...base, auth_type: authType, ...extra })
  })

  it('validates, counts errors and sends nothing', async () => {
    const backend = serve({ caller: callers.team_admin, servers: [] })
    renderMCP('/mcp-servers/new')
    await loaded()
    await click(/add server/i)
    expect(screen.getByText('Team is required')).toBeInTheDocument()
    expect(screen.getByText('Name is required')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /general ?4 errors/i })).toBeInTheDocument()
    expect(backend.writes).toHaveLength(0)
  })

  it('keeps the input after a failed create', async () => {
    serve({ caller: orgAdmin, servers: [], writeError: { status: 409, code: 'conflict', message: 'alias taken' } })
    const { router } = renderMCP('/mcp-servers/new')
    await fillCreate()
    await click(/add server/i)
    expect(await screen.findByText('alias taken')).toBeInTheDocument()
    expect(nameBox()).toHaveValue('New MCP')
    expect(router.state.location.pathname).toBe('/mcp-servers/new')
  })

  it('asks before the typed server is left', async () => {
    serve({ caller: orgAdmin, servers: [] })
    const { router } = renderMCP('/mcp-servers/new')
    await loaded()
    type(nameBox(), 'x')
    await click(/cancel/i)
    expect(question()).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/mcp-servers/new')
  })

  it('creates once on a double click', async () => {
    const backend = serve({ caller: orgAdmin, servers: [] })
    renderMCP('/mcp-servers/new')
    await fillCreate()
    const add = screen.getByRole('button', { name: /add server/i })
    act(() => {
      add.click()
      add.click()
    })
    await flush()
    expect(backend.writes).toHaveLength(1)
  })
})

// ---------------------------------------------------------------------------
// OAuth landing
// ---------------------------------------------------------------------------

describe('link after the sign-in landing', () => {
  it('leads to the server the callback names', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'oauth_user' })] })
    renderMCP('/mcp-servers?oauth=error&code=access_denied&server=s1')
    expect(await screen.findByRole('link', { name: 'Open Docs MCP' })).toHaveAttribute('href', '/mcp-servers/s1')
    expect(screen.getByTestId('search')).toHaveTextContent(/^$/)
  })

  it('leads to a server the list does not show', async () => {
    serve({ caller: orgAdmin, servers: [] })
    renderMCP('/mcp-servers?oauth=connected&server=t1')
    expect(await screen.findByRole('link', { name: /^open the server$/i })).toHaveAttribute(
      'href',
      '/mcp-servers/t1',
    )
  })

  it('is absent when the callback names no server', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP('/mcp-servers?oauth=error&code=access_denied')
    await screen.findByRole('link', { name: 'Docs MCP' })
    expect(screen.queryByRole('link', { name: /^open /i })).toBeNull()
  })
})
