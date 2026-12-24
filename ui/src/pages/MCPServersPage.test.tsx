import React from 'react'
import { render, screen, waitFor, within, fireEvent } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach, onTestFinished } from 'vitest'
import { ToastProvider } from '../hooks/useToast'
import MCPServersPage from './MCPServersPage'
import { stubCopyCommand } from '../test/insecureContext'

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

function makeWrapper() {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  function Wrapper({ children }: { children: React.ReactNode }) {
    return (
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <ToastProvider>{children}</ToastProvider>
        </MemoryRouter>
      </QueryClientProvider>
    )
  }
  return { queryClient, Wrapper }
}

function renderMCPServersPage() {
  const { Wrapper } = makeWrapper()
  return render(<MCPServersPage />, { wrapper: Wrapper })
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
// Dialog helpers
// ---------------------------------------------------------------------------

/** Returns the dialog element rendered in the portal. */
function getDialog(titleText: string | RegExp) {
  const heading = screen.getByRole('heading', { name: titleText })
  const dialog = heading.closest('[role="dialog"]')
  if (!dialog) throw new Error(`Could not find dialog with title matching ${String(titleText)}`)
  return dialog as HTMLElement
}

/** Clicks the submit button inside the currently-open dialog. */
async function submitDialog(dialog: HTMLElement, buttonName: string | RegExp) {
  await userEvent.click(within(dialog).getByRole('button', { name: buttonName }))
}

/** Opens the "Add Server" dialog via the page header button. */
async function openCreateDialog() {
  const addButton = await screen.findByRole('button', { name: /add server/i })
  await userEvent.click(addButton)
  await waitFor(() => expect(screen.getByRole('heading', { name: /add mcp server/i })).toBeInTheDocument())
  return getDialog(/add mcp server/i)
}

/** Opens the edit dialog for a server identified by its table row name. */
async function openEditDialogForServer(serverName: string) {
  const nameEl = await screen.findByText(serverName)
  const row = nameEl.closest('tr')
  if (!row) throw new Error(`Could not find table row for server "${serverName}"`)
  const editBtn = within(row).getByTitle('Edit server')
  await userEvent.click(editBtn)
  await waitFor(() => expect(screen.getByRole('heading', { name: /edit mcp server/i })).toBeInTheDocument())
  return getDialog(/edit mcp server/i)
}

/** Fills the required Name/Alias/URL fields in the create dialog. */
async function fillRequiredCreateFields(dialog: HTMLElement) {
  await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'My MCP Server')
  await userEvent.type(within(dialog).getByRole('textbox', { name: /alias/i }), 'my-mcp-server')
  await userEvent.type(within(dialog).getByRole('textbox', { name: /^url$/i }), 'https://mcp.example.com/sse')
}

/** Finds the Protocol Version combobox inside a given dialog. */
function getProtocolVersionSelect(dialog: HTMLElement): HTMLElement {
  return within(dialog).getByRole('combobox', { name: /protocol version/i })
}

// ---------------------------------------------------------------------------
// Tests: CreateMCPServerDialog — Protocol Version field
// ---------------------------------------------------------------------------

describe('CreateMCPServerDialog — Protocol Version field', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('renders the field with "Auto-detect" preselected', async () => {
    setupFetchMock(defaultEntries())
    renderMCPServersPage()

    const dialog = await openCreateDialog()
    const select = getProtocolVersionSelect(dialog)
    expect(select).toHaveTextContent(/auto-detect/i)
  })

  it('offers auto-detect plus every version the server reports', async () => {
    setupFetchMock(defaultEntries())
    renderMCPServersPage()

    const dialog = await openCreateDialog()
    const select = getProtocolVersionSelect(dialog)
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

    const dialog = await openCreateDialog()
    const select = getProtocolVersionSelect(dialog)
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

    const dialog = await openEditDialogForServer('GitHub MCP')
    const select = getProtocolVersionSelect(dialog)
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

    const dialog = await openCreateDialog()
    await fillRequiredCreateFields(dialog)
    await submitDialog(dialog, /add server/i)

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

    const dialog = await openCreateDialog()
    await fillRequiredCreateFields(dialog)

    const select = getProtocolVersionSelect(dialog)
    await userEvent.click(select)
    await userEvent.click(screen.getByRole('option', { name: '2025-06-18' }))

    await submitDialog(dialog, /add server/i)

    await waitFor(() => expect(capturedBodies.has('POST:/api/v1/orgs/org-1/mcp-servers')).toBe(true))
    const body = JSON.parse(capturedBodies.get('POST:/api/v1/orgs/org-1/mcp-servers')!)
    expect(body.protocol_version).toBe('2025-06-18')
  })

  it('shows helper text explaining the field is an override for auto-detection', async () => {
    setupFetchMock(defaultEntries())
    renderMCPServersPage()

    await openCreateDialog()

    expect(
      screen.getByText(/auto-detects which mcp revision this server speaks/i),
    ).toBeInTheDocument()
  })
})

// ---------------------------------------------------------------------------
// Tests: EditMCPServerDialog — Protocol Version field
// ---------------------------------------------------------------------------

describe('EditMCPServerDialog — Protocol Version field', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it("initializes with the server's saved protocol_version", async () => {
    const server = makeServer({ id: 'server-1', name: 'GitHub MCP', protocol_version: '2025-11-25' })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const dialog = await openEditDialogForServer('GitHub MCP')
    const select = getProtocolVersionSelect(dialog)
    expect(select).toHaveTextContent('2025-11-25')
  })

  it('falls back to "Auto-detect" when the server has no protocol_version set', async () => {
    const server = makeServer({ id: 'server-1', name: 'GitHub MCP', protocol_version: '' })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const dialog = await openEditDialogForServer('GitHub MCP')
    const select = getProtocolVersionSelect(dialog)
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

    const dialog = await openEditDialogForServer('GitHub MCP')

    // Change an unrelated field only — leave Protocol Version untouched
    const nameInput = within(dialog).getByRole('textbox', { name: /^name$/i })
    await userEvent.clear(nameInput)
    await userEvent.type(nameInput, 'GitHub MCP Renamed')

    await submitDialog(dialog, /save changes/i)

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

    const dialog = await openEditDialogForServer('GitHub MCP')
    const select = getProtocolVersionSelect(dialog)
    await userEvent.click(select)
    await userEvent.click(screen.getByRole('option', { name: '2026-07-28' }))

    await submitDialog(dialog, /save changes/i)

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

    await openEditDialogForServer('GitHub MCP')

    expect(
      screen.getByText(/auto-detects which mcp revision this server speaks/i),
    ).toBeInTheDocument()
  })
})

describe('ServerExpandedRow - client config format', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    setupFetchMock([
      { matcher: (u) => u.endsWith('/tools'), method: 'GET', response: [] },
      ...defaultEntries(),
    ])
  })

  async function openConfig() {
    renderMCPServersPage()
    const nameEl = await screen.findByText('GitHub MCP')
    const row = nameEl.closest('tr')
    if (!row) throw new Error('row not found')
    await userEvent.click(within(row).getByRole('button', { name: /expand row/i }))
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
// Tests: EditMCPServerDialog - credential notice
// ---------------------------------------------------------------------------

/** Appends text to an input in one change event (typing races the dialog's focus handling). */
function appendTo(input: HTMLElement, suffix: string) {
  fireEvent.change(input, { target: { value: (input as HTMLInputElement).value + suffix } })
}

describe('EditMCPServerDialog - credential notice', () => {
  const notice = /stored credentials are removed unless you enter them again/i

  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('is hidden until the URL is edited on a server with credentials', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'bearer' })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const dialog = await openEditDialogForServer('GitHub MCP')
    expect(within(dialog).queryByText(notice)).not.toBeInTheDocument()

    appendTo(within(dialog).getByRole('textbox', { name: /^url$/i }), '/other')
    expect(await within(dialog).findByText(notice)).toBeInTheDocument()
  })

  it('is hidden when the server has no authentication', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'none' })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const dialog = await openEditDialogForServer('GitHub MCP')
    appendTo(within(dialog).getByRole('textbox', { name: /^url$/i }), '/other')
    expect(within(dialog).queryByText(notice)).not.toBeInTheDocument()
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

    const dialog = await openEditDialogForServer('GitHub MCP')
    expect(within(dialog).queryByText(notice)).not.toBeInTheDocument()

    appendTo(within(dialog).getByRole('textbox', { name: /token url/i }), 'x')
    expect(await within(dialog).findByText(notice)).toBeInTheDocument()
  })
})

describe('EditMCPServerDialog - credential notice edge cases', () => {
  const notice = /stored credentials are removed/i

  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('asks for the token of the new destination when the URL is edited', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'bearer', has_auth_token: true })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const dialog = await openEditDialogForServer('GitHub MCP')
    expect(await within(dialog).findByPlaceholderText(/leave empty to keep current/i)).toBeInTheDocument()

    appendTo(within(dialog).getByRole('textbox', { name: /^url$/i }), '/other')
    expect(await within(dialog).findByPlaceholderText(/enter the token for the new destination/i)).toBeInTheDocument()
  })

  it('shows the notice when the URL changes while switching authentication to none', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'bearer', has_auth_token: true })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const dialog = await openEditDialogForServer('GitHub MCP')
    appendTo(within(dialog).getByRole('textbox', { name: /^url$/i }), '/other')
    await userEvent.click(within(dialog).getByRole('tab', { name: /^none$/i }))
    expect(await within(dialog).findByText(notice)).toBeInTheDocument()
  })

  it('is hidden when the server has no stored credential', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'bearer', has_auth_token: false })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const dialog = await openEditDialogForServer('GitHub MCP')
    appendTo(within(dialog).getByRole('textbox', { name: /^url$/i }), '/other')
    expect(within(dialog).queryByText(notice)).not.toBeInTheDocument()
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

    const dialog = await openEditDialogForServer('GitHub MCP')
    fireEvent.change(within(dialog).getByRole('textbox', { name: /token url/i }), { target: { value: '' } })
    expect(await within(dialog).findByText(notice)).toBeInTheDocument()

    await submitDialog(dialog, /save changes/i)
    await waitFor(() => expect(capturedBodies.has('PATCH:/api/v1/mcp-servers/server-1')).toBe(true))
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/mcp-servers/server-1')!)
    expect(body.oauth_token_url).toBe('')
  })
})

describe('EditMCPServerDialog - credentials travel with their destination', () => {
  const notice = /stored credentials are removed/i

  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('shows the notice for an auth-type-only change that drops a stored token', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'bearer', has_auth_token: true })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const dialog = await openEditDialogForServer('GitHub MCP')
    expect(within(dialog).queryByText(notice)).not.toBeInTheDocument()
    await userEvent.click(within(dialog).getByRole('tab', { name: /^none$/i }))
    expect(await within(dialog).findByText(notice)).toBeInTheDocument()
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

    const dialog = await openEditDialogForServer('GitHub MCP')
    await userEvent.click(within(dialog).getByRole('tab', { name: /bearer token/i }))
    expect(within(dialog).queryByPlaceholderText(/leave empty to keep current/i)).not.toBeInTheDocument()
    expect(await within(dialog).findByPlaceholderText(/^enter the token$/i)).toBeInTheDocument()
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

    const dialog = await openEditDialogForServer('GitHub MCP')
    fireEvent.change(within(dialog).getByPlaceholderText(/leave empty to keep current/i), { target: { value: 'new-token' } })
    await submitDialog(dialog, /save changes/i)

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

    const dialog = await openEditDialogForServer('GitHub MCP')
    fireEvent.change(within(dialog).getByPlaceholderText(/leave empty to keep current/i), { target: { value: 'new-secret' } })
    await submitDialog(dialog, /save changes/i)

    await waitFor(() => expect(capturedBodies.has('PATCH:/api/v1/mcp-servers/server-1')).toBe(true))
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/mcp-servers/server-1')!)
    expect(body.oauth_client_secret).toBe('new-secret')
    expect(body.url).toBe(server.url)
    expect(body.oauth_token_url).toBe('https://auth.example.com/token')
  })
})

describe('EditMCPServerDialog - switching tabs keeps the OAuth configuration', () => {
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

    const dialog = await openEditDialogForServer('GitHub MCP')
    await userEvent.click(within(dialog).getByRole('tab', { name: /bearer token/i }))
    await userEvent.click(within(dialog).getByRole('tab', { name: /^OAuth \(Client Credentials\)$/i }))
    expect(await within(dialog).findByRole('textbox', { name: /token url/i })).toHaveValue('https://auth.example.com/token')

    fireEvent.change(within(dialog).getByRole('textbox', { name: /^name$/i }), { target: { value: 'Renamed' } })
    await submitDialog(dialog, /save changes/i)

    await waitFor(() => expect(capturedBodies.has('PATCH:/api/v1/mcp-servers/server-1')).toBe(true))
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/mcp-servers/server-1')!)
    expect(body).not.toHaveProperty('oauth_token_url')
    expect(body).not.toHaveProperty('auth_type')
  })

  it('uses the stored-credential flags regardless of the active auth type', async () => {
    const server = makeServer({ name: 'GitHub MCP', auth_type: 'oauth', has_oauth_client_secret: true })
    setupFetchMock(defaultEntries([server]))
    renderMCPServersPage()

    const dialog = await openEditDialogForServer('GitHub MCP')
    await userEvent.click(within(dialog).getByRole('tab', { name: /^none$/i }))
    expect(await within(dialog).findByText(/stored credentials are removed/i)).toBeInTheDocument()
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

async function expandRow(name: string) {
  const nameEl = await screen.findByText(name)
  const row = nameEl.closest('tr')
  if (!row) throw new Error('row not found')
  await userEvent.click(within(row).getByRole('button', { name: /expand row/i }))
  return row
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
    await expandRow('GitHub MCP')
    expect(await screen.findByText('Tool list needs Code Mode')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /refresh tools/i })).not.toBeInTheDocument()
  })

  it('changes nothing when Code Mode is on', async () => {
    setupFetchMock(codeModeEntries(true, [makeServer()]))
    renderMCPServersPage()
    await screen.findByText('GitHub MCP')
    await waitFor(() => expect(screen.getByRole('switch', { name: /code mode/i })).toBeEnabled())
    expect(screen.queryByText(OFF_TEXT)).not.toBeInTheDocument()
    await expandRow('GitHub MCP')
    expect(await screen.findByRole('button', { name: /refresh tools/i })).toBeInTheDocument()
    expect(screen.queryByText('Tool list needs Code Mode')).not.toBeInTheDocument()
  })

  it('keeps Refresh for oauth_user servers when Code Mode is off', async () => {
    setupFetchMock(codeModeEntries(false, [makeServer({ auth_type: 'oauth_user' })]))
    renderMCPServersPage()
    await screen.findByText(OFF_TEXT)
    await expandRow('GitHub MCP')
    expect(await screen.findByRole('button', { name: /refresh tools/i })).toBeInTheDocument()
  })

  it('keeps Refresh for the built-in server when Code Mode is off', async () => {
    setupFetchMock(codeModeEntries(false, [makeServer({ source: 'builtin', alias: 'voidllm', name: 'VoidLLM' })]))
    renderMCPServersPage()
    await screen.findByText(OFF_TEXT)
    await expandRow('VoidLLM')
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
    await expandRow('GitHub MCP')
    expect(screen.queryByRole('button', { name: /refresh tools/i })).not.toBeInTheDocument()
    expect(screen.queryByText(OFF_TEXT)).not.toBeInTheDocument()
    expect(await screen.findByRole('switch', { name: /code mode/i })).toBeDisabled()
    expect(toolCalls()).toHaveLength(0)
  })

  it('does not fetch tools or show the info line when the flag request fails', async () => {
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('/protocol-versions')) {
        return { ok: false, status: 500, statusText: 'err', json: () => Promise.resolve({ error: { code: 'x', message: 'boom' } }) }
      }
      const entry = codeModeEntries(true, [makeServer()]).find((e) => e.matcher(url) && (e.method ?? 'GET') === 'GET')
      return { ok: true, status: 200, json: () => Promise.resolve(entry?.response ?? {}) }
    }))
    renderMCPServersPage()
    await expandRow('GitHub MCP')
    expect(screen.queryByRole('button', { name: /refresh tools/i })).not.toBeInTheDocument()
    expect(screen.queryByText(OFF_TEXT)).not.toBeInTheDocument()
    expect(await screen.findByRole('switch', { name: /code mode/i })).toBeDisabled()
    expect(toolCalls()).toHaveLength(0)
  })

  it('hides the Code Mode client config when off', async () => {
    setupFetchMock(codeModeEntries(false, [makeServer({ alias: 'voidllm', name: 'VoidLLM', source: 'builtin' })]))
    renderMCPServersPage()
    await screen.findByText(OFF_TEXT)
    await expandRow('VoidLLM')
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
    await expandRow('GitHub MCP')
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
