import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { onlineManager } from '@tanstack/react-query'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import * as oauth from '../../hooks/useMCPOAuth'
import { flush, renderMCP } from './testHarness'
import { box, loaded, mcpServer, nameBox, orgAdmin, saveButton, serve, urlBox, type Caller } from './testServer'

beforeEach(() => vi.restoreAllMocks())

const type = (el: HTMLElement, value: string) => fireEvent.change(el, { target: { value } })
const tab = (name: RegExp) => userEvent.click(screen.getByRole('tab', { name }))
const click = (name: string | RegExp) => userEvent.click(screen.getByRole('button', { name }))
const button = (name: string | RegExp) => screen.queryByRole('button', { name })
const token = () => screen.getByLabelText(/auth token/i)
const secret = () => screen.getByLabelText(/client secret/i)
const URL_NOTE = /the url changed, so the secret you typed was removed/i

/** Replaces the text of a field and leaves the field, as a user does. */
async function retype(el: HTMLElement, value: string) {
  await userEvent.clear(el)
  await userEvent.type(el, value)
  await userEvent.tab()
}

async function choose(select: RegExp, option: string) {
  await userEvent.click(screen.getByRole('combobox', { name: select }))
  await userEvent.click(screen.getByRole('option', { name: option }))
}

const teamAdmin: Caller = {
  role: 'team_admin',
  teams: [
    { team_id: 'team-1', name: 'Alpha', role: 'team_admin' },
    { team_id: 'team-2', name: 'Beta', role: 'team_admin' },
  ],
}

async function newPage(caller: Caller) {
  const backend = serve({ caller, servers: [] })
  const view = renderMCP('/mcp-servers/new')
  await loaded()
  return { backend, ...view }
}

describe('1: a typed secret and its audience', () => {
  it('is removed when the scope of a new server changes', async () => {
    await newPage(orgAdmin)
    await tab(/bearer/i)
    type(token(), 'for-the-org')
    await choose(/scope/i, 'Only me')
    expect(token()).toHaveValue('')
    expect(screen.getByText(/the scope changed, so the secret you typed was removed/i)).toBeInTheDocument()
  })

  it('is removed when the team changes, not when it is first chosen', async () => {
    await newPage(teamAdmin)
    await tab(/bearer/i)
    type(token(), 'for-alpha')
    await choose(/^team/i, 'Alpha')
    expect(token()).toHaveValue('for-alpha')
    await choose(/^team/i, 'Beta')
    expect(token()).toHaveValue('')
    expect(screen.getByText(/the team changed/i)).toBeInTheDocument()
  })

  it('stays when the URL is filled in after it, and goes when that URL changes', async () => {
    await newPage(orgAdmin)
    await tab(/bearer/i)
    type(token(), 't')
    await retype(urlBox(), 'https://a.example/mcp')
    expect(token()).toHaveValue('t')
    // Spaces around the same URL are no other destination.
    await retype(urlBox(), ' https://a.example/mcp ')
    expect(token()).toHaveValue('t')
    await retype(urlBox(), 'https://b.example/mcp')
    expect(token()).toHaveValue('')
    expect(screen.getByText(URL_NOTE)).toBeInTheDocument()
  })

  it('goes when the token URL of client credentials changes', async () => {
    await newPage(orgAdmin)
    await tab(/client credentials/i)
    type(box(/token url/i), 'https://idp.example/token')
    type(secret(), 's')
    await retype(box(/token url/i), 'https://other.example/token')
    expect(secret()).toHaveValue('')
  })

  it('is not sent by a save clicked straight from the changed URL field', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'bearer' })] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(token(), 'for-the-old-url')
    await userEvent.clear(urlBox())
    await userEvent.type(urlBox(), 'https://new.example/mcp')
    await click(/save changes/i)
    expect(token()).toHaveValue('')
    expect(screen.getByText(URL_NOTE)).toBeInTheDocument()
    expect(backend.writes).toHaveLength(0)
    await click(/save changes/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
    expect(backend.writes[0].body).toEqual({ url: 'https://new.example/mcp' })
  })

  it('is not sent by a create clicked straight from the changed URL field', async () => {
    const { backend } = await newPage(orgAdmin)
    type(nameBox(), 'N')
    type(box(/alias/i), 'n')
    type(urlBox(), 'https://a.example/mcp')
    await tab(/bearer/i)
    type(token(), 't')
    await userEvent.clear(urlBox())
    await userEvent.type(urlBox(), 'https://b.example/mcp')
    await click(/add server/i)
    expect(screen.getByText(URL_NOTE)).toBeInTheDocument()
    expect(backend.writes).toHaveLength(0)
  })
})

describe('2: a server that is gone when it is read after a save', () => {
  it.each([
    [404, /no longer exists or is no longer visible/i],
    [403, /no longer have permission to manage/i],
  ])('stays unavailable after %s', async (status, message) => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    // Set while the save is on its way, so only the read after it is refused.
    backend.hold = (method) => {
      if (method === 'PATCH') backend.getStatus = status
      return undefined
    }
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(nameBox(), 'Renamed')
    await click(/save changes/i)
    await screen.findByText('MCP server updated')
    await flush()
    expect(screen.getByText(message)).toBeInTheDocument()
    expect(nameBox()).toBeDisabled()
    expect(nameBox()).toHaveValue('Renamed')
    expect(button(/^delete$/i)).toBeDisabled()
  })
})

describe('3: surrounding spaces', () => {
  it('do not keep a field from following the server, nor roll it back', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await loaded()
    type(urlBox(), 'https://docs.example.com/mcp ')
    expect(saveButton()).toBeNull()
    backend.servers = [mcpServer({ url: 'https://moved.example/mcp' })]
    await act(() => queryClient.invalidateQueries())
    await waitFor(() => expect(urlBox()).toHaveValue('https://moved.example/mcp'))
    expect(saveButton()).toBeNull()
  })
})

describe('4: client credentials', () => {
  it('sends the client ID on the switch even when it equals the stored one', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer({ oauth_client_id: 'cid' })] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    await tab(/client credentials/i)
    type(secret(), 's')
    expect(screen.getByText('Unsaved changes (2)')).toBeInTheDocument()
    await click(/save changes/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
    expect(backend.writes[0].body).toMatchObject({ auth_type: 'oauth', oauth_client_id: 'cid', oauth_client_secret: 's' })
  })

  it.each(['create', 'switch'])('requires client ID, secret and an HTTPS token URL on %s', async (how) => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP(how === 'create' ? '/mcp-servers/new' : '/mcp-servers/s1')
    await loaded()
    if (how === 'create') {
      type(nameBox(), 'N')
      type(box(/alias/i), 'n')
      type(urlBox(), 'https://n.example/mcp')
    }
    await tab(/client credentials/i)
    type(box(/token url/i), 'http://idp.example/token')
    await click(how === 'create' ? /add server/i : /save changes/i)
    expect(screen.getByText('Client ID is required')).toBeInTheDocument()
    expect(screen.getByText('Client secret is required')).toBeInTheDocument()
    expect(screen.getByText('Token URL must use HTTPS')).toBeInTheDocument()
    expect(backend.writes).toHaveLength(0)
  })

  const stored = () =>
    mcpServer({ auth_type: 'oauth', oauth_client_id: 'cid', oauth_scopes: 'read', oauth_token_url: 'https://idp.example/token' })

  it('does not clear a stored client ID', async () => {
    const backend = serve({ caller: orgAdmin, servers: [stored()] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(box(/client id/i), '')
    await click(/save changes/i)
    expect(screen.getByText('Client ID is required')).toBeInTheDocument()
    expect(backend.writes).toHaveLength(0)
  })

  it('clears the scopes with an empty string', async () => {
    const backend = serve({ caller: orgAdmin, servers: [stored()] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(box(/scopes/i), '')
    await click(/save changes/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
    expect(backend.writes[0].body).toEqual({ oauth_scopes: '' })
  })
})

describe('5: rights that change while a server is typed', () => {
  it('clears a scope that is gone and waits for the user to choose', async () => {
    const { backend, queryClient } = await newPage(orgAdmin)
    await choose(/scope/i, 'Only me')
    type(nameBox(), 'N')
    type(box(/alias/i), 'n')
    type(urlBox(), 'https://n.example/mcp')
    await tab(/bearer/i)
    type(token(), 'mine')
    // Only the organization is left, which a draft for "Only me" must not go to by itself.
    backend.caller = { role: 'org_admin', personal: false }
    await act(() => queryClient.invalidateQueries({ queryKey: ['me'] }))
    await screen.findByText(/no longer add servers with the chosen scope/i)
    expect(token()).toHaveValue('')
    await click(/add server/i)
    await click(/add server/i)
    expect(screen.getByText('Scope is required')).toBeInTheDocument()
    expect(backend.writes).toHaveLength(0)
  })

  it('offers the only scope that is left for an explicit choice', async () => {
    const { backend, queryClient } = await newPage(orgAdmin)
    type(nameBox(), 'N')
    type(box(/alias/i), 'n')
    type(urlBox(), 'https://n.example/mcp')
    backend.caller = { role: 'member' }
    await act(() => queryClient.invalidateQueries({ queryKey: ['me'] }))
    await screen.findByText(/no longer add servers with the chosen scope/i)
    await click(/add server/i)
    expect(screen.getByText('Scope is required')).toBeInTheDocument()
    expect(backend.writes).toHaveLength(0)
    await choose(/scope/i, 'Only me')
    await click(/add server/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
    expect(backend.writes[0].url).toBe('/me/mcp-servers')
  })

  it('asks for another team when the chosen one is no longer administered', async () => {
    const { backend, queryClient } = await newPage(teamAdmin)
    await choose(/^team/i, 'Alpha')
    backend.caller = { role: 'team_admin', teams: [{ team_id: 'team-2', name: 'Beta', role: 'team_admin' }] }
    await act(() => queryClient.invalidateQueries({ queryKey: ['me'] }))
    await screen.findByText(/no longer add servers to the chosen team/i)
    type(nameBox(), 'N')
    type(box(/alias/i), 'n')
    type(urlBox(), 'https://n.example/mcp')
    await click(/add server/i)
    expect(screen.getByText('Team is required')).toBeInTheDocument()
    expect(backend.writes).toHaveLength(0)
  })

  it('shows the no-permission state when no scope is left', async () => {
    const { backend, queryClient } = await newPage(orgAdmin)
    backend.caller = { role: 'member', personal: false }
    await act(() => queryClient.invalidateQueries({ queryKey: ['me'] }))
    expect(await screen.findByText(/do not have permission to add/i)).toBeInTheDocument()
    expect(button(/add server/i)).toBeNull()
  })
})

describe('6: actions that would be refused', () => {
  it('are disabled once the server is deleted', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'oauth_user' })] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await loaded()
    await screen.findByRole('button', { name: 'Connect' })
    backend.servers = []
    await act(() => queryClient.invalidateQueries())
    await screen.findByText(/no longer exists/i)
    for (const name of [/test connection/i, /refresh tools/i, /^connect$/i, /^delete$/i]) {
      expect(button(name)).toBeDisabled()
    }
    expect(button(/^block$/i)).toBeNull()
  })

  it('says that the tools could not be loaded', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer()], toolsFail: true })
    renderMCP('/mcp-servers/s1')
    expect(await screen.findByText(/the tools could not be loaded\. upstream is down/i)).toBeInTheDocument()
    expect(screen.queryByText(/no tools cached/i)).toBeNull()
  })
})

describe('7: blocking two tools', () => {
  it('keeps the first pending while the second runs', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const respond = vi.mocked(fetch).getMockImplementation()!
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/tools')) {
        const tools = ['one', 'two'].map((name) => ({ name, description: '', blocked: false }))
        return { ok: true, status: 200, json: () => Promise.resolve(tools) } as Response
      }
      return respond(input, init)
    }))
    backend.hold = (method) => (method === 'POST' ? new Promise(() => {}) : undefined)
    renderMCP('/mcp-servers/s1')
    await screen.findByText('two')
    const block = (tool: string) =>
      within(screen.getByText(tool).closest('li') as HTMLElement).getByRole('button')
    await userEvent.click(block('one'))
    await userEvent.click(block('two'))
    expect(block('one')).toBeDisabled()
    expect(block('two')).toBeDisabled()
    await userEvent.click(block('one'))
    expect(backend.writes).toHaveLength(2)
  })
})

describe('8: a failed sign-in', () => {
  it('links to the server without claiming a sign-in', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer()] })
    renderMCP('/mcp-servers?oauth=error&code=access_denied&server=gone')
    expect(await screen.findByRole('link', { name: 'Open the server' })).toBeInTheDocument()
    expect(screen.queryByText(/signed in to/i)).toBeNull()
  })
})

describe('9: account actions and saving', () => {
  const oauthUser = () => mcpServer({ auth_type: 'oauth_user', oauth_client_mode: 'manual', oauth_client_id: 'cid' })

  it('waits for unsaved changes before connecting or resetting', async () => {
    serve({ caller: orgAdmin, servers: [oauthUser()] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    const connect = await screen.findByRole('button', { name: 'Connect' })
    expect(connect).toBeEnabled()
    type(nameBox(), 'Renamed')
    expect(connect).toBeDisabled()
    expect(screen.getByText('Save or discard your changes first.')).toBeInTheDocument()
    await click(/^advanced$/i)
    expect(button(/use automatic client registration/i)).toBeDisabled()
  })

  it('does not save while a connect runs', async () => {
    const backend = serve({ caller: orgAdmin, servers: [oauthUser()] })
    backend.hold = (method) => (method === 'POST' ? new Promise(() => {}) : undefined)
    renderMCP('/mcp-servers/s1')
    await loaded()
    await userEvent.click(await screen.findByRole('button', { name: 'Connect' }))
    type(nameBox(), 'Renamed')
    expect(saveButton()).toBeDisabled()
  })
})

describe('10: one server page after another', () => {
  it('keeps no draft or secret', async () => {
    serve({
      caller: orgAdmin,
      servers: [mcpServer({ auth_type: 'bearer' }), mcpServer({ id: 's2', name: 'Other', auth_type: 'bearer' })],
    })
    const { router } = renderMCP('/mcp-servers/s1')
    await loaded()
    type(nameBox(), 'Draft')
    type(token(), 'of-the-first')
    await act(() => router.navigate('/mcp-servers/s2'))
    const question = screen.getByRole('dialog', { name: 'Discard changes?' })
    await userEvent.click(within(question).getByRole('button', { name: /discard/i }))
    await screen.findByRole('heading', { level: 1, name: 'Other' })
    expect(nameBox()).toHaveValue('Other')
    expect(token()).toHaveValue('')
    expect(saveButton()).toBeNull()
  })

  it('keeps the note about a removed secret across an unrelated refetch', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'bearer' })] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await loaded()
    type(token(), 't')
    backend.servers = [mcpServer({ auth_type: 'bearer', url: 'https://moved.example/mcp' })]
    await act(() => queryClient.invalidateQueries())
    const note = await screen.findByText(/the server changed while you were editing/i)
    backend.servers = [mcpServer({ auth_type: 'bearer', url: 'https://moved.example/mcp', name: 'Renamed' })]
    await act(() => queryClient.invalidateQueries())
    await waitFor(() => expect(nameBox()).toHaveValue('Renamed'))
    expect(note).toBeInTheDocument()
  })

  it('reads a listed server directly once the role allows it', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer({ scope: 'global', org_id: undefined })] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await screen.findByRole('heading', { level: 1, name: 'Docs MCP' })
    expect(screen.queryByRole('textbox', { name: /^name$/i })).toBeNull()
    backend.caller = { role: 'system_admin', systemAdmin: true }
    await act(() => queryClient.invalidateQueries())
    await loaded()
    // Only the direct read can bring this: the list is not asked about it.
    backend.servers = [mcpServer({ scope: 'global', org_id: undefined, is_active: false })]
    await act(() => queryClient.invalidateQueries())
    await waitFor(() => expect(screen.getByRole('switch', { name: 'Toggle Docs MCP active' })).not.toBeChecked())
    expect(screen.queryByText(/no longer/i)).toBeNull()
  })
})

const save = () => screen.getByRole('button', { name: /save changes/i })
const add = () => screen.getByRole('button', { name: /add server/i })

/** Presses a button the way the input device does. */
async function press(how: string, find: () => HTMLElement) {
  if (how === 'mouse') return userEvent.click(find())
  act(() => find().focus())
  await userEvent.keyboard('{Enter}')
}

describe('11: an empty token URL is a destination', () => {
  it.each(['/mcp-servers/new', '/mcp-servers/s1'])('drops the secret typed for discovery on %s', async (path) => {
    serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'oauth', oauth_client_id: 'cid' })] })
    renderMCP(path)
    await loaded()
    if (path.endsWith('new')) {
      type(urlBox(), 'https://n.example/mcp')
      await tab(/client credentials/i)
    }
    type(secret(), 's')
    await retype(box(/token url/i), 'https://idp.example/token')
    expect(secret()).toHaveValue('')
  })
})

describe('12: the save after a removed secret', () => {
  it.each(['mouse', 'keyboard'])('is stopped once on the server page (%s)', async (how) => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'bearer' })] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(token(), 'for-the-old-url')
    await userEvent.clear(urlBox())
    await userEvent.type(urlBox(), 'https://new.example/mcp')
    await press(how, save)
    expect(backend.writes).toHaveLength(0)
    expect(screen.getByText(URL_NOTE)).toBeInTheDocument()
    expect(token()).toHaveFocus()
    await press(how, save)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
  })

  it.each(['mouse', 'keyboard'])('is stopped once on the create page (%s)', async (how) => {
    const { backend } = await newPage(orgAdmin)
    type(nameBox(), 'N')
    type(box(/alias/i), 'n')
    await tab(/bearer/i)
    type(token(), 't')
    await choose(/scope/i, 'Only me')
    type(urlBox(), 'https://n.example/mcp')
    await press(how, add)
    expect(backend.writes).toHaveLength(0)
    expect(token()).toHaveFocus()
    await press(how, add)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
  })

  it('opens Advanced to show the client secret field', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'oauth_user' })] })
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await loaded()
    await click(/^advanced$/i)
    type(secret(), 's')
    await click(/hide advanced/i)
    await retype(urlBox(), 'https://moved.example/mcp')
    await click(/save changes/i)
    await act(() => queryClient.cancelQueries())
    expect(secret()).toHaveFocus()
  })

  it.each([
    ['a new secret', () => type(token(), 'again')],
    ['Discard', () => click(/discard/i).then(() => type(urlBox(), 'https://other.example/mcp'))],
  ])('is not stopped after %s', async (_what, resolve) => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'bearer' })] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(token(), 't')
    await retype(urlBox(), 'https://new.example/mcp')
    await resolve()
    await click(/save changes/i)
    await waitFor(() => expect(backend.writes).toHaveLength(1))
  })
})

describe('13: connecting', () => {
  const oauthUser = () => mcpServer({ auth_type: 'oauth_user' })
  const connect = () => screen.findByRole('button', { name: 'Connect' })

  it('fails at once while offline and leaves saving possible', async () => {
    serve({ caller: orgAdmin, servers: [oauthUser()] })
    const respond = vi.mocked(fetch).getMockImplementation()!
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await loaded()
    const button = await connect()
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
      init?.method === 'POST' ? Promise.reject(new TypeError('offline')) : respond(input, init),
    ))
    act(() => onlineManager.setOnline(false))
    try {
      await userEvent.click(button)
      await screen.findByText('offline')
      expect(queryClient.getMutationCache().getAll().filter((m) => m.state.isPaused)).toHaveLength(0)
      type(nameBox(), 'Renamed')
      expect(saveButton()).toBeEnabled()
    } finally {
      act(() => onlineManager.setOnline(true))
    }
  })

  /** Starts a sign-in whose answer waits for release. */
  async function startConnect() {
    const backend = serve({ caller: orgAdmin, servers: [oauthUser()] })
    let release = () => {}
    const held = new Promise<void>((resolve) => (release = resolve))
    backend.hold = (method) => (method === 'POST' ? held : undefined)
    const go = vi.spyOn(oauth, 'navigateToAuthorization').mockReturnValue(true)
    const view = renderMCP('/mcp-servers/s1')
    await loaded()
    await userEvent.click(await connect())
    return { ...view, release, go }
  }

  it('locks the form while the sign-in starts', async () => {
    const { release, go } = await startConnect()
    expect(nameBox()).toBeDisabled()
    expect(urlBox()).toBeDisabled()
    release()
    await waitFor(() => expect(go).toHaveBeenCalled())
  })

  it('does not leave for the sign-in once the page is gone', async () => {
    const { release, go, router } = await startConnect()
    await act(() => router.navigate('/mcp-servers'))
    release()
    expect(await screen.findByText(/sign-in to docs mcp was not started/i)).toBeInTheDocument()
    expect(go).not.toHaveBeenCalled()
  })
})

describe('14: open confirmations', () => {
  const manual = () =>
    mcpServer({ auth_type: 'oauth_user', oauth_client_mode: 'manual', oauth_client_id: 'cid' })
  const dialog = () => screen.queryByRole('dialog')

  it.each([
    ['delete', () => click(/^delete$/i)],
    ['disconnect', async () => userEvent.click(await screen.findByRole('button', { name: 'Disconnect' }))],
    ['reset', () => click(/^advanced$/i).then(() => click(/use automatic client registration/i))],
  ])('closes the %s question when the server is deleted', async (_what, open) => {
    const backend = serve({ caller: orgAdmin, servers: [manual()] })
    const respond = vi.mocked(fetch).getMockImplementation()!
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) =>
      String(input).endsWith('/oauth/connection')
        ? ({ ok: true, status: 200, json: () => Promise.resolve({ server_id: 's1', status: 'connected' }) } as Response)
        : respond(input, init),
    ))
    const { queryClient } = renderMCP('/mcp-servers/s1')
    await loaded()
    await open()
    expect(dialog()).toBeInTheDocument()
    backend.servers = []
    await act(() => queryClient.invalidateQueries())
    await waitFor(() => expect(dialog()).toBeNull())
  })

  it('closes the delete question of the list when the server is gone', async () => {
    const backend = serve({ caller: orgAdmin, servers: [mcpServer()] })
    const { queryClient } = renderMCP('/mcp-servers')
    await userEvent.click(await screen.findByTitle('Delete server'))
    expect(dialog()).toBeInTheDocument()
    backend.servers = []
    await act(() => queryClient.invalidateQueries())
    await waitFor(() => expect(dialog()).toBeNull())
  })
})

describe('15: the note about a removed secret', () => {
  it('goes away with an auth type that has no secret', async () => {
    serve({ caller: orgAdmin, servers: [mcpServer({ auth_type: 'bearer' })] })
    renderMCP('/mcp-servers/s1')
    await loaded()
    type(token(), 't')
    await retype(urlBox(), 'https://new.example/mcp')
    expect(screen.getByText(URL_NOTE)).toBeInTheDocument()
    await tab(/^none$/i)
    expect(screen.queryByText(URL_NOTE)).toBeNull()
    await tab(/bearer/i)
    expect(screen.queryByText(URL_NOTE)).toBeNull()
  })
})
