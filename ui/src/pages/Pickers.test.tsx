/** Every picker and unpaged list offers what only a later page of the server holds. */
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactElement } from 'react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ToastProvider } from '../hooks/useToast'
import { LOCAL_STORAGE_KEY, SESSION_EXPIRY_KEY } from '../lib/constants'
import KeyCreatePage from './keys/KeyCreatePage'
import MCPServerCreatePage from './mcp/MCPServerCreatePage'
import { FallbackModelField } from './models/fields'
import ModelsListPage from './models/ModelsListPage'
import MCPAccessTab from './MCPAccessTab'
import ModelsAccessTab from './ModelsAccessTab'
import ServiceAccountsPage from './ServiceAccountsPage'
import SSOConfigPage from './SSOConfigPage'
import SystemUsersPage from './SystemUsersPage'
import TeamMCPAccessTab from './TeamMCPAccessTab'
import TeamMembersTab from './TeamMembersTab'
import TeamModelsTab from './TeamModelsTab'

const entry = (id: string, name: string) => ({ id, name, slug: id, created_at: '2026-01-01T00:00:00Z' })
const member = (id: string, userId: string) => ({
  id,
  user_id: userId,
  role: 'member',
  created_at: '2026-01-01T00:00:00Z',
})
const model = (id: string, name: string) => ({
  id,
  name,
  type: 'chat',
  provider: 'openai',
  is_active: true,
  source: 'api',
  aliases: [],
  max_context_tokens: 0,
})

const LISTS: Record<string, { id: string }[]> = {
  '/orgs/org-1/teams': [entry('t1', 'Team One'), entry('t2', 'Team Two')],
  '/orgs/org-1/service-accounts': [entry('s1', 'Robot One'), entry('s2', 'Robot Two')],
  '/orgs': [entry('org-1', 'Org One'), entry('org-2', 'Org Two')],
  '/models': [model('m1', 'model-one'), model('m2', 'model-two')],
  '/orgs/org-1/members': [member('om1', 'u1'), member('om2', 'u2')],
  '/orgs/org-1/teams/t1/members': [member('tm1', 'admin')],
  '/orgs/org-1/teams/t2/members': [member('tm2', 'u1')],
}

/** The path of a list whose second page fails. */
let broken = ''
/** Paths that refuse the caller. */
let forbidden: string[] = []
/** A path that cannot be read. */
let failing = ''
/** A path whose answer does not come. */
let held = ''
/** Allowlists by path. A save replaces one. */
let stored: Record<string, string[]> = {}
/** The organization of the caller. */
let callerOrg = 'org-1'
/** Set to make every read of an allowlist fail once it has been saved. */
let failAfterSave = false

const systemAdmin = { id: 'admin', role: 'system_admin', is_system_admin: true, teams: [] as object[] }
const orgMember = { id: 'admin', role: 'member', is_system_admin: false, teams: [] as object[] }
const teamAdmin = { ...orgMember, teams: [{ team_id: 't1', name: 'Team One', role: 'team_admin' }] }
let caller = systemAdmin
/** What only organization admins may read. */
const ORG_ADMIN_ONLY = ['/orgs/org-1/mcp-access', '/orgs/org-1/available-mcp-servers']

beforeEach(() => {
  broken = ''
  forbidden = []
  failing = ''
  held = ''
  stored = {}
  failAfterSave = false
  callerOrg = 'org-1'
  caller = systemAdmin
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_invented')
  localStorage.setItem(SESSION_EXPIRY_KEY, '2099-01-01T00:00:00Z')
  // A server that gives one entry per page, so the second is on the second page.
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init?: RequestInit) => {
      const [path, search] = input.replace('/api/v1', '').split('?')
      const cursor = new URLSearchParams(search).get('cursor')
      const list = LISTS[path]
      let status = 200
      let body: unknown = {}
      const sent = init?.method === 'PUT' ? (JSON.parse(init.body as string) as Record<string, string[]>) : undefined
      if (path === held) return new Promise<never>(() => {})
      if (sent) {
        stored[path] = sent.models ?? sent.servers
        if (failAfterSave) failing = path
        body = sent
      } else if (forbidden.includes(path)) {
        status = 403
        body = { error: { message: 'insufficient permissions' } }
      } else if (path === failing) {
        status = 500
        body = { error: { message: 'no answer' } }
      } else if (path === '/me') {
        body = { ...caller, org_id: callerOrg, mcp_personal_servers_enabled: false }
      } else if (path === '/license') {
        body = { features: ['sso_oidc', 'fallback_chains'] }
      } else if (path.startsWith('/users/')) {
        body = { display_name: `User ${path.slice('/users/'.length)}`, email: 'x@example.com' }
      } else if (path.endsWith('/available-mcp-servers')) {
        body = [
          { id: 'mcp-1', name: 'Docs server', alias: 'docs' },
          { id: 'mcp-2', name: 'Search server', alias: 'search' },
        ]
      } else if (path.endsWith('/mcp-access')) {
        body = { servers: stored[path] ?? ['mcp-1'] }
      } else if (path.endsWith('/model-access/options')) {
        body = { models: ['model-one', 'model-two'].map((name) => ({ name, provider: 'openai', is_pattern: false })) }
      } else if (path.endsWith('/model-access')) {
        body = { models: stored[path] ?? [] }
      } else if (list && cursor && path === broken) {
        status = 500
        body = { error: { message: 'page two is gone' } }
      } else if (list) {
        const from = list.findIndex((e) => e.id === cursor) + 1
        const more = from + 1 < list.length
        body = { data: list.slice(from, from + 1), has_more: more, next_cursor: more ? list[from].id : undefined }
      }
      return { ok: status < 400, status, statusText: String(status), json: () => Promise.resolve(body) }
    }),
  )
})

afterEach(() => {
  onlineManager.setOnline(true)
  vi.unstubAllGlobals()
  localStorage.clear()
})

function show(element: ReactElement, path = '/', url = path) {
  const router = createMemoryRouter([{ path, element }], { initialEntries: [url] })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <RouterProvider router={router} />
      </ToastProvider>
    </QueryClientProvider>,
  )
  return { router, client }
}

/** Renders a team tab under its real route, or an element that needs none. */
const showTab = (element: ReactElement) => show(element, '/teams/:teamId', '/teams/t1')

const button = (name: string | RegExp) => screen.findByRole('button', { name })
const choose = async (name: string) => userEvent.click(await screen.findByRole('option', { name: new RegExp(name) }))
const open = async (combobox: HTMLElement) => userEvent.click(combobox)

describe('key creation', () => {
  it('offers a team from the second page', async () => {
    show(<KeyCreatePage />)
    await userEvent.click(await screen.findByRole('tab', { name: 'Team Key' }))
    await open(screen.getByRole('combobox', { name: 'Team' }))
    expect(await screen.findByRole('option', { name: 'Team Two' })).toBeInTheDocument()
  })

  it('offers a service account from the second page', async () => {
    show(<KeyCreatePage />)
    await userEvent.click(await screen.findByRole('tab', { name: 'Service Account' }))
    await open(screen.getByRole('combobox', { name: 'Service Account' }))
    expect(await screen.findByRole('option', { name: 'Robot Two' })).toBeInTheDocument()
  })

  it('says that the teams could not be loaded instead of offering some of them', async () => {
    broken = '/orgs/org-1/teams'
    show(<KeyCreatePage />)
    await userEvent.click(await screen.findByRole('tab', { name: 'Team Key' }))
    expect(await screen.findByText('Teams could not be loaded: page two is gone')).toBeInTheDocument()
    await open(screen.getByRole('combobox', { name: 'Team' }))
    expect(screen.queryByRole('option', { name: 'Team One' })).not.toBeInTheDocument()
  })
})

describe('team pickers', () => {
  it('offers a team from the second page for a new MCP server', async () => {
    show(<MCPServerCreatePage />)
    await open(await screen.findByRole('combobox', { name: 'Scope' }))
    await choose('Team')
    await open(screen.getByRole('combobox', { name: 'Team' }))
    expect(await screen.findByRole('option', { name: 'Team Two' })).toBeInTheDocument()
  })

  it('offers a team from the second page for a new service account', async () => {
    show(<ServiceAccountsPage />)
    await userEvent.click((await screen.findAllByRole('button', { name: 'Create Service Account' }))[0])
    await open(within(screen.getByRole('dialog')).getByRole('combobox'))
    expect(await screen.findByRole('option', { name: 'Team Two' })).toBeInTheDocument()
  })
})

describe('picker names', () => {
  it('names the team picker of a new service account', async () => {
    show(<ServiceAccountsPage />)
    await userEvent.click((await screen.findAllByRole('button', { name: 'Create Service Account' }))[0])
    const picker = within(screen.getByRole('dialog')).getByRole('combobox', { name: 'Team' })
    await open(picker)
    expect(await screen.findByRole('listbox', { name: 'Team' })).toBeInTheDocument()
  })

  it('names the user picker of a new team member', async () => {
    show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
    await userEvent.click(await button('Add Member'))
    const picker = within(screen.getByRole('dialog')).getByRole('combobox', { name: 'User' })
    await vi.waitFor(() => expect(picker).toBeEnabled())
    await open(picker)
    expect(await screen.findByRole('listbox', { name: 'User' })).toBeInTheDocument()
  })
})

describe('model lists', () => {
  it('lists a model from the second page', async () => {
    show(<ModelsListPage />)
    expect(await screen.findByRole('link', { name: 'model-two' })).toBeInTheDocument()
  })

  it('offers a model from the second page as fallback', async () => {
    show(<FallbackModelField value="" onChange={vi.fn()} modelName="other" modelType="chat" />)
    const select = await screen.findByRole('combobox', { name: 'Fallback Model' })
    await vi.waitFor(() => expect(select).toBeEnabled())
    await open(select)
    expect(await screen.findByRole('option', { name: 'model-two' })).toBeInTheDocument()
  })

  it('the model list shows a failure instead of a part of the models', async () => {
    broken = '/models'
    showTab(<ModelsListPage />)
    expect(await screen.findByText('Failed to load the models.')).toBeInTheDocument()
    expect(screen.queryByText('model-one')).not.toBeInTheDocument()
    broken = ''
    await userEvent.click(await button('Retry'))
    expect(await screen.findByText('model-two')).toBeInTheDocument()
  })
})

describe('a caller who may not read the models', () => {
  it('is told so by the model list, without a retry', async () => {
    forbidden = ['/models']
    showTab(<ModelsListPage />)
    expect(await screen.findByText('Only system admins can read the list of models.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument()
    expect(screen.queryByText('No models configured.')).not.toBeInTheDocument()
  })
})

const saved = () => vi.mocked(fetch).mock.calls.filter((call) => (call as unknown[])[1] && (call[1] as RequestInit).method === 'PUT')

describe('an allowlist that could not be read', () => {
  it.each([
    ['organization models', <ModelsAccessTab />, '/orgs/org-1/model-access', 'model', /All models are accessible/],
    ['team models', <TeamModelsTab />, '/orgs/org-1/teams/t1/model-access', 'model', /All org-accessible models/],
    ['organization MCP servers', <MCPAccessTab />, '/orgs/org-1/mcp-access', 'MCP', /No global MCP servers are accessible/],
    ['team MCP servers', <TeamMCPAccessTab />, '/orgs/org-1/teams/t1/mcp-access', 'MCP', /no team restrictions/],
    ['MCP servers of the organization, on a team', <TeamMCPAccessTab />, '/orgs/org-1/mcp-access', 'MCP', /are enabled at the organization level/],
  ])('%s: says so, claims nothing and lets nothing be saved', async (_, element, path, kind, claim) => {
    failing = path
    showTab(element)
    expect(await screen.findByText(`Failed to load the ${kind === 'MCP' ? 'MCP' : 'model'} access.`)).toBeInTheDocument()
    expect(screen.queryByText(claim)).not.toBeInTheDocument()
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument()
    const save = screen.getByRole('button', { name: 'Save Changes' })
    expect(save).toBeDisabled()
    await userEvent.click(save)
    expect(saved()).toHaveLength(0)

    failing = ''
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect((await screen.findAllByRole('checkbox')).length).toBeGreaterThan(0)
  })
})

describe('a caller who may not read an MCP allowlist', () => {
  it.each([
    ['a team admin, for the organization list', <TeamMCPAccessTab />, teamAdmin, ORG_ADMIN_ONLY],
    ['a member, for the list of the team', <TeamMCPAccessTab />, orgMember, ['/orgs/org-1/teams/t1/mcp-access']],
    ['a member, on the organization tab', <MCPAccessTab />, orgMember, ORG_ADMIN_ONLY],
  ])('tells %s so, without a retry', async (_, element, who, refused) => {
    caller = who
    forbidden = refused
    showTab(element)
    expect(await screen.findByText('You are not allowed to read this MCP access.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument()
    expect(screen.queryByText(/are enabled at the organization level|No global MCP servers are accessible/)).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Save Changes' })).toBeDisabled()
  })
})

describe('saving an allowlist', () => {
  const sent = () =>
    vi
      .mocked(fetch)
      .mock.calls.map((call) => (call as unknown as [string, RequestInit?])[1])
      .filter((init) => init?.method === 'PUT')
      .map((init) => Object.values(JSON.parse(init?.body as string) as Record<string, string[]>)[0])

  it.each([
    ['organization models', <ModelsAccessTab />, '/orgs/org-1/model-access', ['model-one', 'model-two']],
    ['team models', <TeamModelsTab />, '/orgs/org-1/teams/t1/model-access', ['model-one', 'model-two']],
    ['organization MCP servers', <MCPAccessTab />, '/orgs/org-1/mcp-access', ['mcp-1', 'mcp-2']],
    ['team MCP servers', <TeamMCPAccessTab />, '/orgs/org-1/teams/t1/mcp-access', ['mcp-1', 'mcp-2']],
  ])('%s: starts the next save from the saved list when the refresh fails', async (_, element, path, ids) => {
    const [first, second] = ids
    stored['/orgs/org-1/mcp-access'] = ['mcp-1', 'mcp-2']
    stored[path] = [first]
    failAfterSave = true
    const { client } = showTab(element)
    // The servers are listed by name, the models by id.
    const box = (id: string) =>
      screen.findByRole('checkbox', {
        name: new RegExp({ 'mcp-1': 'Docs server', 'mcp-2': 'Search server' }[id] ?? id),
      })
    const save = () => userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))

    await userEvent.click(await box(second))
    await save()
    await vi.waitFor(() => expect(failing).toBe(path))
    await vi.waitFor(() => expect(client.isMutating() + client.isFetching()).toBe(0))

    await userEvent.click(await box(first))
    await save()
    await vi.waitFor(() => expect(sent()).toHaveLength(2))
    expect(sent()[1]).toEqual([second])
  })

  it.each([
    ['organization models', <ModelsAccessTab />, '/orgs/org-1/model-access', [/model-one/, /model-two/]],
    ['team models', <TeamModelsTab />, '/orgs/org-1/teams/t1/model-access', [/model-one/, /model-two/]],
    ['organization MCP servers', <MCPAccessTab />, '/orgs/org-1/mcp-access', [/Docs server/, /Search server/]],
    ['team MCP servers', <TeamMCPAccessTab />, '/orgs/org-1/teams/t1/mcp-access', [/Docs server/, /Search server/]],
  ])('%s: takes no change during a save and keeps the edits when it fails', async (_, element, path, names) => {
    const [first, second] = names
    stored['/orgs/org-1/mcp-access'] = ['mcp-1', 'mcp-2']
    stored[path] = []
    showTab(element)
    const box = (name: RegExp) => screen.findByRole('checkbox', { name })
    await userEvent.click(await box(first))

    const server = globalThis.fetch
    let fail = () => {}
    const waiting = new Promise<void>((resolve) => (fail = resolve))
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        if (init?.method !== 'PUT') return server(input, init)
        await waiting
        return { ok: false, status: 500, json: () => Promise.resolve({ error: { message: 'not saved' } }) }
      }),
    )
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))

    await vi.waitFor(async () => expect(await box(second)).toBeDisabled())
    expect(await box(first)).toBeDisabled()
    await userEvent.click(await box(second))
    await userEvent.click(await box(first))
    expect(await box(first)).toBeChecked()
    expect(await box(second)).not.toBeChecked()

    await act(async () => fail())
    expect(await screen.findByText('not saved')).toBeInTheDocument()
    expect(await box(first)).toBeChecked()
    expect(await box(second)).not.toBeChecked()
    expect(screen.getByRole('button', { name: 'Save Changes' })).toBeEnabled()
    await userEvent.click(await box(second))
    expect(await box(second)).toBeChecked()
  })
})

describe('unsaved MCP edits and another allowlist on the same page', () => {
  const docs = () => screen.findByRole('checkbox', { name: /Docs server/ })
  const search = () => screen.findByRole('checkbox', { name: /Search server/ })
  const save = () => screen.getByRole('button', { name: 'Save Changes' })

  type Shown = ReturnType<typeof show>
  const tabs = [
    {
      name: 'organization tab',
      element: <MCPAccessTab />,
      first: '/orgs/org-1/mcp-access',
      second: '/orgs/org-2/mcp-access',
      secondKey: ['mcp-access', 'org', 'org-2'],
      toSecond: async ({ client }: Shown) => {
        callerOrg = 'org-2'
        await act(() => client.refetchQueries({ queryKey: ['me'] }))
      },
    },
    {
      name: 'team tab',
      element: <TeamMCPAccessTab />,
      first: '/orgs/org-1/teams/t1/mcp-access',
      second: '/orgs/org-1/teams/t2/mcp-access',
      secondKey: ['mcp-access', 'team', 'org-1', 't2'],
      toSecond: async ({ router }: Shown) => {
        await act(() => router.navigate('/teams/t2'))
      },
    },
  ]

  /** Both lists offer both servers; the first grants none, the second only Search. */
  async function editFirst({ element, first, second }: (typeof tabs)[number]) {
    stored['/orgs/org-1/mcp-access'] = ['mcp-1', 'mcp-2']
    stored[first] = []
    stored[second] = ['mcp-2']
    const shown = showTab(element)
    await userEvent.click(await docs())
    expect(await docs()).toBeChecked()
    return shown
  }

  async function expectSecondAsStored() {
    await vi.waitFor(async () => expect(await search()).toBeChecked())
    expect(await docs()).not.toBeChecked()
    expect(save()).toBeDisabled()
  }

  it.each(tabs)('$name: shows the stored list of the other one, with nothing to save', async (tab) => {
    const shown = await editFirst(tab)
    await tab.toSecond(shown)
    await expectSecondAsStored()
    await userEvent.click(save())
    expect(saved()).toHaveLength(0)
  })

  it.each(tabs)('$name: a save that ends after the switch leaves the other one alone', async (tab) => {
    const shown = await editFirst(tab)
    const server = globalThis.fetch
    let answer = () => {}
    const waiting = new Promise<void>((resolve) => (answer = resolve))
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        if (init?.method === 'PUT' && input.endsWith(tab.first)) await waiting
        return server(input, init)
      }),
    )
    await userEvent.click(save())
    await tab.toSecond(shown)
    await vi.waitFor(async () => expect(await search()).toBeChecked())
    expect(await docs()).not.toBeChecked()

    // No new read of the other list, so what the save writes to its cache stays visible.
    failing = tab.second
    await act(async () => answer())
    await vi.waitFor(() => expect(shown.client.isMutating() + shown.client.isFetching()).toBe(0))
    expect(shown.client.getQueryData(tab.secondKey)).toEqual({ servers: ['mcp-2'] })
    await expectSecondAsStored()

    // Edits made now start from the list shown and are sent for it.
    failing = ''
    await userEvent.click(await docs())
    await userEvent.click(save())
    await vi.waitFor(() => expect(stored[tab.second]).toEqual(['mcp-2', 'mcp-1']))
    expect(stored[tab.first]).toEqual(['mcp-1'])
  })
})

describe('an edit accepted before the checkboxes are disabled', () => {
  it.each([
    ['organization models', <ModelsAccessTab />, '/orgs/org-1/model-access', [/model-one/, /model-two/]],
    ['team models', <TeamModelsTab />, '/orgs/org-1/teams/t1/model-access', [/model-one/, /model-two/]],
    ['organization MCP servers', <MCPAccessTab />, '/orgs/org-1/mcp-access', [/Docs server/, /Search server/]],
    ['team MCP servers', <TeamMCPAccessTab />, '/orgs/org-1/teams/t1/mcp-access', [/Docs server/, /Search server/]],
  ])('%s: stays after the save', async (_, element, path, names) => {
    const [first, second] = names
    stored['/orgs/org-1/mcp-access'] = ['mcp-1', 'mcp-2']
    stored[path] = []
    const { client } = showTab(element)
    const box = (name: RegExp) => screen.findByRole('checkbox', { name })
    await userEvent.click(await box(first))
    const late = await box(second)

    // No wait between the two: the tab has not yet rendered the running save.
    fireEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    fireEvent.click(late)
    expect(late).toBeChecked()

    await vi.waitFor(() => expect(saved()).toHaveLength(1))
    await vi.waitFor(() => expect(client.isMutating() + client.isFetching()).toBe(0))
    await vi.waitFor(async () => expect(await box(first)).toBeEnabled())
    expect(await box(second)).toBeChecked()
    expect(screen.getByRole('button', { name: 'Save Changes' })).toBeEnabled()
    expect(stored[path]).toHaveLength(1)
  })
})

describe('a save paused offline, sent after another allowlist is shown', () => {
  type Shown = ReturnType<typeof show>
  const toOrg = async ({ client }: Shown) => {
    callerOrg = 'org-2'
    await act(async () => void client.setQueryData(['me'], (me: object) => ({ ...me, org_id: 'org-2' })))
  }
  const toTeam = async ({ router }: Shown) => {
    await act(() => router.navigate('/teams/t2'))
  }

  it.each([
    {
      name: 'organization models',
      element: <ModelsAccessTab />,
      box: /model-one/,
      sent: { models: ['model-one'] },
      paths: ['/orgs/org-1/model-access', '/orgs/org-2/model-access'],
      keys: [['model-access', 'org-1'], ['model-access', 'org-2']],
      switchAway: toOrg,
    },
    {
      name: 'team models',
      element: <TeamModelsTab />,
      box: /model-one/,
      sent: { models: ['model-one'] },
      paths: ['/orgs/org-1/teams/t1/model-access', '/orgs/org-1/teams/t2/model-access'],
      keys: [['team-model-access', 'org-1', 't1'], ['team-model-access', 'org-1', 't2']],
      switchAway: toTeam,
    },
    {
      name: 'organization MCP servers',
      element: <MCPAccessTab />,
      box: /Docs server/,
      sent: { servers: ['mcp-1'] },
      paths: ['/orgs/org-1/mcp-access', '/orgs/org-2/mcp-access'],
      keys: [['mcp-access', 'org', 'org-1'], ['mcp-access', 'org', 'org-2']],
      switchAway: toOrg,
    },
    {
      name: 'team MCP servers',
      element: <TeamMCPAccessTab />,
      box: /Docs server/,
      sent: { servers: ['mcp-1'] },
      paths: ['/orgs/org-1/teams/t1/mcp-access', '/orgs/org-1/teams/t2/mcp-access'],
      keys: [['mcp-access', 'team', 'org-1', 't1'], ['mcp-access', 'team', 'org-1', 't2']],
      switchAway: toTeam,
    },
  ])('$name: goes to the one it was made for', async ({ element, box, sent, paths, keys, switchAway }) => {
    const [first, second] = paths
    stored['/orgs/org-1/mcp-access'] = ['mcp-1', 'mcp-2']
    stored[first] = []
    const shown = showTab(element)
    await userEvent.click(await screen.findByRole('checkbox', { name: box }))

    act(() => onlineManager.setOnline(false))
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    await vi.waitFor(() => expect(shown.client.getMutationCache().getAll()[0]?.state.isPaused).toBe(true))
    await switchAway(shown)
    // Back online only once the tab has rendered for the other one.
    await vi.waitFor(() => expect(shown.client.getQueryCache().find({ queryKey: keys[1] })).toBeDefined())
    expect(saved()).toHaveLength(0)
    // The other list is not read, so only the save could put something in its cache.
    failing = second
    await act(async () => onlineManager.setOnline(true))

    await vi.waitFor(() => expect(saved()).toHaveLength(1))
    await vi.waitFor(() => expect(shown.client.isMutating() + shown.client.isFetching()).toBe(0))
    expect(saved()[0][0]).toBe(`/api/v1${first}`)
    expect(shown.client.getQueryData(keys[0])).toEqual(sent)
    expect(shown.client.getQueryData(keys[1])).toBeUndefined()
    expect(stored[second]).toBeUndefined()
  })
})

describe('a team model save that is answered after another team is shown', () => {
  it('writes and refreshes what belongs to the team it was sent for', async () => {
    const server = globalThis.fetch
    let answer = () => {}
    const waiting = new Promise<void>((resolve) => (answer = resolve))
    let started = false
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        if (init?.method === 'PUT') {
          started = true
          await waiting
        }
        return server(input, init)
      }),
    )
    const { client, router } = showTab(<TeamModelsTab />)
    const options = (team: string) => client.getQueryState(['model-options', 'team', 'org-1', team])
    await userEvent.click(await screen.findByRole('checkbox', { name: /model-one/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    await vi.waitFor(() => expect(started).toBe(true))

    await act(() => router.navigate('/teams/t2'))
    await vi.waitFor(() => expect(options('t2')?.data).toBeDefined())
    await vi.waitFor(() => expect(client.isFetching()).toBe(0))
    await act(async () => answer())
    await vi.waitFor(() => expect(client.isMutating() + client.isFetching()).toBe(0))

    expect(client.getQueryData(['team-model-access', 'org-1', 't1'])).toEqual({ models: ['model-one'] })
    expect(client.getQueryData(['team-model-access', 'org-1', 't2'])).toEqual({ models: [] })
    expect(options('t1')?.isInvalidated).toBe(true)
    expect(options('t2')?.isInvalidated).toBe(false)
  })
})

describe('the team allowlist while it is being read', () => {
  it('does not say that all models are allowed', async () => {
    held = '/orgs/org-1/teams/t1/model-access'
    const { client } = showTab(<TeamModelsTab />)
    await vi.waitFor(() => expect(client.getQueryData(['model-options', 'team', 'org-1', 't1'])).toBeDefined())
    // The card holds the value and its label, nothing else.
    expect(screen.getByText('Allowed Models').parentElement).toHaveTextContent(/^-Allowed Models$/)
  })
})

describe('organization lists', () => {
  it('offers an organization from the second page for a new user', async () => {
    show(<SystemUsersPage />)
    await userEvent.click((await screen.findAllByRole('button', { name: 'Create User' }))[0])
    await open(within(screen.getByRole('dialog')).getByRole('combobox'))
    expect(await screen.findByRole('option', { name: 'Org Two' })).toBeInTheDocument()
  })

  it('links the single sign-on settings of an organization from the second page', async () => {
    show(<SSOConfigPage />)
    expect(await screen.findByRole('link', { name: /Org Two/ })).toBeInTheDocument()
  })
})

describe('team member picker', () => {
  it('offers an organization member from the second page', async () => {
    show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
    const add = await button('Add Member')
    const asked = () => vi.mocked(fetch).mock.calls.filter(([url]) => String(url).includes('/users/u2'))
    // One request per member, so none before the dialog is wanted.
    await vi.waitFor(() => expect(screen.getByText('User admin')).toBeInTheDocument())
    expect(asked()).toHaveLength(0)
    await userEvent.click(add)
    const select = within(screen.getByRole('dialog')).getAllByRole('combobox')[0]
    await vi.waitFor(() => expect(select).toBeEnabled())
    await open(select)
    expect(await screen.findByRole('option', { name: /User u2/ })).toBeInTheDocument()
  })

  it('cancels the running requests when the dialog closes, and loads again when it opens', async () => {
    const server = globalThis.fetch
    const signals: AbortSignal[] = []
    let holding = true
    vi.stubGlobal(
      'fetch',
      vi.fn((input: string, init?: RequestInit) => {
        if (!holding || !input.includes('/users/u2') || !init?.signal) return server(input, init)
        const { signal } = init
        signals.push(signal)
        // Like fetch: no answer, and a rejection once the request is aborted.
        return new Promise<never>((_, reject) => signal.addEventListener('abort', () => reject(signal.reason)))
      }),
    )
    show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
    const dialogPicker = () => within(screen.getByRole('dialog')).getByRole('combobox', { name: 'User' })
    await userEvent.click(await button('Add Member'))
    await vi.waitFor(() => expect(signals).toHaveLength(1))
    expect(signals[0].aborted).toBe(false)

    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
    expect(signals[0].aborted).toBe(true)

    holding = false
    await userEvent.click(await button('Add Member'))
    await vi.waitFor(() => expect(dialogPicker()).toBeEnabled())
    await open(dialogPicker())
    expect(await screen.findByRole('option', { name: /User u2/ })).toBeInTheDocument()
    await userEvent.keyboard('{Escape}{Escape}')

    // The complete list stays: the next opening offers it without reading it again.
    const asked = () => vi.mocked(fetch).mock.calls.filter(([url]) => String(url).includes('/users/u2')).length
    const before = asked()
    await userEvent.click(await button('Add Member'))
    await vi.waitFor(() => expect(dialogPicker()).toBeEnabled())
    await open(dialogPicker())
    expect(await screen.findByRole('option', { name: /User u2/ })).toBeInTheDocument()
    expect(asked()).toBe(before)
  })

  describe('adding a member', () => {
    const dialog = () => screen.getByRole('dialog', { name: 'Add Team Member' })
    const picker = () => within(dialog()).getByRole('combobox', { name: 'User' })
    const posts = () => vi.mocked(fetch).mock.calls.filter((call) => (call[1] as RequestInit | undefined)?.method === 'POST')

    async function pick(name: string) {
      await vi.waitFor(() => expect(picker()).toBeEnabled())
      await open(picker())
      await choose(name)
    }
    async function submit() {
      await userEvent.click(await button('Add Member'))
      await pick('User u1')
      await userEvent.click(within(dialog()).getByRole('button', { name: 'Add Member' }))
    }
    const added = () => ({ ok: true, status: 201, json: () => Promise.resolve({}) })

    it('closes the dialog on success', async () => {
      const server = globalThis.fetch
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: string, init?: RequestInit) => (init?.method === 'POST' ? added() : server(input, init))),
      )
      show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
      await submit()
      await vi.waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
      expect(screen.getByText('Member added to team')).toBeInTheDocument()
    })

    it('leaves a dialog opened anew alone when the answer of the dismissed one arrives', async () => {
      const server = globalThis.fetch
      let answer = () => {}
      const waiting = new Promise<void>((resolve) => (answer = resolve))
      let holdOptions = false
      const optionSignals: AbortSignal[] = []
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: string, init?: RequestInit) => {
          if (init?.method === 'POST') {
            await waiting
            return added()
          }
          if (holdOptions && input.includes('/users/u2') && init?.signal) {
            const { signal } = init
            optionSignals.push(signal)
            return new Promise<never>((_, reject) => signal.addEventListener('abort', () => reject(signal.reason)))
          }
          return server(input, init)
        }),
      )
      const { client } = show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
      await submit()
      await userEvent.keyboard('{Escape}')
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

      await userEvent.click(await button('Add Member'))
      await pick('User u2')
      // A renewal of the options is under way when the first answer arrives.
      holdOptions = true
      act(() => void client.invalidateQueries({ queryKey: ['org-member-options'] }))
      await vi.waitFor(() => expect(optionSignals).toHaveLength(1))

      await act(async () => answer())
      expect(await screen.findByText('Member added to team')).toBeInTheDocument()
      await vi.waitFor(() => expect(picker()).toBeEnabled())
      expect(picker()).toHaveTextContent('User u2')
      expect(within(dialog()).getByRole('button', { name: 'Add Member' })).toBeEnabled()
      expect(optionSignals[0].aborted).toBe(false)
    })

    it('fails at once offline and sends nothing later', async () => {
      const server = globalThis.fetch
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: string, init?: RequestInit) => {
          if (init?.method !== 'POST') return server(input, init)
          if (!onlineManager.isOnline()) throw new TypeError('Failed to fetch')
          return added()
        }),
      )
      const { client } = show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
      await userEvent.click(await button('Add Member'))
      await pick('User u1')
      act(() => onlineManager.setOnline(false))
      await userEvent.click(within(dialog()).getByRole('button', { name: 'Add Member' }))

      expect(await screen.findByText('Failed to fetch')).toBeInTheDocument()
      expect(client.getMutationCache().getAll().some((m) => m.state.isPaused)).toBe(false)
      await userEvent.click(within(dialog()).getByRole('button', { name: 'Cancel' }))
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

      const before = posts().length
      await act(async () => onlineManager.setOnline(true))
      await vi.waitFor(() => expect(client.isMutating() + client.isFetching()).toBe(0))
      expect(posts()).toHaveLength(before)
    })
  })

  it('leaves out someone who is on another page of the member table', async () => {
    const path = '/orgs/org-1/teams/t1/members'
    const before = LISTS[path]
    LISTS[path] = [member('tm1', 'admin'), member('tm3', 'u2')]
    try {
      show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
      await userEvent.click(await button('Add Member'))
      const select = within(screen.getByRole('dialog')).getAllByRole('combobox')[0]
      await vi.waitFor(() => expect(select).toBeEnabled())
      await open(select)
      expect(await screen.findByRole('option', { name: /User u1/ })).toBeInTheDocument()
      expect(screen.queryByRole('option', { name: /User u2/ })).not.toBeInTheDocument()
    } finally {
      LISTS[path] = before
    }
  })

  describe('while the team members are renewed', () => {
    const path = '/orgs/org-1/teams/t1/members'
    let before: { id: string }[]
    beforeEach(() => (before = LISTS[path]))
    afterEach(() => {
      LISTS[path] = before
    })

    const dialogPicker = () => within(screen.getByRole('dialog')).getByRole('combobox', { name: 'User' })
    async function openDialog() {
      await userEvent.click(await button('Add Member'))
      await vi.waitFor(() => expect(dialogPicker()).toBeEnabled())
    }
    const renew = (client: QueryClient) => act(() => client.refetchQueries({ queryKey: ['team-members'] }))

    it('offers nobody from an earlier opening of the dialog', async () => {
      show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
      await openDialog()
      await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))
      held = path
      await userEvent.click(await button('Add Member'))
      expect(dialogPicker()).toBeDisabled()
    })

    it('offers nobody while the read is under way', async () => {
      const { client } = show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
      await openDialog()
      held = path
      act(() => void client.refetchQueries({ queryKey: ['team-members'] }))
      await vi.waitFor(() => expect(dialogPicker()).toBeDisabled())
    })

    it('offers nobody after the read failed', async () => {
      const { client } = show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
      await openDialog()
      failing = path
      await renew(client)
      expect(await screen.findByText('Team members could not be loaded: no answer')).toBeInTheDocument()
      await open(dialogPicker())
      expect(screen.queryByRole('option')).not.toBeInTheDocument()
    })

    it('drops the chosen person who turns out to be a member', async () => {
      const { client } = show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
      await openDialog()
      await open(dialogPicker())
      await choose('User u1')
      expect(dialogPicker()).toHaveTextContent('User u1')
      LISTS[path] = [member('tm1', 'admin'), member('tm3', 'u1')]
      await renew(client)
      await vi.waitFor(() => expect(dialogPicker()).not.toHaveTextContent('User u1'))
      // Leaving the team again does not bring the choice back.
      LISTS[path] = [member('tm1', 'admin')]
      await renew(client)
      // Once the person is offered again, the renewed list has arrived.
      await open(dialogPicker())
      expect(await screen.findByRole('option', { name: /User u1/ })).toBeInTheDocument()
      expect(dialogPicker()).not.toHaveTextContent('User u1')
    })
  })

  it('leaves out the members of the team shown, not of the one the list was first read for', async () => {
    const { router } = show(<TeamMembersTab />, '/teams/:teamId', '/teams/t1')
    const openPicker = async () => {
      await userEvent.click(await button('Add Member'))
      const select = within(screen.getByRole('dialog')).getAllByRole('combobox')[0]
      await vi.waitFor(() => expect(select).toBeEnabled())
      await open(select)
    }
    await openPicker()
    expect(await screen.findByRole('option', { name: /User u1/ })).toBeInTheDocument()
    await userEvent.keyboard('{Escape}{Escape}')

    await act(() => router.navigate('/teams/t2'))
    await screen.findByText('User u1')
    await openPicker()
    expect(await screen.findByRole('option', { name: /User u2/ })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: /User u1/ })).not.toBeInTheDocument()
  })
})
