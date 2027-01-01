/** The allowlist tabs for callers who may not read the model registry. */
import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactElement } from 'react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useUpdateModel } from '../hooks/useModels'
import { ToastProvider } from '../hooks/useToast'
import { LOCAL_STORAGE_KEY, SESSION_EXPIRY_KEY } from '../lib/constants'
import ModelsAccessTab from './ModelsAccessTab'
import TeamModelsTab from './TeamModelsTab'

const ORG = '/orgs/org-1/model-access'
const TEAM = '/orgs/org-1/teams/t1/model-access'
const OTHER_TEAM = '/orgs/org-1/teams/t2/model-access'

const option = (name: string, isPattern = false) => ({ name, provider: 'openai', is_pattern: isPattern })

const orgAdmin = { id: 'u1', role: 'org_admin', is_system_admin: false, teams: [] as object[] }
const teamAdmin = {
  id: 'u2',
  role: 'member',
  is_system_admin: false,
  teams: ['t1', 't2'].map((id) => ({ team_id: id, name: id, role: 'team_admin' })),
}
let caller: object = orgAdmin

/** Offered models by allowlist path. */
let offered: Record<string, ReturnType<typeof option>[]> = {}
/** Allowlists by path. A save replaces one. */
let stored: Record<string, string[]> = {}
let failing = ''
let refused = ''

interface Request {
  method: string
  path: string
  body?: unknown
}
let requests: Request[] = []

beforeEach(() => {
  caller = orgAdmin
  offered = {
    [ORG]: [option('model-one'), option('team-*', true)],
    [TEAM]: [option('model-one'), option('team-*', true)],
    [OTHER_TEAM]: [option('model-one'), option('team-*', true)],
  }
  stored = {}
  failing = ''
  refused = ''
  requests = []
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_invented')
  localStorage.setItem(SESSION_EXPIRY_KEY, '2099-01-01T00:00:00Z')
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init?: RequestInit) => {
      const path = input.replace('/api/v1', '').split('?')[0]
      const method = init?.method ?? 'GET'
      const sent = method === 'PUT' ? (JSON.parse(init?.body as string) as { models: string[] }) : undefined
      requests.push({ method, path, body: sent })
      let status = 200
      let body: unknown = {}
      const list = path.replace(/\/options$/, '')
      if (sent) {
        // Like the server: a name that is not offered is refused.
        const unknown = sent.models.find((name) => !offered[path].some((o) => o.name === name))
        if (unknown) {
          status = 400
          body = { error: { message: `unknown model ${unknown}` } }
        } else {
          stored[path] = sent.models
          body = sent
        }
      } else if (path === refused) {
        status = 403
        body = { error: { message: 'insufficient permissions' } }
      } else if (path === failing) {
        status = 500
        body = { error: { message: 'no answer' } }
      } else if (path === '/me') {
        body = { ...caller, org_id: 'org-1' }
      } else if (path === '/models' || path.startsWith('/models/')) {
        status = 403
        body = { error: { message: 'insufficient permissions' } }
      } else if (path.endsWith('/options')) {
        body = { models: offered[list] }
      } else if (path.endsWith('/model-access')) {
        body = { models: stored[path] ?? [] }
      }
      return { ok: status < 400, status, statusText: String(status), json: () => Promise.resolve(body) }
    }),
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

function show(element: ReactElement, path: string, url: string) {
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

const showOrg = () => show(<ModelsAccessTab />, '/org/models', '/org/models')
const showTeam = () => show(<TeamModelsTab />, '/teams/:teamId/models', '/teams/t1/models')

const box = (name: string | RegExp) => screen.findByRole('checkbox', { name })
const saveButton = () => screen.getByRole('button', { name: 'Save Changes' })
const puts = () => requests.filter((r) => r.method === 'PUT')
const card = (label: string) => screen.getByText(label).parentElement

describe.each([
  ['organization tab, as organization admin', orgAdmin, showOrg, ORG],
  ['team tab, as organization admin', orgAdmin, showTeam, TEAM],
  ['team tab, as team admin', teamAdmin, showTeam, TEAM],
])('%s', (_, who, open, path) => {
  beforeEach(() => (caller = who))

  it('lists the offered models without reading the model registry', async () => {
    open()
    expect(await box(/model-one/)).toBeEnabled()
    expect(await box(/team-\*.*pattern/)).toBeInTheDocument()
    expect(screen.queryByText('Not available')).not.toBeInTheDocument()
    expect(card('Available Models')).toHaveTextContent(/^2Available Models$/)
    expect(requests.some((r) => r.path === `${path}/options`)).toBe(true)
    expect(requests.some((r) => r.path.startsWith('/models'))).toBe(false)
  })

  it('lets a stored name that is not offered be unchecked and saved', async () => {
    stored[path] = ['gone-model', 'model-one']
    open()
    const gone = await box(/gone-model.*Not available/)
    expect(gone).toBeChecked()
    // A name that is not offered counts too.
    expect(card('Allowed Models')).toHaveTextContent(/^2Allowed Models$/)

    await userEvent.click(gone)
    // The row stays until the change is saved.
    expect(gone).not.toBeChecked()
    await userEvent.click(saveButton())

    await vi.waitFor(() => expect(screen.queryByText('gone-model')).not.toBeInTheDocument())
    expect(puts().map((r) => r.body)).toEqual([{ models: ['model-one'] }])
  })

  it('shows stored names when nothing is offered', async () => {
    offered[path] = []
    stored[path] = ['gone-*']
    open()
    expect(await box(/gone-\*.*pattern.*Not available/)).toBeChecked()
    expect(screen.queryByText('No models configured.')).not.toBeInTheDocument()
    expect(card('Allowed Models')).toHaveTextContent(/^1Allowed Models$/)
  })

  it('says that the models could not be loaded, and loads them on retry', async () => {
    failing = `${path}/options`
    stored[path] = ['model-one']
    open()
    expect(await screen.findByText('Failed to load the models.')).toBeInTheDocument()
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument()
    expect(screen.queryByText('Not available')).not.toBeInTheDocument()
    expect(saveButton()).toBeDisabled()

    failing = ''
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await box(/model-one/)).toBeChecked()
  })

  const level =
    path === ORG ? 'organization can use every model' : 'team can use every model its organization allows'
  const savedBox = path === ORG ? /^All models are accessible\./ : /^All org-accessible models are available/
  const unsavedBox = path === ORG ? /^After saving, all models will be/ : /^After saving, all org-accessible models will be/

  async function emptyStoredList() {
    stored[path] = ['model-one']
    const shown = open()
    await userEvent.click(await box(/model-one/))
    await userEvent.click(saveButton())
    return shown
  }

  it('asks before a save that empties the list, and sends it once confirmed', async () => {
    await emptyStoredList()
    const dialog = screen.getByRole('dialog', { name: 'Allow all models?' })
    expect(dialog).toHaveTextContent(`The list is empty, so this ${level}, including models added later.`)
    expect(puts()).toHaveLength(0)

    await userEvent.click(within(dialog).getByRole('button', { name: 'Allow all' }))

    await vi.waitFor(() => expect(puts().map((r) => r.body)).toEqual([{ models: [] }]))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(await screen.findByText(savedBox)).toBeInTheDocument()
  })

  it('keeps the unsaved selection when the confirmation is cancelled', async () => {
    await emptyStoredList()
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(await box(/model-one/)).not.toBeChecked()
    expect(saveButton()).toBeEnabled()
    expect(puts()).toHaveLength(0)
  })

  it('says that lifting the restriction applies only after saving', async () => {
    stored[path] = ['model-one']
    open()
    await userEvent.click(await box(/model-one/))
    expect(screen.getByText(unsavedBox)).toBeInTheDocument()
    expect(screen.queryByText(savedBox)).not.toBeInTheDocument()
  })

  it('saves a list that was already empty without asking', async () => {
    open()
    await userEvent.click(await box(/model-one/))
    await userEvent.click(await box(/model-one/))
    expect(screen.getByText(savedBox)).toBeInTheDocument()
    await userEvent.click(saveButton())
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await vi.waitFor(() => expect(puts()).toHaveLength(1))
  })

  it('reads the offered models and the usable models again after a save', async () => {
    const { client } = open()
    await userEvent.click(await box(/model-one/))
    client.setQueryData(['available-models'], { models: [] })
    const reads = () => requests.filter((r) => r.path === `${path}/options`).length
    const before = reads()
    await userEvent.click(saveButton())
    await vi.waitFor(() => expect(reads()).toBe(before + 1))
    expect(client.getQueryState(['available-models'])?.isInvalidated).toBe(true)
  })

  it('offers no retry after a refusal', async () => {
    refused = `${path}/options`
    open()
    expect(await screen.findByText('You are not allowed to read the list of models.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument()
  })
})

describe('another team', () => {
  it('is shown with its own list, without the unsaved changes of the one before', async () => {
    offered[OTHER_TEAM] = [option('model-two')]
    stored[TEAM] = ['gone-model']
    const { router } = showTeam()
    await userEvent.click(await box(/model-one/))

    await act(() => router.navigate('/teams/t2/models'))

    expect(await box(/model-two/)).not.toBeChecked()
    expect(screen.queryByText('model-one')).not.toBeInTheDocument()
    expect(screen.queryByText('gone-model')).not.toBeInTheDocument()
    expect(saveButton()).toBeDisabled()
    await userEvent.click(await box(/model-two/))
    await userEvent.click(saveButton())
    await vi.waitFor(() => expect(puts()).toHaveLength(1))
    expect(puts()[0]).toMatchObject({ path: OTHER_TEAM, body: { models: ['model-two'] } })
  })
})

describe('refreshing the offered models', () => {
  const teamKey = ['model-options', 'team', 'org-1', 't1']

  it('follows a saved organization list', async () => {
    const { client } = showOrg()
    client.setQueryData(teamKey, { models: [] })
    await userEvent.click(await box(/model-one/))
    await userEvent.click(saveButton())
    await vi.waitFor(() => expect(client.getQueryState(teamKey)?.isInvalidated).toBe(true))
  })

  it('follows a changed model', async () => {
    const client = new QueryClient()
    client.setQueryData(teamKey, { models: [] })
    let update: ReturnType<typeof useUpdateModel> | undefined
    function Probe() {
      update = useUpdateModel()
      return null
    }
    render(
      <QueryClientProvider client={client}>
        <Probe />
      </QueryClientProvider>,
    )
    vi.stubGlobal('fetch', vi.fn(async () => ({ ok: true, status: 200, json: () => Promise.resolve({}) })))
    await act(async () => {
      await update?.mutateAsync({ modelId: 'm1', params: {} })
    })
    expect(client.getQueryState(teamKey)?.isInvalidated).toBe(true)
  })
})
