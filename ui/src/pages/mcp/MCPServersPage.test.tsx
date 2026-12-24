import { screen, waitFor, within, fireEvent } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach, onTestFinished } from 'vitest'
import { openCreatePage, openServerPage, renderMCP, singleServer } from './testHarness'
import { stubCopyCommand } from '../../test/insecureContext'

// ---------------------------------------------------------------------------
// Types used in mocks (mirror the production types)
// ---------------------------------------------------------------------------

interface MockMCPServerResponse {
  id: string
  name: string
  alias: string
  url: string
  auth_type: string
  auth_header?: string
  oauth_token_url?: string
  oauth_client_id?: string
  oauth_scopes?: string
  source: string
  scope: string
  org_id?: string
  team_id?: string
  is_active: boolean
  code_mode_enabled: boolean
  protocol_version: string
  has_auth_token?: boolean
  has_oauth_client_secret?: boolean
  created_at: string
  updated_at: string
}

// ---------------------------------------------------------------------------
// Test fixtures
// ---------------------------------------------------------------------------

function makeServer(overrides: Partial<MockMCPServerResponse> = {}): MockMCPServerResponse {
  return {
    id: 'server-1',
    name: 'GitHub MCP',
    alias: 'github-mcp',
    url: 'https://mcp.example.com/sse',
    auth_type: 'none',
    source: 'api',
    scope: 'org',
    org_id: 'org-1',
    is_active: true,
    code_mode_enabled: false,
    protocol_version: 'auto',
    created_at: '2024-01-01T00:00:00Z',
    updated_at: '2024-01-01T00:00:00Z',
    ...overrides,
  }
}

const MOCK_ME = {
  id: 'user-1',
  email: 'admin@example.com',
  display_name: 'Org Admin',
  role: 'org_admin',
  org_id: 'org-1',
  is_system_admin: false,
}

const MOCK_TEAMS = { data: [], has_more: false }

// ---------------------------------------------------------------------------
// Render helpers
// ---------------------------------------------------------------------------

function renderMCPServersPage() {
  return renderMCP()
}

// ---------------------------------------------------------------------------
// Fetch mock helpers
// ---------------------------------------------------------------------------

type FetchMockEntry = {
  matcher: (url: string) => boolean
  response: unknown
  method?: string
}

function setupFetchMock(entries: FetchMockEntry[], capturedBodies?: Map<string, string>) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input.toString()
    const method = (init?.method ?? 'GET').toUpperCase()

    const entry = entries.find(
      (e) => e.matcher(url) && (!e.method || e.method.toUpperCase() === method),
    )

    if (entry) {
      if (capturedBodies && init?.body) {
        capturedBodies.set(`${method}:${url}`, init.body as string)
      }
      return {
        ok: true,
        status: 200,
        json: () => Promise.resolve(entry.response),
      }
    }

    if (url.endsWith('/tools')) return { ok: true, status: 200, json: () => Promise.resolve([]) }

    const list = entries.find((e) => e.matcher('/api/v1/orgs/org-1/mcp-servers'))?.response
    const one = singleServer(method, url, list)
    if (one) return { ok: true, status: 200, json: () => Promise.resolve(one) }

    // Default fallthrough for unmatched requests
    return {
      ok: true,
      status: 200,
      json: () => Promise.resolve({}),
    }
  }))
}

function defaultEntries(servers: MockMCPServerResponse[] = [makeServer()]): FetchMockEntry[] {
  return [
    {
      matcher: (u) => u.includes('/api/v1/me'),
      method: 'GET',
      response: MOCK_ME,
    },
    {
      matcher: (u) => u.includes('/api/v1/orgs/org-1/mcp-servers'),
      method: 'GET',
      response: servers,
    },
    {
      matcher: (u) => u.includes('/api/v1/orgs/org-1/teams'),
      method: 'GET',
      response: MOCK_TEAMS,
    },
    {
      matcher: (u) => u.includes('/api/v1/mcp-servers/health'),
      method: 'GET',
      response: [],
    },
    {
      matcher: (u) => u.includes('/api/v1/mcp-servers/protocol-versions'),
      method: 'GET',
      response: { supported_protocol_versions: ['2026-07-28', '2025-11-25', '2025-06-18', '2025-03-26'], code_mode_enabled: true },
    },
  ]
}

// ---------------------------------------------------------------------------
// Page helpers
// ---------------------------------------------------------------------------

/** Clicks a button of the form. */
async function submitForm(page: HTMLElement, buttonName: string | RegExp) {
  await userEvent.click(within(page).getByRole('button', { name: buttonName }))
}

/** Fills the required Name/Alias/URL fields on the create page. */
async function fillRequiredCreateFields(page: HTMLElement) {
  await userEvent.type(within(page).getByRole('textbox', { name: /^name$/i }), 'My MCP Server')
  await userEvent.type(within(page).getByRole('textbox', { name: /alias/i }), 'my-mcp-server')
  await userEvent.type(within(page).getByRole('textbox', { name: /^url$/i }), 'https://mcp.example.com/sse')
}

/** Finds the Protocol Version combobox inside the form. */
function getProtocolVersionSelect(page: HTMLElement): HTMLElement {
  return within(page).getByRole('combobox', { name: /protocol version/i })
}

// ---------------------------------------------------------------------------
// Tests: MCP server create page — Protocol Version field
// ---------------------------------------------------------------------------

describe('MCP server create page — Protocol Version field', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('renders the field with "Auto-detect" preselected', async () => {
    setupFetchMock(defaultEntries())
    renderMCPServersPage()

    const page = await openCreatePage()
    const select = getProtocolVersionSelect(page)
    expect(select).toHaveTextContent(/auto-detect/i)
  })

  it('offers auto-detect plus every version the server reports', async () => {
    setupFetchMock(defaultEntries())
    renderMCPServersPage()

    const page = await openCreatePage()
    const select = getProtocolVersionSelect(page)
    await userEvent.click(select)

    expect(screen.getByRole('option', { name: /auto-detect \(recommended\)/i })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '2026-07-28' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '2025-11-25' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '2025-06-18' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '2025-03-26' })).toBeInTheDocument()
  })

  it('takes the protocol version options from the server, not a hardcoded list', async () => {
    setupFetchMock([
      {
        matcher: (u) => u.includes('/api/v1/mcp-servers/protocol-versions'),
        method: 'GET',
        response: { supported_protocol_versions: ['2027-01-01', '2026-07-28'] },
      },
      ...defaultEntries(),
    ])
    renderMCPServersPage()

    const page = await openCreatePage()
    const select = getProtocolVersionSelect(page)
    await userEvent.click(select)

    expect(await screen.findByRole('option', { name: '2027-01-01' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '2026-07-28' })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: '2025-03-26' })).not.toBeInTheDocument()
  })

  it('offers auto-detect and the pinned version while the version list is unavailable', async () => {
    const server = makeServer({ id: 'server-1', name: 'GitHub MCP', protocol_version: '2025-11-25' })
    setupFetchMock([
      {
        matcher: (u) => u.includes('/api/v1/mcp-servers/protocol-versions'),
        method: 'GET',
        response: {},
      },
      ...defaultEntries([server]),
    ])
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    const select = getProtocolVersionSelect(page)
    expect(select).toHaveTextContent('2025-11-25')
    await userEvent.click(select)

    expect(screen.getByRole('option', { name: /auto-detect \(recommended\)/i })).toBeInTheDocument()
    expect(screen.getAllByRole('option', { name: '2025-11-25' }).length).toBeGreaterThan(0)
    expect(screen.queryByRole('option', { name: '2025-03-26' })).not.toBeInTheDocument()
  })

  it('sends protocol_version "auto" when left untouched', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/mcp-servers'),
          method: 'POST',
          response: makeServer({ id: 'new-server' }),
        },
        ...defaultEntries(),
      ],
      capturedBodies,
    )
    renderMCPServersPage()

    const page = await openCreatePage()
    await fillRequiredCreateFields(page)
    await submitForm(page, /add server/i)

    await waitFor(() => expect(capturedBodies.has('POST:/api/v1/orgs/org-1/mcp-servers')).toBe(true))
    const body = JSON.parse(capturedBodies.get('POST:/api/v1/orgs/org-1/mcp-servers')!)
    expect(body.protocol_version).toBe('auto')
  })

  it('sends the selected protocol_version revision', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/mcp-servers'),
          method: 'POST',
          response: makeServer({ id: 'new-server' }),
        },
        ...defaultEntries(),
      ],
      capturedBodies,
    )
    renderMCPServersPage()

    const page = await openCreatePage()
    await fillRequiredCreateFields(page)

    const select = getProtocolVersionSelect(page)
    await userEvent.click(select)
    await userEvent.click(screen.getByRole('option', { name: '2025-06-18' }))

    await submitForm(page, /add server/i)

    await waitFor(() => expect(capturedBodies.has('POST:/api/v1/orgs/org-1/mcp-servers')).toBe(true))
    const body = JSON.parse(capturedBodies.get('POST:/api/v1/orgs/org-1/mcp-servers')!)
    expect(body.protocol_version).toBe('2025-06-18')
  })

  it('shows helper text explaining the field is an override for auto-detection', async () => {
    setupFetchMock(defaultEntries())
    renderMCPServersPage()

    await openCreatePage()

    expect(
      screen.getByText(/auto-detects which mcp revision this server speaks/i),
    ).toBeInTheDocument()
  })
})

// ---------------------------------------------------------------------------
// Tests: MCP server page — Protocol Version field
// ---------------------------------------------------------------------------

describe('MCP server page — Protocol Version field', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it("initializes with the server's saved protocol_version", async () => {
    const server = makeServer({ id: 'server-1', name: 'GitHub MCP', protocol_version: '2025-11-25' })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    const select = getProtocolVersionSelect(page)
    expect(select).toHaveTextContent('2025-11-25')
  })

  it('falls back to "Auto-detect" when the server has no protocol_version set', async () => {
    const server = makeServer({ id: 'server-1', name: 'GitHub MCP', protocol_version: '' })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    const select = getProtocolVersionSelect(page)
    expect(select).toHaveTextContent(/auto-detect/i)
  })

  it('does NOT include protocol_version in the PATCH payload when left unchanged', async () => {
    const capturedBodies = new Map<string, string>()
    const server = makeServer({ id: 'server-1', name: 'GitHub MCP', protocol_version: '2025-06-18' })
    setupFetchMock(
      [
        ...defaultEntries([server]),
        {
          matcher: (u) => u.includes('/api/v1/mcp-servers/server-1'),
          method: 'PATCH',
          response: { ...server, name: 'GitHub MCP Renamed' },
        },
      ],
      capturedBodies,
    )
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')

    // Change an unrelated field only — leave Protocol Version untouched
    const nameInput = within(page).getByRole('textbox', { name: /^name$/i })
    await userEvent.clear(nameInput)
    await userEvent.type(nameInput, 'GitHub MCP Renamed')

    await submitForm(page, /save changes/i)

    await waitFor(() => expect(capturedBodies.has('PATCH:/api/v1/mcp-servers/server-1')).toBe(true))
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/mcp-servers/server-1')!)
    expect(body).not.toHaveProperty('protocol_version')
    expect(body.name).toBe('GitHub MCP Renamed')
  })

  it('includes protocol_version in the PATCH payload when changed', async () => {
    const capturedBodies = new Map<string, string>()
    const server = makeServer({ id: 'server-1', name: 'GitHub MCP', protocol_version: 'auto' })
    setupFetchMock(
      [
        ...defaultEntries([server]),
        {
          matcher: (u) => u.includes('/api/v1/mcp-servers/server-1'),
          method: 'PATCH',
          response: { ...server, protocol_version: '2026-07-28' },
        },
      ],
      capturedBodies,
    )
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    const select = getProtocolVersionSelect(page)
    await userEvent.click(select)
    await userEvent.click(screen.getByRole('option', { name: '2026-07-28' }))

    await submitForm(page, /save changes/i)

    await waitFor(() => expect(capturedBodies.has('PATCH:/api/v1/mcp-servers/server-1')).toBe(true))
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/mcp-servers/server-1')!)
    expect(body.protocol_version).toBe('2026-07-28')
    // No other field was touched
    expect(Object.keys(body)).toEqual(['protocol_version'])
  })

  it('shows helper text explaining the field is an override for auto-detection', async () => {
    const server = makeServer({ id: 'server-1', name: 'GitHub MCP' })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    await openServerPage('GitHub MCP')

    expect(
      screen.getByText(/auto-detects which mcp revision this server speaks/i),
    ).toBeInTheDocument()
  })
})

describe('MCP server page - client config format', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    setupFetchMock([
      { matcher: (u) => u.endsWith('/tools'), method: 'GET', response: [] },
      ...defaultEntries(),
    ])
  })

  async function openConfig() {
    renderMCPServersPage()
    await openServerPage('GitHub MCP')
    await userEvent.click(await screen.findByRole('button', { name: /client config/i }))
  }

  function snippet(): Record<string, Record<string, Record<string, unknown>>> {
    const pre = document.querySelector('pre')
    if (!pre) throw new Error('snippet not found')
    return JSON.parse(pre.textContent ?? '') as Record<string, Record<string, Record<string, unknown>>>
  }

  it('defaults to Claude Code with type http, url and headers', async () => {
    await openConfig()
    const entry = snippet().mcpServers['github-mcp']
    expect(screen.getByRole('tab', { name: 'Claude Code' })).toHaveAttribute('aria-selected', 'true')
    expect(entry.type).toBe('http')
    expect(entry.url).toContain('/api/v1/mcp/github-mcp')
    expect(entry.headers).toBeDefined()
  })

  it('switches to Cursor format without type', async () => {
    await openConfig()
    await userEvent.click(screen.getByRole('tab', { name: 'Cursor' }))
    const entry = snippet().mcpServers['github-mcp']
    expect(entry).not.toHaveProperty('type')
    expect(entry.url).toContain('/api/v1/mcp/github-mcp')
    expect(entry.headers).toBeDefined()
  })
})

// ---------------------------------------------------------------------------
// Tests: MCP server page - credential notice
// ---------------------------------------------------------------------------

/** Appends text to an input in one change event (typing races the dialog's focus handling). */
function appendTo(input: HTMLElement, suffix: string) {
  fireEvent.change(input, { target: { value: (input as HTMLInputElement).value + suffix } })
}

describe('MCP server page - credential notice', () => {
  const notice = /stored credentials are removed unless you enter them again/i

  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('is hidden until the URL is edited on a server with credentials', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'bearer' })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    expect(within(page).queryByText(notice)).not.toBeInTheDocument()

    appendTo(within(page).getByRole('textbox', { name: /^url$/i }), '/other')
    expect(await within(page).findByText(notice)).toBeInTheDocument()
  })

  it('is hidden when the server has no authentication', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'none' })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    appendTo(within(page).getByRole('textbox', { name: /^url$/i }), '/other')
    expect(within(page).queryByText(notice)).not.toBeInTheDocument()
  })

  it('appears when the OAuth token URL is edited', async () => {
    const server = makeServer({
      name: 'GitHub MCP',
      auth_type: 'oauth',
      oauth_token_url: 'https://auth.example.com/token',
      oauth_client_id: 'cid',
    })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    expect(within(page).queryByText(notice)).not.toBeInTheDocument()

    appendTo(within(page).getByRole('textbox', { name: /token url/i }), 'x')
    expect(await within(page).findByText(notice)).toBeInTheDocument()
  })
})

describe('MCP server page - credential notice edge cases', () => {
  const notice = /stored credentials are removed/i

  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('asks for the token of the new destination when the URL is edited', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'bearer', has_auth_token: true })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    expect(await within(page).findByPlaceholderText(/leave empty to keep current/i)).toBeInTheDocument()

    appendTo(within(page).getByRole('textbox', { name: /^url$/i }), '/other')
    expect(await within(page).findByPlaceholderText(/enter the token for the new destination/i)).toBeInTheDocument()
  })

  it('shows the notice when the URL changes while switching authentication to none', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'bearer', has_auth_token: true })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    appendTo(within(page).getByRole('textbox', { name: /^url$/i }), '/other')
    await userEvent.click(within(page).getByRole('tab', { name: /^none$/i }))
    expect(await within(page).findByText(notice)).toBeInTheDocument()
  })

  it('is hidden when the server has no stored credential', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'bearer', has_auth_token: false })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    appendTo(within(page).getByRole('textbox', { name: /^url$/i }), '/other')
    expect(within(page).queryByText(notice)).not.toBeInTheDocument()
  })

  it('sends an empty token URL when it is cleared, matching the notice', async () => {
    const capturedBodies = new Map<string, string>()
    const server = makeServer({
      name: 'GitHub MCP',
      auth_type: 'oauth',
      oauth_token_url: 'https://auth.example.com/token',
      oauth_client_id: 'cid',
      has_oauth_client_secret: true,
    })
    setupFetchMock(
      [
        ...defaultEntries([server]),
        { matcher: (u) => u.includes('/api/v1/mcp-servers/server-1'), method: 'PATCH', response: server },
      ],
      capturedBodies,
    )
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    fireEvent.change(within(page).getByRole('textbox', { name: /token url/i }), { target: { value: '' } })
    expect(await within(page).findByText(notice)).toBeInTheDocument()

    await submitForm(page, /save changes/i)
    await waitFor(() => expect(capturedBodies.has('PATCH:/api/v1/mcp-servers/server-1')).toBe(true))
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/mcp-servers/server-1')!)
    expect(body.oauth_token_url).toBe('')
  })
})

describe('MCP server page - credentials travel with their destination', () => {
  const notice = /stored credentials are removed/i

  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('shows the notice for an auth-type-only change that drops a stored token', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'bearer', has_auth_token: true })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    expect(within(page).queryByText(notice)).not.toBeInTheDocument()
    await userEvent.click(within(page).getByRole('tab', { name: /^none$/i }))
    expect(await within(page).findByText(notice)).toBeInTheDocument()
  })

  it('does not offer to keep a bearer token when switching from oauth', async () => {
    const server = makeServer({
      name: 'GitHub MCP',
      auth_type: 'oauth',
      oauth_token_url: 'https://auth.example.com/token',
      oauth_client_id: 'cid',
      has_oauth_client_secret: true,
    })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    await userEvent.click(within(page).getByRole('tab', { name: /bearer token/i }))
    expect(within(page).queryByPlaceholderText(/leave empty to keep current/i)).not.toBeInTheDocument()
    expect(await within(page).findByPlaceholderText(/^enter the token$/i)).toBeInTheDocument()
  })

  it('sends the url together with a new token', async () => {
    const capturedBodies = new Map<string, string>()
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'bearer', has_auth_token: true })
    setupFetchMock(
      [
        ...defaultEntries([server]),
        { matcher: (u) => u.includes('/api/v1/mcp-servers/server-1'), method: 'PATCH', response: server },
      ],
      capturedBodies,
    )
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    fireEvent.change(within(page).getByPlaceholderText(/leave empty to keep current/i), { target: { value: 'new-token' } })
    await submitForm(page, /save changes/i)

    await waitFor(() => expect(capturedBodies.has('PATCH:/api/v1/mcp-servers/server-1')).toBe(true))
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/mcp-servers/server-1')!)
    expect(body.auth_token).toBe('new-token')
    expect(body.url).toBe(server.url)
  })

  it('sends the url and token url together with a new client secret', async () => {
    const capturedBodies = new Map<string, string>()
    const server = makeServer({
      name: 'GitHub MCP',
      auth_type: 'oauth',
      oauth_token_url: 'https://auth.example.com/token',
      oauth_client_id: 'cid',
      has_oauth_client_secret: true,
    })
    setupFetchMock(
      [
        ...defaultEntries([server]),
        { matcher: (u) => u.includes('/api/v1/mcp-servers/server-1'), method: 'PATCH', response: server },
      ],
      capturedBodies,
    )
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    fireEvent.change(within(page).getByPlaceholderText(/leave empty to keep current/i), { target: { value: 'new-secret' } })
    await submitForm(page, /save changes/i)

    await waitFor(() => expect(capturedBodies.has('PATCH:/api/v1/mcp-servers/server-1')).toBe(true))
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/mcp-servers/server-1')!)
    expect(body.oauth_client_secret).toBe('new-secret')
    expect(body.url).toBe(server.url)
    expect(body.oauth_token_url).toBe('https://auth.example.com/token')
  })
})

describe('MCP server page - switching tabs keeps the OAuth configuration', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('does not send an empty token URL after leaving and returning to OAuth', async () => {
    const capturedBodies = new Map<string, string>()
    const server = makeServer({
      name: 'GitHub MCP',
      auth_type: 'oauth',
      oauth_token_url: 'https://auth.example.com/token',
      oauth_client_id: 'cid',
      has_oauth_client_secret: true,
    })
    setupFetchMock(
      [
        ...defaultEntries([server]),
        { matcher: (u) => u.includes('/api/v1/mcp-servers/server-1'), method: 'PATCH', response: server },
      ],
      capturedBodies,
    )
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    await userEvent.click(within(page).getByRole('tab', { name: /bearer token/i }))
    await userEvent.click(within(page).getByRole('tab', { name: /^OAuth \(Client Credentials\)$/i }))
    expect(await within(page).findByRole('textbox', { name: /token url/i })).toHaveValue('https://auth.example.com/token')

    fireEvent.change(within(page).getByRole('textbox', { name: /^name$/i }), { target: { value: 'Renamed' } })
    await submitForm(page, /save changes/i)

    await waitFor(() => expect(capturedBodies.has('PATCH:/api/v1/mcp-servers/server-1')).toBe(true))
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/mcp-servers/server-1')!)
    expect(body).not.toHaveProperty('oauth_token_url')
    expect(body).not.toHaveProperty('auth_type')
  })

  it('uses the stored-credential flags regardless of the active auth type', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'oauth', has_oauth_client_secret: true })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const page = await openServerPage('GitHub MCP')
    await userEvent.click(within(page).getByRole('tab', { name: /^none$/i }))
    expect(await within(page).findByText(/stored credentials are removed/i)).toBeInTheDocument()
  })
})

// ---------------------------------------------------------------------------
// Tests: instance Code Mode state
// ---------------------------------------------------------------------------

const OFF_TEXT = 'Code Mode is off on this instance. Enable it with settings.mcp.code_mode.enabled.'

function codeModeEntries(enabled: boolean, servers: MockMCPServerResponse[]): FetchMockEntry[] {
  return [
    {
      matcher: (u) => u.includes('/api/v1/mcp-servers/protocol-versions'),
      method: 'GET',
      response: { supported_protocol_versions: ['2025-11-25'], code_mode_enabled: enabled },
    },
    { matcher: (u) => u.endsWith('/tools'), method: 'GET', response: [] },
    {
      matcher: (u) => u.endsWith('/test'),
      method: 'POST',
      response: { success: true, tools: 7 },
    },
    ...defaultEntries(servers),
  ]
}


describe('MCPServersPage - instance Code Mode state', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('shows the info line, disables toggles and hides Refresh when Code Mode is off', async () => {
    setupFetchMock(codeModeEntries(false, [makeServer()]))
    renderMCPServersPage()
    expect(await screen.findByText(OFF_TEXT)).toBeInTheDocument()
    expect(await screen.findByRole('switch', { name: /code mode/i })).toBeDisabled()
    await openServerPage('GitHub MCP')
    expect(await screen.findByText('Tool list needs Code Mode')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /refresh tools/i })).not.toBeInTheDocument()
  })

  it('changes nothing when Code Mode is on', async () => {
    setupFetchMock(codeModeEntries(true, [makeServer()]))
    renderMCPServersPage()
    await screen.findByText('GitHub MCP')
    await waitFor(() => expect(screen.getByRole('switch', { name: /code mode/i })).toBeEnabled())
    expect(screen.queryByText(OFF_TEXT)).not.toBeInTheDocument()
    await openServerPage('GitHub MCP')
    expect(await screen.findByRole('button', { name: /refresh tools/i })).toBeInTheDocument()
    expect(screen.queryByText('Tool list needs Code Mode')).not.toBeInTheDocument()
  })

  it('keeps Refresh for oauth_user servers when Code Mode is off', async () => {
    setupFetchMock(codeModeEntries(false, [makeServer({ auth_type: 'oauth_user' })]))
    renderMCPServersPage()
    await screen.findByText(OFF_TEXT)
    await openServerPage('GitHub MCP')
    expect(await screen.findByRole('button', { name: /refresh tools/i })).toBeInTheDocument()
  })

  it('keeps Refresh for the built-in server when Code Mode is off', async () => {
    setupFetchMock(codeModeEntries(false, [makeServer({ source: 'builtin', alias: 'voidllm', name: 'VoidLLM' })]))
    renderMCPServersPage()
    await screen.findByText(OFF_TEXT)
    await openServerPage('VoidLLM')
    expect(await screen.findByRole('button', { name: /refresh tools/i })).toBeInTheDocument()
  })

  it('shows the tool count when testing the built-in server', async () => {
    setupFetchMock(codeModeEntries(false, [makeServer({ source: 'builtin', alias: 'voidllm', name: 'VoidLLM' })]))
    renderMCPServersPage()
    const row = (await screen.findByText('VoidLLM')).closest('tr')
    if (!row) throw new Error('row not found')
    await userEvent.click(within(row).getByRole('button', { name: /test connection/i }))
    expect(await screen.findByText('Connection successful (7 tools)')).toBeInTheDocument()
  })

  function toolCalls(): string[] {
    const mock = fetch as unknown as ReturnType<typeof vi.fn>
    return mock.mock.calls.map((c) => String(c[0])).filter((u) => u.endsWith('/tools'))
  }

  it('does not fetch tools or offer Refresh while the flag request is pending', async () => {
    const entries = codeModeEntries(true, [makeServer()]).filter((e) => !e.matcher('/api/v1/mcp-servers/protocol-versions'))
    entries.unshift({
      matcher: (u) => u.includes('/api/v1/mcp-servers/protocol-versions'),
      method: 'GET',
      response: new Promise(() => {}),
    })
    setupFetchMock(entries)
    renderMCPServersPage()
    await openServerPage('GitHub MCP')
    expect(screen.queryByRole('button', { name: /refresh tools/i })).not.toBeInTheDocument()
    expect(screen.queryByText(OFF_TEXT)).not.toBeInTheDocument()
    expect(await screen.findByRole('switch', { name: /code mode/i })).toBeDisabled()
    expect(toolCalls()).toHaveLength(0)
  })

  it('asks for the tools without claiming Code Mode is needed when the flag request fails', async () => {
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/protocol-versions')) {
        return { ok: false, status: 500, statusText: 'err', json: () => Promise.resolve({ error: { code: 'x', message: 'boom' } }) }
      }
      const entry = codeModeEntries(true, [makeServer()]).find((e) => e.matcher(url) && (e.method ?? 'GET') === 'GET')
      const one = singleServer('GET', url, [makeServer()])
      return { ok: true, status: 200, json: () => Promise.resolve(entry?.response ?? one ?? {}) }
    }))
    renderMCPServersPage()
    await openServerPage('GitHub MCP')
    expect(await screen.findByRole('button', { name: /refresh tools/i })).toBeInTheDocument()
    expect(screen.queryByText(OFF_TEXT)).not.toBeInTheDocument()
    expect(screen.queryByText('Tool list needs Code Mode')).not.toBeInTheDocument()
    expect(await screen.findByRole('switch', { name: /code mode/i })).toBeDisabled()
    await waitFor(() => expect(toolCalls()).toHaveLength(1))
  })

  it('hides the Code Mode client config when off', async () => {
    setupFetchMock(codeModeEntries(false, [makeServer({ alias: 'voidllm', name: 'VoidLLM', source: 'builtin' })]))
    renderMCPServersPage()
    await screen.findByText(OFF_TEXT)
    await openServerPage('VoidLLM')
    await userEvent.click(await screen.findByRole('button', { name: /client config/i }))
    expect(screen.queryByText('Code Mode (all tools)')).not.toBeInTheDocument()
    expect(screen.queryByTitle('Copy Code Mode config')).not.toBeInTheDocument()
    expect(screen.getByText(/Code Mode config unavailable/)).toBeInTheDocument()
  })
})

describe('MCPServersPage client config without navigator.clipboard (plain HTTP)', () => {
  beforeEach(() => vi.restoreAllMocks())

  async function openConfig() {
    setupFetchMock([{ matcher: (u) => u.includes('/tools'), response: [] }, ...defaultEntries()])
    renderMCPServersPage()
    await openServerPage('GitHub MCP')
    await userEvent.click(await screen.findByRole('button', { name: /client config/i }))
    // userEvent installs its own clipboard, so it is removed after the clicks.
    vi.stubGlobal('navigator', {})
    onTestFinished(() => void vi.unstubAllGlobals())
  }

  it.each(['Copy config to clipboard', 'snippet'])('copies and confirms (%s)', async (which) => {
    await openConfig()
    const command = stubCopyCommand()
    fireEvent.click(
      which === 'snippet'
        ? screen.getByRole('button', { name: 'Copy config to clipboard' })
        : screen.getByTitle(which),
    )
    expect(await screen.findByText('Copied to clipboard')).toBeInTheDocument()
    expect(command.copied[0]).toContain('github-mcp')
  })

  it('reports a failed copy', async () => {
    await openConfig()
    stubCopyCommand(false)
    fireEvent.click(screen.getByTitle('Copy config to clipboard'))
    expect(await screen.findByText(/Could not copy/)).toBeInTheDocument()
  })
})
