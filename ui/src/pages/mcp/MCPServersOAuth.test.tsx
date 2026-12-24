import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { Link, MemoryRouter, useLocation } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { ToastProvider } from '../hooks/useToast'
import MCPServersPage from './MCPServersPage'
import { ConnectedAccountsSection } from '../components/features/ConnectedAccountsSection'
import { PersonalMCPServersAdmin } from '../components/features/PersonalMCPServersAdmin'
import { PersonalMCPServersToggle } from '../components/features/PersonalMCPServersToggle'
import { OAUTH_CALLBACK_MESSAGES } from '../lib/mcpOAuth'
import type { OrgResponse } from '../hooks/useOrg'

interface Route {
  match: (url: string, method: string) => boolean
  status?: number
  body?: unknown
}

const calls: { url: string; method: string; body?: string }[] = []

function stubFetch(routes: Route[]) {
  calls.length = 0
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input.toString()
      const method = (init?.method ?? 'GET').toUpperCase()
      calls.push({ url, method, body: init?.body as string | undefined })
      const route = routes.find((r) => r.match(url, method))
      const status = route?.status ?? 200
      return {
        ok: status < 400,
        status,
        statusText: 'status',
        json: () => Promise.resolve(route?.body ?? {}),
      }
    }),
  )
}

function me(role: string, personalEnabled = true) {
  return {
    mcp_personal_servers_enabled: personalEnabled,
    id: 'user-1',
    email: 'u@example.com',
    display_name: 'U',
    role,
    org_id: 'org-1',
    is_system_admin: false,
  }
}

function server(overrides: Record<string, unknown> = {}) {
  return {
    id: 'srv-1',
    name: 'Notes MCP',
    alias: 'notes',
    url: 'https://notes.example.com/mcp',
    auth_type: 'oauth_user',
    source: 'api',
    scope: 'user',
    owner_user_id: 'user-1',
    is_active: true,
    code_mode_enabled: false,
    protocol_version: 'auto',
    oauth_issuer: 'https://auth.example.com',
    oauth_client_mode: 'cimd',
    oauth_scopes: 'read',
    oauth_redirect_uri: 'https://voidllm.example.com/api/v1/mcp/oauth/callback',
    created_at: '2024-01-01T00:00:00Z',
    updated_at: '2024-01-01T00:00:00Z',
    ...overrides,
  }
}

function baseRoutes(role: string, servers: unknown[], opts: { personal?: boolean; features?: string[]; mine?: unknown[] } = {}): Route[] {
  return [
    { match: (u, m) => u.endsWith('/api/v1/me/mcp-servers') && m === 'GET', body: opts.mine ?? [] },
    { match: (u, m) => u.endsWith('/api/v1/me') && m === 'GET', body: me(role, opts.personal ?? true) },
    { match: (u) => u.endsWith('/api/v1/license'), body: { edition: 'community', valid: true, features: opts.features ?? [] } },
    { match: (u, m) => u.includes('/orgs/org-1/mcp-servers') && m === 'GET', body: servers },
    { match: (u) => u.includes('/orgs/org-1/teams'), body: { data: [], has_more: false } },
    { match: (u) => u.endsWith('/tools'), body: [] },
    { match: (u) => u.includes('/mcp-servers/health'), body: [] },
    { match: (u) => u.includes('/mcp-servers/protocol-versions'), body: { supported_protocol_versions: ['2025-11-25'], code_mode_enabled: true } },
  ]
}

function LocationProbe() {
  const loc = useLocation()
  return <div data-testid="search">{loc.search}</div>
}

function renderPage(initialEntry = '/mcp-servers') {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <ToastProvider>
          <MCPServersPage />
          <LocationProbe />
          <Link to="/mcp-servers?oauth=error&code=access_denied">again</Link>
        </ToastProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

async function openAddDialog() {
  await userEvent.click(await screen.findByRole('button', { name: /add server/i }))
  const heading = await screen.findByRole('heading', { name: /add mcp server/i })
  return heading.closest('[role="dialog"]') as HTMLElement
}

/** Sets a field value directly; the dialog moves focus on re-renders, which can swallow typed keystrokes. */
function setField(el: HTMLElement, value: string) {
  fireEvent.change(el, { target: { value } })
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('personal scope option', () => {
  it('offers "Only me" to org admins when personal servers are enabled', async () => {
    stubFetch(baseRoutes('org_admin', []))
    renderPage()
    const dialog = await openAddDialog()
    await userEvent.click(within(dialog).getByRole('combobox', { name: /scope/i }))
    expect(await screen.findByRole('option', { name: 'Only me' })).toBeInTheDocument()
  })

  it('hides "Only me" when the org disabled personal servers', async () => {
    stubFetch(baseRoutes('org_admin', [], { personal: false }))
    renderPage()
    await waitFor(() => expect(calls.some((c) => c.url.endsWith('/api/v1/me'))).toBe(true))
    const dialog = await openAddDialog()
    await userEvent.click(within(dialog).getByRole('combobox', { name: /scope/i }))
    await screen.findByRole('option', { name: 'Organization' })
    expect(screen.queryByRole('option', { name: 'Only me' })).not.toBeInTheDocument()
  })

  it('lets a member add a personal server through /me/mcp-servers', async () => {
    stubFetch([
      ...baseRoutes('member', []),
      { match: (u, m) => u.endsWith('/me/mcp-servers') && m === 'POST', status: 201, body: server() },
    ])
    renderPage()
    const dialog = await openAddDialog()
    setField(within(dialog).getByRole('textbox', { name: /^name$/i }), 'Notes')
    setField(within(dialog).getByRole('textbox', { name: /alias/i }), 'notes')
    setField(within(dialog).getByRole('textbox', { name: /^url$/i }), 'https://notes.example.com/mcp')
    await userEvent.click(within(dialog).getByRole('button', { name: /add server/i }))
    await waitFor(() =>
      expect(calls.some((c) => c.method === 'POST' && c.url.endsWith('/api/v1/me/mcp-servers'))).toBe(true),
    )
  })

  it('shows a Personal badge for personal servers', async () => {
    stubFetch([...baseRoutes('member', [server()]), { match: (u) => u.includes('/oauth/connection'), body: { server_id: 'srv-1', status: 'not_connected' } }])
    renderPage()
    expect(await screen.findByText('Personal')).toBeInTheDocument()
  })
})

describe('personal scope option for members', () => {
  it('hides Add Server for a member when the org disabled personal servers', async () => {
    stubFetch(baseRoutes('member', [], { personal: false }))
    renderPage()
    await waitFor(() => expect(calls.some((c) => c.url.endsWith('/api/v1/me'))).toBe(true))
    await screen.findByText('No MCP servers configured')
    expect(screen.queryByRole('button', { name: /add server/i })).not.toBeInTheDocument()
  })
})

describe('shared oauth_user license gate', () => {
  async function openAs(features: string[], role = 'org_admin') {
    stubFetch(baseRoutes(role, [], { features }))
    renderPage()
    const dialog = await openAddDialog()
    await waitFor(() => expect(calls.some((c) => c.url.endsWith('/license'))).toBe(true))
    return dialog
  }

  it('disables per-user sign-in with a Requires Pro hint on shared scopes without the feature', async () => {
    const dialog = await openAs([])
    const tab = await within(dialog).findByRole('tab', { name: /sign in with oauth.*requires pro/i })
    expect(tab).toBeDisabled()
  })

  it('enables it on shared scopes with a Pro license', async () => {
    const dialog = await openAs(['cost_reports'])
    const tab = await within(dialog).findByRole('tab', { name: /sign in with oauth/i })
    expect(tab).toBeEnabled()
    expect(tab).not.toHaveTextContent(/requires pro/i)
  })

  it('keeps it available for Only me without a license', async () => {
    const dialog = await openAs([], 'member')
    const tab = await within(dialog).findByRole('tab', { name: /sign in with oauth/i })
    expect(tab).toBeEnabled()
    expect(tab).not.toHaveTextContent(/requires pro/i)
  })
})

describe('oauth_user check', () => {
  async function openCheck() {
    const dialog = await openAddDialog()
    setField(within(dialog).getByRole('textbox', { name: /^url$/i }), 'https://notes.example.com/mcp')
    await userEvent.click(within(dialog).getByRole('tab', { name: /sign in with oauth/i }))
    return dialog
  }

  it('shows issuer, scopes, client mode and redirect URI', async () => {
    stubFetch([
      ...baseRoutes('member', []),
      {
        match: (u, m) => u.endsWith('/mcp-servers/oauth-check') && m === 'POST',
        body: {
          issuer: 'https://auth.example.com',
          scopes: 'read write',
          client_mode: 'dcr',
          redirect_uri: 'https://voidllm.example.com/api/v1/mcp/oauth/callback',
        },
      },
    ])
    renderPage()
    const dialog = await openCheck()
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    const info = await within(dialog).findByTestId('oauth-discovery')
    expect(info).toHaveTextContent('https://auth.example.com')
    expect(info).toHaveTextContent('read write')
    expect(info).toHaveTextContent('dcr')
    expect(info).toHaveTextContent('https://voidllm.example.com/api/v1/mcp/oauth/callback')
  })

  it('shows the cooldown error plainly', async () => {
    stubFetch([
      ...baseRoutes('member', []),
      {
        match: (u, m) => u.endsWith('/mcp-servers/oauth-check') && m === 'POST',
        status: 429,
        body: { error: { code: 'rate_limited', message: 'discovery was requested too recently' } },
      },
    ])
    renderPage()
    const dialog = await openCheck()
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    expect(await within(dialog).findByText(/too recently/i)).toBeInTheDocument()
  })

  it('shows the missing public URL error', async () => {
    stubFetch([
      ...baseRoutes('member', []),
      {
        match: (u, m) => u.endsWith('/mcp-servers/oauth-check') && m === 'POST',
        status: 400,
        body: { error: { code: 'public_url_required', message: 'auth_type oauth_user requires server.public_url' } },
      },
    ])
    renderPage()
    const dialog = await openCheck()
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    expect(await within(dialog).findByText(/server\.public_url/)).toBeInTheDocument()
  })

  it('keeps client id and scopes in a collapsed Advanced section', async () => {
    stubFetch(baseRoutes('member', []))
    renderPage()
    const dialog = await openCheck()
    expect(within(dialog).queryByRole('textbox', { name: /client id/i })).not.toBeInTheDocument()
    await userEvent.click(within(dialog).getByRole('button', { name: /advanced/i }))
    expect(within(dialog).getByRole('textbox', { name: /client id/i })).toBeInTheDocument()
    expect(within(dialog).getByRole('textbox', { name: /scopes/i })).toBeInTheDocument()
  })
})

describe('per-row sign-in', () => {
  const assign = vi.fn()
  const realLocation = window.location

  beforeEach(() => {
    assign.mockReset()
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { ...realLocation, assign },
    })
  })

  afterEach(() => {
    Object.defineProperty(window, 'location', { configurable: true, value: realLocation })
  })

  it('connects by navigating the browser to the authorization URL', async () => {
    stubFetch([
      ...baseRoutes('member', [server()]),
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET', body: { server_id: 'srv-1', status: 'not_connected' } },
      {
        match: (u, m) => u.endsWith('/oauth/connect') && m === 'POST',
        body: { authorization_url: 'https://auth.example.com/authorize?x=1', expires_at: '2030-01-01T00:00:00Z' },
      },
    ])
    renderPage()
    expect(await screen.findByText('Not connected')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Connect' }))
    await waitFor(() => expect(assign).toHaveBeenCalledWith('https://auth.example.com/authorize?x=1'))
  })

  it('does not navigate to a non-http authorization URL', async () => {
    stubFetch([
      ...baseRoutes('member', [server()]),
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET', body: { server_id: 'srv-1', status: 'not_connected' } },
      { match: (u, m) => u.endsWith('/oauth/connect') && m === 'POST', body: { authorization_url: 'javascript:alert(1)', expires_at: '' } },
    ])
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: 'Connect' }))
    await waitFor(() => expect(calls.some((c) => c.url.endsWith('/oauth/connect'))).toBe(true))
    expect(assign).not.toHaveBeenCalled()
  })

  it('shows Needs reconnect for a failed refresh', async () => {
    stubFetch([
      ...baseRoutes('member', [server()]),
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET', body: { server_id: 'srv-1', status: 'refresh_failed' } },
    ])
    renderPage()
    expect(await screen.findByText('Needs reconnect')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Reconnect' })).toBeInTheDocument()
  })

  it('disconnects after confirmation', async () => {
    stubFetch([
      ...baseRoutes('member', [server()]),
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET', body: { server_id: 'srv-1', status: 'connected' } },
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'DELETE', status: 204 },
    ])
    renderPage()
    expect(await screen.findByText('Connected')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Disconnect' }))
    const dialog = (await screen.findByRole('heading', { name: /disconnect account/i })).closest('[role="dialog"]') as HTMLElement
    await userEvent.click(within(dialog).getByRole('button', { name: 'Disconnect' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE')).toBe(true))
  })
})

describe('callback landing', () => {
  const connection = (status: string): Route => ({
    match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET',
    body: { server_id: 'srv-1', status },
  })

  it('shows a success toast for oauth=connected and strips the parameters', async () => {
    stubFetch([connection('connected'), ...baseRoutes('member', [])])
    renderPage('/mcp-servers?oauth=connected&server=srv-1')
    expect(await screen.findByText('Account connected')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByTestId('search')).toHaveTextContent(/^$/))
  })

  it.each(Object.entries(OAUTH_CALLBACK_MESSAGES))('maps error code %s', async (code, message) => {
    stubFetch(baseRoutes('member', []))
    renderPage(`/mcp-servers?oauth=error&code=${code}&server=srv-1`)
    expect(await screen.findByText(message)).toBeInTheDocument()
    await waitFor(() => expect(screen.getByTestId('search')).toHaveTextContent(/^$/))
  })

  it('uses a generic message for an unknown code', async () => {
    stubFetch(baseRoutes('member', []))
    renderPage('/mcp-servers?oauth=error&code=something_new')
    expect(await screen.findByText(/could not be completed/i)).toBeInTheDocument()
  })
})

describe('callback landing, more', () => {
  const connection = (status: string): Route => ({
    match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET',
    body: { server_id: 'srv-1', status },
  })

  it('refetches the status first and shows a neutral message when not connected', async () => {
    stubFetch([connection('not_connected'), ...baseRoutes('member', [])])
    renderPage('/mcp-servers?oauth=connected&server=srv-1')
    expect(await screen.findByText(/not connected yet/i)).toBeInTheDocument()
    expect(screen.queryByText('Account connected')).not.toBeInTheDocument()
    expect(calls.some((c) => c.url.endsWith('/srv-1/oauth/connection'))).toBe(true)
  })

  it('handles every new arrival of the parameters', async () => {
    stubFetch(baseRoutes('member', []))
    renderPage('/mcp-servers?oauth=error&code=invalid_state')
    expect(await screen.findByText(OAUTH_CALLBACK_MESSAGES.invalid_state)).toBeInTheDocument()
    await userEvent.click(screen.getByText('again'))
    expect(await screen.findByText(OAUTH_CALLBACK_MESSAGES.access_denied)).toBeInTheDocument()
  })
})

describe('inactive personal servers', () => {
  const inactive = server({ auth_type: 'none', is_active: false })

  it('shows a deactivated personal server from /me/mcp-servers and reactivates it', async () => {
    stubFetch([
      ...baseRoutes('member', [], { mine: [inactive] }),
      { match: (u, m) => u.endsWith('/srv-1/activate') && m === 'PATCH', body: { ...inactive, is_active: true } },
    ])
    renderPage()
    const row = (await screen.findByText('Notes MCP')).closest('tr') as HTMLElement
    expect(within(row).getByTitle('Edit server')).toBeInTheDocument()
    expect(within(row).getByTitle('Delete server')).toBeInTheDocument()
    await userEvent.click(within(row).getByRole('switch', { name: 'Toggle Notes MCP active' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH' && c.url.endsWith('/srv-1/activate'))).toBe(true))
  })

  it('deactivates an active personal server', async () => {
    const active = server({ auth_type: 'none' })
    stubFetch([
      ...baseRoutes('member', [active], { mine: [active] }),
      { match: (u, m) => u.endsWith('/srv-1/deactivate') && m === 'PATCH', body: { ...active, is_active: false } },
    ])
    renderPage()
    const row = (await screen.findByText('Notes MCP')).closest('tr') as HTMLElement
    await userEvent.click(within(row).getByRole('switch', { name: 'Toggle Notes MCP active' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH' && c.url.endsWith('/srv-1/deactivate'))).toBe(true))
  })

  it('offers no Connect for an inactive oauth_user server', async () => {
    stubFetch([
      ...baseRoutes('member', [], { mine: [server({ is_active: false })] }),
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET', body: { server_id: 'srv-1', status: 'not_connected' } },
    ])
    renderPage()
    expect(await screen.findByText('Not connected')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Connect' })).not.toBeInTheDocument()
  })
})

describe('edit oauth_user server', () => {
  const manual = server({ oauth_client_mode: 'manual', oauth_client_id: 'cid', oauth_scopes: 'read', has_oauth_client_secret: true })

  async function openEdit(srv: Record<string, unknown> = manual) {
    stubFetch([
      ...baseRoutes('member', [], { mine: [srv] }),
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET', body: { server_id: 'srv-1', status: 'not_connected' } },
      { match: (u, m) => u.endsWith('/srv-1') && m === 'PATCH', body: srv },
      { match: (u, m) => u.endsWith('/oauth/discover') && m === 'POST', body: { issuer: 'i', scopes: '', client_mode: 'dcr', redirect_uri: 'https://x/cb' } },
    ])
    renderPage()
    await userEvent.click(await screen.findByTitle('Edit server'))
    const dialog = (await screen.findByRole('heading', { name: /edit mcp server/i })).closest('[role="dialog"]') as HTMLElement
    await userEvent.click(within(dialog).getByRole('button', { name: /advanced/i }))
    return dialog
  }

  const patchBody = () => JSON.parse(calls.find((c) => c.method === 'PATCH')?.body ?? '{}')

  it('sends the url with a new client secret', async () => {
    const dialog = await openEdit()
    setField(within(dialog).getByLabelText(/client secret/i), 's3cret')
    await userEvent.click(within(dialog).getByRole('button', { name: /save changes/i }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    expect(patchBody()).toEqual({ oauth_client_secret: 's3cret', url: 'https://notes.example.com/mcp' })
  })

  it('sends an explicit empty string to clear the scopes', async () => {
    const dialog = await openEdit()
    await userEvent.clear(within(dialog).getByRole('textbox', { name: /scopes/i }))
    await userEvent.click(within(dialog).getByRole('button', { name: /save changes/i }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    expect(patchBody()).toEqual({ oauth_scopes: '' })
  })

  it('does not send a cleared client id', async () => {
    const dialog = await openEdit()
    await userEvent.clear(within(dialog).getByRole('textbox', { name: /client id/i }))
    await userEvent.click(within(dialog).getByRole('button', { name: /save changes/i }))
    expect(await within(dialog).findByText(/cannot be cleared here/i)).toBeInTheDocument()
    expect(calls.some((c) => c.method === 'PATCH')).toBe(false)
  })

  it('resets to automatic registration through discovery', async () => {
    const dialog = await openEdit()
    await userEvent.click(within(dialog).getByRole('button', { name: /use automatic client registration/i }))
    const confirm = (await screen.findAllByRole('heading', { name: /use automatic client registration/i }))[0].closest('[role="dialog"]') as HTMLElement
    await userEvent.click(within(confirm).getByRole('button', { name: /remove client/i }))
    await waitFor(() => expect(calls.some((c) => c.url.endsWith('/oauth/discover'))).toBe(true))
    expect(JSON.parse(calls.find((c) => c.url.endsWith('/oauth/discover'))?.body ?? '{}')).toEqual({ reset_client: true })
  })
})

describe('last small round', () => {
  const manual = server({ oauth_client_mode: 'manual', oauth_client_id: 'cid', oauth_scopes: 'read', has_oauth_client_secret: true })
  const conn = (status: string): Route => ({
    match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET',
    body: { server_id: 'srv-1', status },
  })

  it('disables the client reset while the form has other unsaved changes', async () => {
    stubFetch([...baseRoutes('member', [], { mine: [manual] }), conn('not_connected')])
    renderPage()
    await userEvent.click(await screen.findByTitle('Edit server'))
    const dialog = (await screen.findByRole('heading', { name: /edit mcp server/i })).closest('[role="dialog"]') as HTMLElement
    await userEvent.click(within(dialog).getByRole('button', { name: /advanced/i }))
    const reset = within(dialog).getByRole('button', { name: /use automatic client registration/i })
    expect(reset).toBeEnabled()
    setField(within(dialog).getByRole('textbox', { name: /^name$/i }), 'Notes MCP 2')
    expect(reset).toBeDisabled()
    expect(within(dialog).getByText(/save or discard your other changes first/i)).toBeInTheDocument()
  })

  it('uses the long timeout for editing an oauth_user server and for Rediscover', async () => {
    const timeout = vi.spyOn(AbortSignal, 'timeout')
    stubFetch([
      ...baseRoutes('member', [], { mine: [manual] }),
      conn('not_connected'),
      { match: (u, m) => u.endsWith('/srv-1') && m === 'PATCH', body: manual },
      { match: (u, m) => u.endsWith('/oauth/discover') && m === 'POST', body: { issuer: 'i', scopes: '', client_mode: 'manual', redirect_uri: 'https://x/cb' } },
    ])
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: /expand row/i }))
    await userEvent.click(await screen.findByRole('button', { name: 'Rediscover' }))
    await screen.findByText('Discovery updated')
    expect(timeout).toHaveBeenCalledWith(65_000)
    timeout.mockClear()
    await userEvent.click(screen.getByTitle('Edit server'))
    const dialog = (await screen.findByRole('heading', { name: /edit mcp server/i })).closest('[role="dialog"]') as HTMLElement
    setField(within(dialog).getByRole('textbox', { name: /^name$/i }), 'Notes MCP 2')
    await userEvent.click(within(dialog).getByRole('button', { name: /save changes/i }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    expect(timeout).toHaveBeenCalledWith(65_000)
    timeout.mockRestore()
  })

  it('refreshes the tool list of a server after it was updated', async () => {
    const plain = server({ auth_type: 'none' })
    stubFetch([
      ...baseRoutes('member', [], { mine: [plain] }),
      { match: (u, m) => u.endsWith('/srv-1') && m === 'PATCH', body: plain },
    ])
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: /expand row/i }))
    const toolCalls = () => calls.filter((c) => c.url.endsWith('/srv-1/tools')).length
    await waitFor(() => expect(toolCalls()).toBe(1))
    await userEvent.click(screen.getByRole('switch', { name: 'Toggle Notes MCP Code Mode' }))
    await waitFor(() => expect(toolCalls()).toBe(2))
  })

  it('disables Rediscover on an inactive server', async () => {
    stubFetch([...baseRoutes('member', [], { mine: [server({ is_active: false })] }), conn('not_connected')])
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: /expand row/i }))
    expect(await screen.findByRole('button', { name: 'Rediscover' })).toBeDisabled()
  })

  it('looks the status up with its own request on the callback landing', async () => {
    stubFetch([...baseRoutes('member', [], { mine: [server()] }), conn('connected')])
    renderPage('/mcp-servers?oauth=connected&server=srv-1')
    expect(await screen.findByText('Account connected')).toBeInTheDocument()
    const statusCalls = calls.filter((c) => c.method === 'GET' && c.url.endsWith('/srv-1/oauth/connection'))
    expect(statusCalls.length).toBeGreaterThanOrEqual(1)
  })
})

describe('Rediscover', () => {
  async function openRow(discover: { status?: number; body: unknown }, srv = server()) {
    stubFetch([
      ...baseRoutes('member', [], { mine: [srv] }),
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET', body: { server_id: 'srv-1', status: 'not_connected' } },
      { match: (u, m) => u.endsWith('/oauth/discover') && m === 'POST', ...discover },
    ])
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: /expand row/i }))
    await userEvent.click(await screen.findByRole('button', { name: 'Rediscover' }))
  }

  it('confirms success', async () => {
    await openRow({ body: { issuer: 'i', scopes: 'read', client_mode: 'cimd', redirect_uri: 'https://x/cb' } })
    expect(await screen.findByText('Discovery updated')).toBeInTheDocument()
  })

  it('tells the admin to register a changed redirect URI', async () => {
    await openRow({ body: { issuer: 'i', scopes: '', client_mode: 'manual', redirect_uri: 'https://new/cb', redirect_uri_changed: true } })
    expect(await screen.findByText(/redirect uri changed: register https:\/\/new\/cb/i)).toBeInTheDocument()
  })

  it('shows the 409 server_changed message', async () => {
    await openRow({ status: 409, body: { error: { code: 'server_changed', message: 'x' } } })
    expect(await screen.findByText(/changed while discovery was running/i)).toBeInTheDocument()
  })

  it('shows the 409 oauth_not_ready message', async () => {
    await openRow({ status: 409, body: { error: { code: 'oauth_not_ready', message: 'the OAuth configuration of this server is incomplete or outdated; run discovery again' } } })
    expect(await screen.findByText(/incomplete or outdated/i)).toBeInTheDocument()
  })
})

describe('shared oauth_user server without Pro', () => {
  it('disables Connect and Rediscover with a Requires Pro hint', async () => {
    const shared = server({ scope: 'org', owner_user_id: undefined })
    stubFetch([
      ...baseRoutes('org_admin', [shared]),
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET', body: { server_id: 'srv-1', status: 'not_connected' } },
    ])
    renderPage()
    const connect = await screen.findByRole('button', { name: 'Connect' })
    expect(connect).toBeDisabled()
    expect(screen.getAllByText('Requires Pro').length).toBeGreaterThan(0)
    await userEvent.click(screen.getByRole('button', { name: /expand row/i }))
    expect(await screen.findByRole('button', { name: 'Rediscover' })).toBeDisabled()
  })
})

describe('create dialog behaviour', () => {
  async function pick(dialog: HTMLElement, label: RegExp, option: string) {
    await userEvent.click(within(dialog).getByRole('combobox', { name: label }))
    await userEvent.click(await screen.findByRole('option', { name: option }))
  }

  it('resets the auth type when switching to a shared scope without Pro', async () => {
    stubFetch(baseRoutes('org_admin', []))
    renderPage()
    const dialog = await openAddDialog()
    await pick(dialog, /scope/i, 'Only me')
    await userEvent.click(within(dialog).getByRole('tab', { name: /sign in with oauth/i }))
    expect(within(dialog).getByRole('tab', { name: /sign in with oauth/i })).toHaveAttribute('aria-selected', 'true')
    await pick(dialog, /scope/i, 'Organization')
    expect(within(dialog).getByRole('tab', { name: 'None' })).toHaveAttribute('aria-selected', 'true')
  })

  it('does not offer Only me to a system admin without an org', async () => {
    stubFetch([
      { match: (u, m) => u.endsWith('/api/v1/me') && m === 'GET', body: { id: 'u', email: 'a@b', display_name: 'A', role: 'system_admin', is_system_admin: true, mcp_personal_servers_enabled: false } },
      { match: (u, m) => u.endsWith('/api/v1/mcp-servers') && m === 'GET', body: [] },
      { match: (u) => u.includes('/mcp-servers/health'), body: [] },
      { match: (u) => u.endsWith('/license'), body: { edition: 'community', valid: true, features: [] } },
    ])
    renderPage()
    const dialog = await openAddDialog()
    await userEvent.click(within(dialog).getByRole('combobox', { name: /scope/i }))
    await screen.findByRole('option', { name: 'Global' })
    expect(screen.queryByRole('option', { name: 'Only me' })).not.toBeInTheDocument()
  })

  it('hides a stale check result once the URL changes', async () => {
    stubFetch([
      ...baseRoutes('member', []),
      { match: (u, m) => u.endsWith('/mcp-servers/oauth-check') && m === 'POST', body: { issuer: 'https://auth.example.com', scopes: 'r', client_mode: 'dcr', redirect_uri: 'https://x/cb' } },
    ])
    renderPage()
    const dialog = await openAddDialog()
    const url = within(dialog).getByRole('textbox', { name: /^url$/i })
    setField(url, 'https://a.example.com/mcp')
    await userEvent.click(within(dialog).getByRole('tab', { name: /sign in with oauth/i }))
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    expect(await within(dialog).findByTestId('oauth-discovery')).toBeInTheDocument()
    setField(url, 'https://a.example.com/mcpx')
    expect(within(dialog).queryByTestId('oauth-discovery')).not.toBeInTheDocument()
  })
})

describe('ConnectedAccountsSection', () => {
  function renderSection() {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    return render(
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <ConnectedAccountsSection />
        </ToastProvider>
      </QueryClientProvider>,
    )
  }

  it('lists connected accounts with scopes and status', async () => {
    stubFetch([
      {
        match: (u) => u.endsWith('/me/mcp-connections'),
        body: [
          { server_id: 'a', name: 'Notes MCP', alias: 'notes', scope: 'user', status: 'connected', scopes: 'read write', connected_at: '2024-05-01T10:00:00Z' },
          { server_id: 'b', name: 'Wiki', alias: 'wiki', scope: 'org', status: 'refresh_failed', scopes: '' },
        ],
      },
    ])
    renderSection()
    expect(await screen.findByText('Notes MCP')).toBeInTheDocument()
    expect(screen.getByText('read write')).toBeInTheDocument()
    expect(screen.getByText('Connected')).toBeInTheDocument()
    expect(screen.getByText('Needs reconnect')).toBeInTheDocument()
    expect(screen.getByText('Personal')).toBeInTheDocument()
  })

  it('reconnects through the authorization URL and disconnects after confirmation', async () => {
    const assign = vi.fn()
    const realLocation = window.location
    Object.defineProperty(window, 'location', { configurable: true, value: { ...realLocation, assign } })
    try {
      stubFetch([
        {
          match: (u, m) => u.endsWith('/me/mcp-connections') && m === 'GET',
          body: [
            { server_id: 'a', name: 'Notes MCP', alias: 'notes', scope: 'user', status: 'connected' },
            { server_id: 'b', name: 'Wiki', alias: 'wiki', scope: 'user', status: 'refresh_failed' },
            { server_id: 'c', name: 'Old', alias: 'old', scope: 'user', status: 'refresh_failed', is_active: false },
          ],
        },
        { match: (u, m) => u.endsWith('/b/oauth/connect') && m === 'POST', body: { authorization_url: 'https://auth.example.com/a', expires_at: '' } },
        { match: (u, m) => u.endsWith('/a/oauth/connection') && m === 'DELETE', status: 204 },
      ])
      renderSection()
      await screen.findByText('Notes MCP')
      expect(screen.getAllByRole('button', { name: 'Reconnect' })).toHaveLength(1)
      await userEvent.click(screen.getByRole('button', { name: 'Reconnect' }))
      await waitFor(() => expect(assign).toHaveBeenCalledWith('https://auth.example.com/a'))
      await userEvent.click(screen.getAllByRole('button', { name: 'Disconnect' })[0])
      const dialog = (await screen.findByRole('heading', { name: /disconnect account/i })).closest('[role="dialog"]') as HTMLElement
      await userEvent.click(within(dialog).getByRole('button', { name: 'Disconnect' }))
      await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.url.endsWith('/a/oauth/connection'))).toBe(true))
    } finally {
      Object.defineProperty(window, 'location', { configurable: true, value: realLocation })
    }
  })

  it('shows an empty message', async () => {
    stubFetch([{ match: (u) => u.endsWith('/me/mcp-connections'), body: [] }])
    renderSection()
    expect(await screen.findByText('No connected accounts')).toBeInTheDocument()
  })
})

describe('PersonalMCPServersToggle', () => {
  const org = { id: 'org-1', mcp_personal_servers_enabled: true } as OrgResponse

  function renderToggle(value: OrgResponse) {
    const queryClient = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
    return render(
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <PersonalMCPServersToggle org={value} />
        </ToastProvider>
      </QueryClientProvider>,
    )
  }

  it('sends the flag when switched off', async () => {
    stubFetch([{ match: (_u, m) => m === 'PATCH', body: { ...org, mcp_personal_servers_enabled: false } }])
    renderToggle(org)
    const toggle = screen.getByRole('switch', { name: /members can add personal mcp servers/i })
    await userEvent.click(toggle)
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    const patch = calls.find((c) => c.method === 'PATCH')
    expect(patch?.url).toContain('/orgs/org-1')
    expect(JSON.parse(patch?.body ?? '{}')).toEqual({ mcp_personal_servers_enabled: false })
    expect(await screen.findByText('Personal MCP servers disabled')).toBeInTheDocument()
  })

  it('refreshes /me after the flag changes', async () => {
    stubFetch([{ match: (_u, m) => m === 'PATCH', body: { ...org, mcp_personal_servers_enabled: false } }])
    const queryClient = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
    const spy = vi.spyOn(queryClient, 'invalidateQueries')
    render(
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <PersonalMCPServersToggle org={org} />
        </ToastProvider>
      </QueryClientProvider>,
    )
    await userEvent.click(screen.getByRole('switch', { name: /members can add personal mcp servers/i }))
    await waitFor(() => expect(spy).toHaveBeenCalledWith({ queryKey: ['me'] }))
  })
})


describe('PersonalMCPServersAdmin', () => {
  function renderAdmin() {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    return render(
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <PersonalMCPServersAdmin orgId="org-1" />
        </ToastProvider>
      </QueryClientProvider>,
    )
  }
  const row = { id: 'p-1', alias: 'notes', name: 'Notes MCP', owner_user_id: 'user-9', owner_name: 'Olive Owner', owner_email: 'olive@example.com', is_active: true, created_at: '2024-05-01T10:00:00Z' }

  it('lists alias, name, owner and state without a URL or edit action', async () => {
    stubFetch([{ match: (u) => u.endsWith('/orgs/org-1/mcp-servers/personal'), body: [row] }])
    renderAdmin()
    expect(await screen.findByText('Notes MCP')).toBeInTheDocument()
    expect(screen.getByText('notes')).toBeInTheDocument()
    expect(screen.getByText('Active')).toBeInTheDocument()
    expect(screen.getByText('Olive Owner')).toBeInTheDocument()
    expect(screen.getByText('olive@example.com')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /edit/i })).not.toBeInTheDocument()
  })

  it('deletes after confirmation', async () => {
    stubFetch([
      { match: (u, m) => u.endsWith('/orgs/org-1/mcp-servers/personal') && m === 'GET', body: [row] },
      { match: (u, m) => u.endsWith('/mcp-servers/p-1') && m === 'DELETE', status: 204 },
    ])
    renderAdmin()
    await userEvent.click(await screen.findByRole('button', { name: 'Delete Notes MCP' }))
    const dialog = (await screen.findByRole('heading', { name: /delete personal mcp server/i })).closest('[role="dialog"]') as HTMLElement
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.url.endsWith('/api/v1/mcp-servers/p-1'))).toBe(true))
  })
})

describe('client registration choice', () => {
  async function pickRegistration(dialog: HTMLElement, label: RegExp) {
    await userEvent.click(within(dialog).getByRole('combobox', { name: /client registration/i }))
    await userEvent.click(await screen.findByRole('option', { name: label }))
  }

  async function openCreate(extra: Route[] = []) {
    stubFetch([...baseRoutes('member', []), ...extra])
    renderPage()
    // The page settles once the org's servers were requested; the dialog form resets before that.
    await waitFor(() => expect(calls.some((c) => c.url.includes('/orgs/org-1/mcp-servers'))).toBe(true))
    await screen.findByText(/no mcp servers configured/i)
    const dialog = await openAddDialog()
    // Set directly: the dialog moves focus on re-renders, which can swallow typed keystrokes.
    fireEvent.change(within(dialog).getByRole('textbox', { name: /^name$/i }), { target: { value: 'Notes' } })
    fireEvent.change(within(dialog).getByRole('textbox', { name: /^alias$/i }), { target: { value: 'notes' } })
    fireEvent.change(within(dialog).getByRole('textbox', { name: /^url$/i }), { target: { value: 'https://notes.example.com/mcp' } })
    await userEvent.click(within(dialog).getByRole('tab', { name: /sign in with oauth/i }))
    await userEvent.click(within(dialog).getByRole('button', { name: /advanced/i }))
    return dialog
  }

  it('sends the chosen registration on create', async () => {
    const dialog = await openCreate([
      { match: (u, m) => u.endsWith('/me/mcp-servers') && m === 'POST', body: server() },
    ])
    await pickRegistration(dialog, /dynamic registration/i)
    await userEvent.click(within(dialog).getByRole('button', { name: /add server/i }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(JSON.parse(calls.find((c) => c.method === 'POST')?.body ?? '{}').oauth_client_registration).toBe('dcr')
  })

  it('passes the selection to the check and shows mode, reason and the non-public note', async () => {
    const dialog = await openCreate([
      {
        match: (u, m) => u.endsWith('/mcp-servers/oauth-check') && m === 'POST',
        body: {
          issuer: 'https://auth.example.com',
          scopes: '',
          client_mode: 'dcr',
          redirect_uri: 'https://x/cb',
          oauth_client_registration: 'auto',
          client_metadata_public: false,
          client_mode_reason: 'Dynamic registration is used because no public URL is set.',
        },
      },
    ])
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    const info = await within(dialog).findByTestId('oauth-discovery')
    expect(info).toHaveTextContent('dcr')
    expect(within(info).getByTestId('oauth-mode-reason')).toHaveTextContent(/no public url/i)
    expect(within(info).getByTestId('oauth-metadata-note')).toBeInTheDocument()
    expect(JSON.parse(calls.find((c) => c.url.endsWith('/oauth-check'))?.body ?? '{}')).toEqual({
      url: 'https://notes.example.com/mcp',
      oauth_client_registration: 'auto',
    })
  })

  it('shows no note when the metadata document is usable', async () => {
    const dialog = await openCreate([
      {
        match: (u, m) => u.endsWith('/mcp-servers/oauth-check') && m === 'POST',
        body: { issuer: 'i', scopes: '', client_mode: 'cimd', redirect_uri: 'https://x/cb', client_metadata_public: true },
      },
    ])
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    await within(dialog).findByTestId('oauth-discovery')
    expect(within(dialog).queryByTestId('oauth-metadata-note')).not.toBeInTheDocument()
    expect(within(dialog).queryByTestId('oauth-mode-reason')).not.toBeInTheDocument()
  })

  it('surfaces oauth_client_required plainly on create', async () => {
    const dialog = await openCreate([
      {
        match: (u, m) => u.endsWith('/me/mcp-servers') && m === 'POST',
        status: 400,
        body: { error: { code: 'oauth_client_required', message: 'Enter a client ID: dynamic registration is not offered by this server.' } },
      },
    ])
    await userEvent.click(within(dialog).getByRole('button', { name: /add server/i }))
    expect(await screen.findByText(/enter a client id: dynamic registration/i)).toBeInTheDocument()
  })

  async function openEditWith(srv: Record<string, unknown>) {
    stubFetch([
      ...baseRoutes('member', [], { mine: [srv] }),
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET', body: { server_id: 'srv-1', status: 'not_connected' } },
      { match: (u, m) => u.endsWith('/srv-1') && m === 'PATCH', body: srv },
    ])
    renderPage()
    await userEvent.click(await screen.findByTitle('Edit server'))
    const dialog = (await screen.findByRole('heading', { name: /edit mcp server/i })).closest('[role="dialog"]') as HTMLElement
    await userEvent.click(within(dialog).getByRole('button', { name: /advanced/i }))
    return dialog
  }

  it('sends the registration on edit only when changed', async () => {
    const dialog = await openEditWith(server({ oauth_client_registration: 'cimd' }))
    expect(within(dialog).getByRole('combobox', { name: /client registration/i })).toHaveTextContent(/client metadata document/i)
    await pickRegistration(dialog, /dynamic registration/i)
    await userEvent.click(within(dialog).getByRole('button', { name: /save changes/i }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    expect(JSON.parse(calls.find((c) => c.method === 'PATCH')?.body ?? '{}')).toEqual({ oauth_client_registration: 'dcr' })
  })

  it('does not send the registration on edit when unchanged', async () => {
    const dialog = await openEditWith(server({ oauth_client_registration: 'cimd' }))
    await userEvent.clear(within(dialog).getByRole('textbox', { name: /scopes/i }))
    await userEvent.click(within(dialog).getByRole('button', { name: /save changes/i }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    expect(JSON.parse(calls.find((c) => c.method === 'PATCH')?.body ?? '{}')).toEqual({ oauth_scopes: '' })
  })

  const checkRoute = (status: number, body: unknown): Route => ({
    match: (u, m) => u.endsWith('/mcp-servers/oauth-check') && m === 'POST',
    status,
    body,
  })
  const checkBody = (calls0 = calls) => JSON.parse(calls0.filter((c) => c.url.endsWith('/oauth-check')).at(-1)?.body ?? '{}')

  it('sends the manual client id with the check', async () => {
    const dialog = await openCreate([
      checkRoute(200, { issuer: 'i', scopes: '', client_mode: 'manual', redirect_uri: 'https://x/cb' }),
    ])
    fireEvent.change(within(dialog).getByRole('textbox', { name: /client id/i }), { target: { value: ' my-client ' } })
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    await within(dialog).findByTestId('oauth-discovery')
    expect(checkBody()).toEqual({
      url: 'https://notes.example.com/mcp',
      oauth_client_registration: 'auto',
      oauth_client_id: 'my-client',
    })
  })

  it('shows the oauth_client_required message as the check error', async () => {
    const dialog = await openCreate([
      checkRoute(400, { error: { code: 'oauth_client_required', message: 'Enter a client ID: the server offers no automatic registration.' } }),
    ])
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(/enter a client id: the server offers no automatic/i)
    expect(within(dialog).queryByTestId('oauth-discovery')).not.toBeInTheDocument()
  })

  it('shows the redirect URI and issuer to register when a client is required', async () => {
    const dialog = await openCreate([
      checkRoute(400, {
        error: {
          code: 'oauth_client_required',
          message: 'Enter a client ID.',
          details: { issuer: 'https://auth.example.com', redirect_uri: 'https://voidllm.example.com/cb' },
        },
      }),
    ])
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    const hint = await within(dialog).findByTestId('oauth-register-hint')
    expect(hint).toHaveTextContent(/register this redirect uri with the provider, then enter the client id under advanced/i)
    expect(hint).toHaveTextContent('https://voidllm.example.com/cb')
    expect(hint).toHaveTextContent('https://auth.example.com')
  })

  it('hides the check result when the registration or the client id changes', async () => {
    const dialog = await openCreate([
      checkRoute(200, { issuer: 'i', scopes: '', client_mode: 'dcr', redirect_uri: 'https://x/cb' }),
    ])
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    await within(dialog).findByTestId('oauth-discovery')
    await pickRegistration(dialog, /client metadata document/i)
    expect(within(dialog).queryByTestId('oauth-discovery')).not.toBeInTheDocument()
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    await within(dialog).findByTestId('oauth-discovery')
    fireEvent.change(within(dialog).getByRole('textbox', { name: /client id/i }), { target: { value: 'c' } })
    expect(within(dialog).queryByTestId('oauth-discovery')).not.toBeInTheDocument()
  })

  it('ignores a check response that arrives after the inputs changed', async () => {
    let release: () => void = () => undefined
    const gate = new Promise<void>((resolve) => { release = resolve })
    stubFetch([...baseRoutes('member', [])])
    const base = globalThis.fetch as unknown as (i: RequestInfo | URL, init?: RequestInit) => Promise<unknown>
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).endsWith('/oauth-check')) {
        await gate
        return { ok: true, status: 200, statusText: 'ok', json: () => Promise.resolve({ issuer: 'i', scopes: '', client_mode: 'dcr', redirect_uri: 'https://x/cb' }) }
      }
      return base(input, init)
    }))
    renderPage()
    await waitFor(() => expect(calls.some((c) => c.url.includes('/orgs/org-1/mcp-servers'))).toBe(true))
    await screen.findByText(/no mcp servers configured/i)
    const dialog = await openAddDialog()
    fireEvent.change(within(dialog).getByRole('textbox', { name: /^url$/i }), { target: { value: 'https://notes.example.com/mcp' } })
    await userEvent.click(within(dialog).getByRole('tab', { name: /sign in with oauth/i }))
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    fireEvent.change(within(dialog).getByRole('textbox', { name: /^url$/i }), { target: { value: 'https://other.example.com/mcp' } })
    release()
    await waitFor(() => expect(within(dialog).getByRole('button', { name: /check server/i })).toBeEnabled())
    expect(within(dialog).queryByTestId('oauth-discovery')).not.toBeInTheDocument()
  })

  it('warns neutrally when forced client metadata may be unreachable', async () => {
    const dialog = await openCreate([
      checkRoute(200, {
        issuer: 'i', scopes: '', client_mode: 'cimd', redirect_uri: 'https://x/cb',
        oauth_client_registration: 'cimd', client_metadata_public: false, client_mode_reason: 'Client metadata document was selected.',
      }),
    ])
    await pickRegistration(dialog, /client metadata document/i)
    await userEvent.click(within(dialog).getByRole('button', { name: /check server/i }))
    const info = await within(dialog).findByTestId('oauth-discovery')
    expect(info).toHaveTextContent('cimd')
    const note = within(info).getByTestId('oauth-metadata-note')
    expect(note).toHaveTextContent(/client metadata document may not be reachable by the authorization server/i)
    expect(note).not.toHaveTextContent(/cannot be used|this voidllm/i)
  })

  it('shows the server message when Connect reports that registration changed', async () => {
    stubFetch([
      ...baseRoutes('member', [server()]),
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET', body: { server_id: 'srv-1', status: 'not_connected' } },
      {
        match: (u, m) => u.endsWith('/oauth/connect') && m === 'POST',
        status: 409,
        body: { error: { code: 'oauth_not_ready', message: 'client registration changed, run discovery again' } },
      },
    ])
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: 'Connect' }))
    expect(await screen.findByText(/client registration changed, run discovery again/i)).toBeInTheDocument()
  })

  it('shows the stored registration in the expanded row', async () => {
    stubFetch([
      ...baseRoutes('member', [], { mine: [server({ oauth_client_registration: 'dcr' })] }),
      { match: (u, m) => u.endsWith('/oauth/connection') && m === 'GET', body: { server_id: 'srv-1', status: 'not_connected' } },
    ])
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: /expand row/i }))
    const info = await screen.findByTestId('oauth-discovery')
    expect(info).toHaveTextContent(/client registration/i)
    expect(info).toHaveTextContent('Dynamic registration')
  })
})
