import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { QueryClient } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createForm, flush, keyPage, renderKeys } from './testHarness'
import {
  makeKey,
  MEMBER,
  ORG_ADMIN,
  PLAINTEXT,
  ROTATED,
  serve,
  SYSTEM_ADMIN,
  TEAM_ADMIN,
  type FakeServer,
} from './testServer'

const DAY = 86_400_000
const inDays = (days: number) => new Date(Date.now() + days * DAY).toISOString()

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
  sessionStorage.clear()
})

const nameBox = () => screen.getByRole('textbox', { name: /^name$/i })
const button = (name: RegExp | string) => screen.getByRole('button', { name })
const queryButton = (name: RegExp | string) => screen.queryByRole('button', { name })
const dialog = (title: RegExp) => screen.getByRole('heading', { name: title }).closest<HTMLElement>('[role="dialog"]')!

/** Everywhere the plaintext of a key must never be. */
function expectNowhere(secret: string, queryClient: QueryClient, location: unknown) {
  const cached = JSON.stringify([
    queryClient.getQueryCache().getAll().map((q) => [q.queryKey, q.state.data]),
    queryClient.getMutationCache().getAll().map((m) => [m.state.data, m.state.variables]),
  ])
  expect(cached).not.toContain(secret)
  expect(JSON.stringify({ ...localStorage })).not.toContain(secret)
  expect(JSON.stringify({ ...sessionStorage })).not.toContain(secret)
  expect(JSON.stringify([location, window.history.state, window.location.href])).not.toContain(secret)
}

async function createKey(name = 'New Key') {
  await createForm()
  await userEvent.type(nameBox(), name)
  await userEvent.click(button('Create Key'))
}

async function chooseOption(select: RegExp, option: RegExp) {
  await userEvent.click(screen.getByRole('combobox', { name: select }))
  await userEvent.click(screen.getByRole('option', { name: option }))
}

async function optionsOf(select: RegExp): Promise<string[]> {
  await userEvent.click(screen.getByRole('combobox', { name: select }))
  const options = screen.getAllByRole('option').map((o) => o.textContent ?? '')
  await userEvent.keyboard('{Escape}')
  return options
}

// ---------------------------------------------------------------------------
// Role x key type x action
// ---------------------------------------------------------------------------

const MATRIX_KEYS = [
  { id: 'own', name: 'Own key', key_type: 'user_key', user_id: 'SELF', team_id: null },
  { id: 'other', name: 'Other key', key_type: 'user_key', user_id: 'someone', team_id: 'team-1' },
  { id: 'team1', name: 'Team one key', key_type: 'team_key', user_id: null, team_id: 'team-1' },
  { id: 'team2', name: 'Team two key', key_type: 'team_key', user_id: null, team_id: 'team-2' },
  { id: 'sa', name: 'Service key', key_type: 'sa_key', user_id: null, team_id: null },
  { id: 'session', name: 'Session key', key_type: 'session_key', user_id: 'SELF', team_id: null },
] as const

/** E edit, R rotate, X revoke. */
const ROLES = [
  { role: 'org_admin', me: ORG_ADMIN, admin: true, may: { own: 'ERX', other: 'ERX', team1: 'ERX', team2: 'ERX', sa: 'ERX' } },
  { role: 'system_admin', me: SYSTEM_ADMIN, admin: true, may: { own: 'ERX', other: 'ERX', team1: 'ERX', team2: 'ERX', sa: 'ERX' } },
  { role: 'team_admin', me: TEAM_ADMIN, admin: false, may: { own: 'ERX', other: '', team1: 'ER', team2: '', sa: '' } },
  { role: 'member', me: MEMBER, admin: false, may: { own: 'ERX', other: '', team1: '', team2: '', sa: '' } },
] as const

const matrixKeys = (self: string) =>
  MATRIX_KEYS.map((k) => makeKey({ ...k, user_id: k.user_id === 'SELF' ? self : k.user_id }))

describe.each(ROLES)('as $role', ({ me, admin, may }) => {
  it('the list offers each key only its actions, and no page for a session key', async () => {
    serve({ me, keys: matrixKeys(me.id) })
    renderKeys()
    await screen.findByText('Own key')
    await screen.findByRole('link', { name: 'Own key' })
    for (const key of MATRIX_KEYS) {
      const row = within(screen.getByText(key.name).closest('tr')!)
      const allowed = key.id === 'session' ? '' : may[key.id]
      expect(row.queryByRole('link', { name: key.name }) !== null, `${key.id} link`).toBe(key.id !== 'session')
      expect(row.queryByRole('link', { name: 'Edit key' }) !== null, `${key.id} edit`).toBe(allowed.includes('E'))
      expect(row.queryByRole('button', { name: 'Rotate key' }) !== null, `${key.id} rotate`).toBe(allowed.includes('R'))
      expect(row.queryByRole('button', { name: 'Revoke key' }) !== null, `${key.id} revoke`).toBe(allowed.includes('X'))
    }
  })

  it.each(MATRIX_KEYS.filter((k) => k.id !== 'session'))('the page of $id', async (key) => {
    const server = serve({ me, keys: matrixKeys(me.id) })
    renderKeys(`/keys/${key.id}`)
    await keyPage(key.name)
    const editable = may[key.id as keyof typeof may].includes('E')
    expect(screen.queryByRole('textbox', { name: /^name$/i }) !== null).toBe(editable)
    expect(screen.queryByRole('combobox', { name: /expires at/i }) !== null).toBe(editable)
    expect(screen.queryByRole('spinbutton', { name: /daily token limit/i }) !== null).toBe(admin)
    expect(screen.queryByRole('heading', { name: 'Model Access' }) !== null).toBe(admin)
    expect(queryButton(/save changes|rotate|revoke|delete/i)).not.toBeInTheDocument()
    await flush()
    expect(server.requests.some((r) => r.path.endsWith('/model-access'))).toBe(admin)
  })

  it('shows nothing of a session key opened by its address', async () => {
    const server = serve({ me, keys: matrixKeys(me.id) })
    renderKeys('/keys/session')
    expect(await screen.findByText(/api key not found/i)).toBeInTheDocument()
    expect(screen.queryByText('Session key')).not.toBeInTheDocument()
    expect(server.requests.some((r) => r.path.endsWith('/model-access'))).toBe(false)
  })
})

// ---------------------------------------------------------------------------
// Create
// ---------------------------------------------------------------------------

describe('create payloads', () => {
  it('a member sends name, type, expiry and their own id, nothing else', async () => {
    const server = serve()
    renderKeys('/keys/new')
    await createKey('  Mine  ')
    await waitFor(() => expect(server.sent('POST')).toHaveLength(1))
    const body = server.sent('POST')[0].body as Record<string, string>
    expect(Object.keys(body).sort()).toEqual(['expires_at', 'key_type', 'name', 'user_id'])
    expect(body).toMatchObject({ name: 'Mine', key_type: 'user_key', user_id: 'user-1' })
    expect(Math.abs(Date.parse(body.expires_at) - Date.parse(inDays(90)))).toBeLessThan(60_000)
  })

  it('an org admin sends every filled limit', async () => {
    const server = serve({ me: ORG_ADMIN })
    renderKeys('/keys/new')
    await createForm()
    await userEvent.type(nameBox(), 'All')
    await chooseOption(/expires in/i, /never/i)
    const fill = async (label: RegExp, value: string) =>
      userEvent.type(screen.getByRole(/cost/.test(label.source) ? 'textbox' : 'spinbutton', { name: label }), value)
    await waitFor(() => expect(screen.getByRole('textbox', { name: /daily cost/i })).toBeEnabled())
    await fill(/daily token/i, '1')
    await fill(/monthly token/i, '2')
    await fill(/daily cost/i, '3,50')
    await fill(/monthly cost/i, '4')
    await fill(/requests per minute/i, '5')
    await fill(/tokens \/ minute/i, '6')
    await fill(/requests per day/i, '7')
    await userEvent.click(button('Create Key'))
    await waitFor(() => expect(server.sent('POST')).toHaveLength(1))
    expect(server.sent('POST')[0].body).toEqual({
      name: 'All',
      key_type: 'user_key',
      user_id: 'user-admin',
      daily_token_limit: 1,
      monthly_token_limit: 2,
      daily_cost_limit: '3.5',
      monthly_cost_limit: '4',
      requests_per_minute: 5,
      tokens_per_minute: 6,
      requests_per_day: 7,
    })
    expect(server.sent('PUT')).toHaveLength(0)
  })

  it('a user key with several teams needs a team and still sends none', async () => {
    const server = serve({ teams: [{ id: 'team-1', name: 'One' }, { id: 'team-2', name: 'Two' }] })
    renderKeys('/keys/new')
    await screen.findByRole('combobox', { name: /team/i })
    await createKey()
    expect(screen.getByText('Select a team for this key')).toBeInTheDocument()
    expect(server.sent('POST')).toHaveLength(0)
    await chooseOption(/team/i, /two/i)
    await userEvent.click(button('Create Key'))
    await waitFor(() => expect(server.sent('POST')).toHaveLength(1))
    expect(server.sent('POST')[0].body).not.toHaveProperty('team_id')
  })

  it.each([
    ['Team Key', /team/i, /one/i, { team_id: 'team-1' }],
    ['Service Account', /service account/i, /ci/i, { service_account_id: 'sa-1' }],
  ])('a %s is sent with its owner and no user', async (tab, select, option, owner) => {
    const server = serve({ me: ORG_ADMIN, teams: [{ id: 'team-1', name: 'One' }] })
    renderKeys('/keys/new')
    await createForm()
    await userEvent.type(nameBox(), 'Shared')
    await userEvent.click(screen.getByRole('tab', { name: tab }))
    await chooseOption(select, option)
    await userEvent.click(button('Create Key'))
    await waitFor(() => expect(server.sent('POST')).toHaveLength(1))
    expect(server.sent('POST')[0].body).toMatchObject(owner)
    expect(server.sent('POST')[0].body).not.toHaveProperty('user_id')
  })
})

describe('restricting models while creating', () => {
  async function restrict(server: FakeServer) {
    renderKeys('/keys/new')
    await createForm()
    await userEvent.type(nameBox(), 'Restricted')
    await userEvent.click(screen.getByRole('switch', { name: /restrict models/i }))
    await screen.findByRole('checkbox', { name: /gpt-test/i })
    return server
  }

  it('creates nothing while no model is selected', async () => {
    const server = await restrict(serve({ me: ORG_ADMIN }))
    await userEvent.click(button('Create Key'))
    expect(screen.getByText(/select at least one model/i)).toBeInTheDocument()
    await flush()
    expect(server.sent('POST')).toHaveLength(0)
  })

  it('restricts the new key to the selection', async () => {
    const server = await restrict(serve({ me: ORG_ADMIN }))
    await userEvent.click(screen.getByRole('checkbox', { name: /llama-test/i }))
    await userEvent.click(button('Create Key'))
    expect(await screen.findByText(PLAINTEXT)).toBeInTheDocument()
    expect(server.sent('PUT', '/orgs/org-1/keys/key-new/model-access')[0].body).toEqual({ models: ['llama-test'] })
    expect(screen.queryByText(/not restricted/i)).not.toBeInTheDocument()
  })

  it('says that the key is not restricted when that fails, and lets the key page set it', async () => {
    const server = serve({ me: ORG_ADMIN })
    server.intercept = (r) =>
      r.method === 'PUT' && server.sent('PUT').length === 1
        ? { status: 400, body: { error: { message: 'model not allowed by team: llama-test' } } }
        : undefined
    await restrict(server)
    await userEvent.click(screen.getByRole('checkbox', { name: /llama-test/i }))
    await userEvent.click(button('Create Key'))
    const shown = await screen.findByRole('heading', { name: /key created/i })
    const created = within(shown.closest<HTMLElement>('[role="dialog"]')!)
    expect(created.getByRole('alert')).toHaveTextContent(/NOT restricted.*model not allowed by team/i)
    await userEvent.click(button('Done'))

    await keyPage('Restricted')
    expect(await screen.findByText(/no model is selected/i)).toBeInTheDocument()
    await userEvent.click(await screen.findByRole('checkbox', { name: /gpt-test/i }))
    await userEvent.click(button('Save Changes'))
    await waitFor(() => expect(server.access['key-new']).toEqual(['gpt-test']))
  })

  it('offers no restriction to a member', async () => {
    serve()
    renderKeys('/keys/new')
    await createForm()
    expect(screen.queryByRole('switch', { name: /restrict models/i })).not.toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: /model access/i })).not.toBeInTheDocument()
  })
})

// ---------------------------------------------------------------------------
// The key that is shown once
// ---------------------------------------------------------------------------

describe('the new key', () => {
  it('is in no cache, store or address, while shown and after', async () => {
    serve()
    const { router, queryClient } = renderKeys('/keys/new')
    await createKey()
    expect(await screen.findByText(PLAINTEXT)).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/keys/new')
    expectNowhere(PLAINTEXT, queryClient, router.state.location)

    await userEvent.click(button('Done'))
    await keyPage('New Key')
    expect(router.state.location.pathname).toBe('/keys/key-new')
    expect(screen.queryByText(/leave without|discard changes/i)).not.toBeInTheDocument()
    expect(document.body.textContent).not.toContain(PLAINTEXT)
    expectNowhere(PLAINTEXT, queryClient, router.state.location)
  })

  it('is not left behind without a question, and is gone after leaving', async () => {
    serve()
    const { router, queryClient } = renderKeys('/keys/new', ['/keys'])
    await createKey()
    await screen.findByText(PLAINTEXT)
    const reload = new Event('beforeunload', { cancelable: true })
    window.dispatchEvent(reload)
    expect(reload.defaultPrevented).toBe(true)

    await router.navigate(-1)
    await screen.findByRole('heading', { name: /leave without copying/i })
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('heading', { name: /leave without copying/i })).not.toBeInTheDocument()
    expect(screen.getByText(PLAINTEXT)).toBeInTheDocument()

    await router.navigate('/elsewhere')
    await screen.findByRole('heading', { name: /leave without copying/i })
    await userEvent.click(within(dialog(/leave without copying/i)).getByRole('button', { name: 'Leave page' }))
    expect(await screen.findByText('elsewhere')).toBeInTheDocument()
    expect(document.body.textContent).not.toContain(PLAINTEXT)
    expectNowhere(PLAINTEXT, queryClient, router.state.location)
  })

  it('is shown even when leaving was tried while it was being created', async () => {
    const server = serve()
    let release = () => {}
    server.intercept = (r) =>
      r.method === 'POST' ? new Promise((resolve) => (release = () => resolve(undefined))) : undefined
    const { router } = renderKeys('/keys/new', ['/keys'])
    await createKey()
    await router.navigate(-1)
    expect(await screen.findByText(/still being created/i)).toBeInTheDocument()
    release()
    expect(await screen.findByText(PLAINTEXT)).toBeInTheDocument()
    await flush()
    expect(router.state.location.pathname).toBe('/keys/new')
    expect(screen.queryByText(/still being created|leave without copying/i)).not.toBeInTheDocument()
  })

  it('of a rotation is shown, guarded and cached nowhere', async () => {
    serve()
    const { router, queryClient } = renderKeys('/keys')
    await userEvent.click(await screen.findByRole('button', { name: 'Rotate key' }))
    await userEvent.click(within(dialog(/rotate api key/i)).getByRole('button', { name: 'Rotate' }))
    expect(await screen.findByText(ROTATED)).toBeInTheDocument()
    expectNowhere(ROTATED, queryClient, router.state.location)

    await router.navigate('/elsewhere')
    expect(await screen.findByRole('heading', { name: /leave without copying/i })).toBeInTheDocument()
    await userEvent.keyboard('{Escape}')
    await userEvent.click(button('Done'))
    expect(screen.queryByText(ROTATED)).not.toBeInTheDocument()
    expectNowhere(ROTATED, queryClient, router.state.location)
  })

  it('does not appear after a refused creation, which keeps the form', async () => {
    const server = serve()
    server.intercept = (r) =>
      r.method === 'POST' ? { status: 403, body: { error: { message: 'you can only create user keys' } } } : undefined
    renderKeys('/keys/new')
    await createKey()
    expect(await screen.findByRole('alert')).toHaveTextContent('you can only create user keys')
    expect(nameBox()).toHaveValue('New Key')
    expect(screen.queryByRole('heading', { name: /key created/i })).not.toBeInTheDocument()
  })
})

// ---------------------------------------------------------------------------
// Expiry
// ---------------------------------------------------------------------------

describe('changing the expiry', () => {
  const ALL = ['Keep current', '30 days from now', '90 days from now', '1 year from now']

  it.each([
    ['member', MEMBER, 100, ALL.slice(0, 3)],
    ['member', MEMBER, 10, ALL.slice(0, 1)],
    ['team admin', TEAM_ADMIN, 45, ALL.slice(0, 2)],
    ['org admin', ORG_ADMIN, 10, ALL],
  ])('offers a %s with %i days left only what the API accepts', async (_role, me, days, expected) => {
    serve({ me, keys: [makeKey({ expires_at: inDays(days), user_id: me.id })] })
    renderKeys('/keys/key-1')
    await keyPage()
    expect(screen.getByText(new Date(Date.parse(inDays(days))).toLocaleDateString(), { exact: false })).toBeInTheDocument()
    expect(await optionsOf(/expires at/i)).toEqual(expected)
  })

  it('offers no Never for a key without an expiry either, where keeping covers it', async () => {
    serve()
    renderKeys('/keys/key-1')
    await keyPage()
    expect(await optionsOf(/expires at/i)).toEqual(['Keep current (never)', ...ALL.slice(1)])
  })

  it('sends the new date, and nothing for a kept one', async () => {
    const server = serve({ keys: [makeKey({ expires_at: inDays(100) })] })
    renderKeys('/keys/key-1')
    await keyPage()
    await userEvent.type(nameBox(), '!')
    await userEvent.click(button('Save Changes'))
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(1))
    expect(server.sent('PATCH')[0].body).toEqual({ name: 'Prod Key!' })

    await chooseOption(/expires at/i, /30 days/i)
    await userEvent.click(button('Save Changes'))
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(2))
    const body = server.sent('PATCH')[1].body as { expires_at: string }
    expect(Object.keys(body)).toEqual(['expires_at'])
    expect(Math.abs(Date.parse(body.expires_at) - Date.parse(inDays(30)))).toBeLessThan(60_000)
  })

  it('refuses a choice that has become an extension meanwhile', async () => {
    const server = serve({ keys: [makeKey({ expires_at: inDays(100) })] })
    const { queryClient } = renderKeys('/keys/key-1')
    await keyPage()
    await chooseOption(/expires at/i, /90 days/i)
    server.keys = [makeKey({ expires_at: inDays(20) })]
    await queryClient.refetchQueries({ queryKey: ['api-keys'] })
    await flush()
    await userEvent.click(button('Save Changes'))
    expect(screen.getByText(/only an administrator can extend/i)).toBeInTheDocument()
    expect(server.sent('PATCH')).toHaveLength(0)
  })
})

// ---------------------------------------------------------------------------
// Model access on the key page
// ---------------------------------------------------------------------------

describe('model access of a key', () => {
  async function open(access: string[], setup: (server: FakeServer) => void = () => {}) {
    const server = serve({ me: ORG_ADMIN, access: { 'key-1': access } })
    setup(server)
    const view = renderKeys('/keys/key-1')
    await keyPage()
    await screen.findByRole('checkbox', { name: /gpt-test/i })
    return { server, ...view }
  }
  const box = (name: RegExp) => screen.getByRole('checkbox', { name })

  it('asks before the last model is removed, which allows all models', async () => {
    const { server } = await open(['gpt-test'])
    await userEvent.click(box(/gpt-test/i))
    await userEvent.click(button('Save Changes'))
    expect(screen.getByRole('heading', { name: /allow all models/i })).toBeInTheDocument()
    await userEvent.click(button('Cancel'))
    expect(server.sent('PUT')).toHaveLength(0)

    await userEvent.click(button('Save Changes'))
    await userEvent.click(button('Allow all models'))
    await waitFor(() => expect(server.sent('PUT')).toHaveLength(1))
    expect(server.sent('PUT')[0].body).toEqual({ models: [] })
    expect(server.sent('PATCH')).toHaveLength(0)
  })

  it('takes a change made elsewhere once a touched list is back to the stored one', async () => {
    const { server, queryClient } = await open(['gpt-test'])
    await userEvent.click(box(/llama-test/i))
    await userEvent.click(box(/llama-test/i))
    server.access['key-1'] = ['llama-test']
    await queryClient.refetchQueries({ queryKey: ['api-keys'] })
    await waitFor(() => expect(box(/llama-test/i)).toBeChecked())
    expect(box(/gpt-test/i)).not.toBeChecked()
    expect(queryButton('Save Changes')).not.toBeInTheDocument()
  })

  it('keeps and shows a stored entry that is not among the caller’s models', async () => {
    const { server } = await open(['retired-model'])
    expect(box(/retired-model/i)).toBeChecked()
    await userEvent.click(box(/gpt-test/i))
    await userEvent.click(button('Save Changes'))
    await waitFor(() => expect(server.sent('PUT')).toHaveLength(1))
    expect(server.sent('PUT')[0].body).toEqual({ models: ['retired-model', 'gpt-test'] })
    await waitFor(() => expect(queryButton('Save Changes')).not.toBeInTheDocument())
  })

  it.each([
    ['PUT', /model access was not saved.*refused.*other changes were saved/i],
    ['PATCH', /key was not saved.*refused.*model access change was saved/i],
  ])('says what was saved when the %s is refused, and keeps the rest unsaved', async (method, message) => {
    const { server } = await open(['gpt-test'], (s) => {
      s.intercept = (r) => (r.method === method ? { status: 403, body: { error: { message: 'refused' } } } : undefined)
    })
    await userEvent.type(nameBox(), '!')
    await userEvent.click(box(/llama-test/i))
    await userEvent.click(button('Save Changes'))
    expect(await screen.findByRole('alert')).toHaveTextContent(message)
    expect(screen.queryByText('API key updated')).not.toBeInTheDocument()
    expect(screen.getByText('Unsaved changes (1)')).toBeInTheDocument()
    expect(server.sent('PUT')).toHaveLength(1)
    expect(server.sent('PATCH')).toHaveLength(1)
  })

  it('shows a load failure with a retry and still lets the key be renamed', async () => {
    const server = serve({ me: ORG_ADMIN })
    server.intercept = (r) =>
      r.path.endsWith('/model-access') && server.requests.filter((x) => x.path === r.path).length === 1
        ? { status: 500, body: {} }
        : undefined
    renderKeys('/keys/key-1')
    await keyPage()
    expect(await screen.findByText('Failed to load the model access.')).toBeInTheDocument()
    await userEvent.type(nameBox(), '!')
    expect(screen.getByText('Unsaved changes (1)')).toBeInTheDocument()
    await userEvent.click(button('Retry'))
    expect(await screen.findByRole('checkbox', { name: /gpt-test/i })).toBeInTheDocument()
  })
})

// ---------------------------------------------------------------------------
// Unsaved changes
// ---------------------------------------------------------------------------

describe('unsaved changes', () => {
  it.each([
    ['/keys/new', () => createForm()],
    ['/keys/key-1', () => keyPage()],
  ])('are asked about on %s', async (path, ready) => {
    serve()
    const { router } = renderKeys(path)
    await ready()
    await userEvent.type(nameBox(), 'x')
    await router.navigate('/elsewhere')
    await screen.findByRole('heading', { name: /discard changes/i })
    await userEvent.click(within(dialog(/discard changes/i)).getByRole('button', { name: 'Cancel' }))
    expect(router.state.location.pathname).toBe(path)
  })

  it('are gone after a save or a discard', async () => {
    serve()
    const { router } = renderKeys('/keys/key-1')
    await keyPage()
    await userEvent.type(nameBox(), 'x')
    await userEvent.click(button('Discard'))
    expect(nameBox()).toHaveValue('Prod Key')
    await userEvent.type(nameBox(), 'y')
    await userEvent.click(button('Save Changes'))
    expect(await screen.findByText('API key updated')).toBeInTheDocument()
    await router.navigate('/elsewhere')
    expect(await screen.findByText('elsewhere')).toBeInTheDocument()
  })
})

// ---------------------------------------------------------------------------
// Missing and refused keys
// ---------------------------------------------------------------------------

describe('a key that cannot be read', () => {
  it.each([
    [404, /api key not found/i],
    [403, /do not have permission/i],
  ])('says so for %i', async (status, message) => {
    const server = serve()
    server.intercept = (r) => (r.path === '/orgs/org-1/keys/key-1' ? { status, body: {} } : undefined)
    renderKeys('/keys/key-1')
    expect(await screen.findByText(message)).toBeInTheDocument()
    expect(screen.queryByRole('textbox')).not.toBeInTheDocument()
  })

  it('offers a retry for other failures', async () => {
    const server = serve()
    server.intercept = (r) =>
      r.path === '/orgs/org-1/keys/key-1' && server.requests.filter((x) => x.path === r.path).length === 1
        ? { status: 500, body: {} }
        : undefined
    renderKeys('/keys/key-1')
    await userEvent.click(await screen.findByRole('button', { name: 'Retry' }))
    await keyPage()
  })

  it('takes no other answer for a key', async () => {
    const server = serve()
    server.intercept = (r) => (r.path.startsWith('/orgs/org-1/keys/') ? { body: { data: [] } } : undefined)
    renderKeys('/keys/..%2Fteams')
    expect(await screen.findByText(/api key not found/i)).toBeInTheDocument()
    expect(server.requests.map((r) => r.path)).toContain('/orgs/org-1/keys/..%2Fteams')
  })

  it.each([
    [404, /revoked or is no longer visible/i],
    [403, /no longer have permission/i],
  ])('keeps the error of the read after a save answered with %i', async (status, message) => {
    const server = serve()
    server.intercept = (r) =>
      r.method === 'GET' && r.path === '/orgs/org-1/keys/key-1' && server.sent('PATCH').length > 0
        ? { status, body: {} }
        : undefined
    renderKeys('/keys/key-1')
    await keyPage()
    await userEvent.type(nameBox(), '!')
    await userEvent.click(button('Save Changes'))
    expect(await screen.findByText(message)).toBeInTheDocument()
    expect(nameBox()).toBeDisabled()
  })
})
