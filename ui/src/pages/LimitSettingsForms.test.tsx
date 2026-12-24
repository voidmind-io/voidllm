import React from 'react'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { LOCAL_STORAGE_KEY } from '../lib/constants'
import { ToastProvider } from '../hooks/useToast'
import SettingsPage from './SettingsPage'
import OrgDetailSettingsTab from './OrgDetailSettingsTab'
import TeamSettingsTab from './TeamSettingsTab'

const LIMITS = {
  daily_token_limit: 100,
  monthly_token_limit: 200,
  daily_cost_limit: '25.00',
  monthly_cost_limit: '0.00',
  requests_per_minute: 10,
  tokens_per_minute: 30,
  requests_per_day: 50,
}

const ORG = {
  id: 'org-1',
  name: 'Acme',
  slug: 'acme',
  timezone: null,
  ...LIMITS,
  created_at: '2024-01-01T00:00:00Z',
  updated_at: '2024-01-01T00:00:00Z',
}

const TEAM = {
  id: 'team-1',
  org_id: 'org-1',
  name: 'Backend',
  slug: 'backend',
  member_count: 1,
  key_count: 0,
  ...LIMITS,
  created_at: '2024-01-01T00:00:00Z',
  updated_at: '2024-01-01T00:00:00Z',
}

const ME = {
  id: 'u1',
  email: 'a@example.com',
  display_name: 'A',
  role: 'org_admin',
  org_id: 'org-1',
  is_system_admin: false,
  currency: 'USD',
}

let patchBodies: Record<string, unknown>[] = []
let serverLimits: typeof LIMITS = { ...LIMITS }
let patchOverride: Partial<typeof LIMITS> = {}
/** When set, a PATCH is answered only once this resolves, with its status. */
let holdPatch: Promise<number> | null = null

function json(body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
  })
}

beforeEach(() => {
  patchBodies = []
  serverLimits = { ...LIMITS }
  patchOverride = {}
  holdPatch = null
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === 'PATCH') {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>
        patchBodies.push(body)
        if (holdPatch && (await holdPatch) !== 200) {
          return new Response(JSON.stringify({ error: { message: 'Server said no' } }), { status: 500 })
        }
        return json(url.includes('/teams/') ? { ...TEAM, ...serverLimits, ...body, ...patchOverride } : { ...ORG, ...serverLimits, ...body, ...patchOverride })
      }
      if (url.includes('/license')) return json({ edition: 'pro', valid: true, features: ['cost_reports'] })
      if (url.includes('/budgets/status')) {
        return json({ currency: 'USD', cost_enforced: true, unpriced_models: [], budgets: [], warnings: [] })
      }
      if (url.includes('/teams/')) return json({ ...TEAM, ...serverLimits })
      if (url.endsWith('/orgs/org-1')) return json({ ...ORG, ...serverLimits })
      return json(ME)
    }),
  )
})

function renderAt(ui: React.ReactElement, path: string, routePath: string) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const router = createMemoryRouter(
    [{ path: routePath, element: ui }, { path: '/elsewhere', element: <div>elsewhere</div> }],
    { initialEntries: [path] },
  )
  const utils = render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <RouterProvider router={router} />
      </ToastProvider>
    </QueryClientProvider>,
  )
  return { queryClient, router, ...utils }
}

const FORMS: { name: string; queryKey: unknown[]; entity: object; render: () => ReturnType<typeof renderAt> }[] = [
  { name: 'SettingsPage', queryKey: ['org', 'org-1'], entity: ORG, render: () => renderAt(<SettingsPage />, '/org/settings', '/org/settings') },
  {
    name: 'OrgDetailSettingsTab',
    queryKey: ['org', 'org-1'],
    entity: ORG,
    render: () => renderAt(<OrgDetailSettingsTab />, '/orgs/org-1/settings', '/orgs/:orgId/settings'),
  },
  {
    name: 'TeamSettingsTab',
    queryKey: ['teams', 'org-1', 'detail', 'team-1'],
    entity: TEAM,
    render: () => renderAt(<TeamSettingsTab />, '/teams/team-1/settings', '/teams/:teamId/settings'),
  },
]

describe.each(FORMS)('$name limit fields', ({ render: mount, queryKey, entity }) => {
  async function setup(waitForCostFields = true) {
    const { queryClient } = mount()
    const input = (await screen.findByLabelText('Daily Token Limit')) as HTMLInputElement
    const save = screen.getByRole('button', { name: /save changes/i })
    if (waitForCostFields) await waitFor(() => expect(screen.getByLabelText(/Daily Cost Limit/)).toBeEnabled())
    return { input, save, queryClient, user: userEvent.setup() }
  }

  it.each(['-5', 'abc', '1e6', '9007199254740992'])(
    'rejects %s with an inline error and disabled Save',
    async (bad) => {
      const { input, save, user } = await setup()
      await user.clear(input)
      await user.type(input, bad)
      expect(input).toHaveAttribute('aria-invalid', 'true')
      expect(input.closest('div')?.querySelector('p[id$="-error"]')).toBeInTheDocument()
      expect(save).toBeDisabled()
      expect(patchBodies).toHaveLength(0)
    },
  )

  it('treats an empty field as unlimited (0) and allows saving', async () => {
    const { input, save, user } = await setup()
    await user.clear(input)
    expect(input).not.toHaveAttribute('aria-invalid')
    expect(save).toBeEnabled()
    await user.click(save)
    await waitFor(() => expect(patchBodies).toHaveLength(1))
    expect(patchBodies[0]).toEqual({ daily_token_limit: 0 })
  })

  it('saves a valid number and sends only the changed field', async () => {
    const { input, save, user } = await setup()
    await user.clear(input)
    await user.type(input, '12345')
    expect(save).toBeEnabled()
    await user.click(save)
    await waitFor(() => expect(patchBodies).toHaveLength(1))
    expect(patchBodies[0]).toEqual({ daily_token_limit: 12345 })
  })

  it('shows the stored tokens per minute and sends only that field when changed', async () => {
    const { save, user } = await setup()
    const tpm = screen.getByLabelText('Tokens / minute')
    expect(tpm).toHaveValue('30')
    await user.clear(tpm)
    await user.type(tpm, '2500')
    expect(save).toBeEnabled()
    await user.click(save)
    await waitFor(() => expect(patchBodies).toHaveLength(1))
    expect(patchBodies[0]).toEqual({ tokens_per_minute: 2500 })
  })

  it.each(['-1', '1.5', 'abc'])('rejects %s for tokens per minute inline and disables Save', async (bad) => {
    const { save, user } = await setup()
    const tpm = screen.getByLabelText('Tokens / minute')
    await user.clear(tpm)
    await user.type(tpm, bad)
    expect(tpm).toHaveAttribute('aria-invalid', 'true')
    expect(save).toBeDisabled()
    expect(patchBodies).toHaveLength(0)
  })

  it('typing 0 into a field that is already 0 is not dirty and sends nothing', async () => {
    serverLimits = { ...LIMITS, daily_token_limit: 0 }
    const { input, save, user } = await setup()
    await user.clear(input)
    await user.type(input, '0')
    expect(input).not.toHaveAttribute('aria-invalid')
    expect(save).toBeDisabled()
    expect(patchBodies).toHaveLength(0)
  })

  it('does not overwrite a refetched limit when only the name changes', async () => {
    serverLimits = { ...LIMITS, daily_token_limit: 0 }
    const { queryClient, user } = await setup()
    const input = screen.getByLabelText('Daily Token Limit')
    expect(input).toHaveValue('0')
    queryClient.setQueryData(queryKey, { ...entity, ...LIMITS, daily_token_limit: 5000 })
    const name = screen.getByLabelText('Name')
    await user.clear(name)
    await user.type(name, 'Renamed')
    await user.click(screen.getByRole('button', { name: /save changes/i }))
    await waitFor(() => expect(patchBodies).toHaveLength(1))
    expect(patchBodies[0]).toEqual({ name: 'Renamed' })
  })

  it('shows stored cost limits normalized and treats 0.00 as unlimited (empty)', async () => {
    await setup()
    expect(screen.getByLabelText(/Daily Cost Limit/)).toHaveValue('25')
    expect(screen.getByLabelText(/Monthly Cost Limit/)).toHaveValue('')
  })

  it('sends only the changed cost field as a decimal string', async () => {
    const { save, user } = await setup()
    const monthly = screen.getByLabelText(/Monthly Cost Limit/)
    await user.type(monthly, '100,5')
    expect(save).toBeEnabled()
    await user.click(save)
    await waitFor(() => expect(patchBodies).toHaveLength(1))
    expect(patchBodies[0]).toEqual({ monthly_cost_limit: '100.5' })
  })

  it('sends "0" when a cost limit is cleared', async () => {
    const { save, user } = await setup()
    await user.clear(screen.getByLabelText(/Daily Cost Limit/))
    await user.click(save)
    await waitFor(() => expect(patchBodies).toHaveLength(1))
    expect(patchBodies[0]).toEqual({ daily_cost_limit: '0' })
  })

  it('keeps cost fields locked while the license is loading and never submits a draft', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string, init?: RequestInit) => {
        if (url.includes('/license')) return new Promise<Response>(() => {})
        if (init?.method === 'PATCH') {
          patchBodies.push(JSON.parse(String(init.body)) as Record<string, unknown>)
          return json(entity)
        }
        if (url.includes('/teams/')) return json({ ...TEAM, ...serverLimits })
        if (url.endsWith('/orgs/org-1')) return json({ ...ORG, ...serverLimits })
        return json(ME)
      }),
    )
    const { user } = await setup(false)
    const daily = screen.getByLabelText(/Daily Cost Limit/)
    expect(daily).toBeDisabled()
    await user.type(daily, '99')
    expect(daily).toHaveValue('25')
    const tokens = screen.getByLabelText('Daily Token Limit')
    await user.clear(tokens)
    await user.type(tokens, '7')
    await user.click(screen.getByRole('button', { name: /save changes/i }))
    await waitFor(() => expect(patchBodies).toHaveLength(1))
    expect(patchBodies[0]).toEqual({ daily_token_limit: 7 })
  })

  it('rejects an invalid cost amount inline and disables Save', async () => {
    const { save, user } = await setup()
    const daily = screen.getByLabelText(/Daily Cost Limit/)
    await user.clear(daily)
    await user.type(daily, '1,000.50')
    expect(daily).toHaveAttribute('aria-invalid', 'true')
    expect(save).toBeDisabled()
  })

  it('retyping the stored cost value is not dirty', async () => {
    const { save, user } = await setup()
    const daily = screen.getByLabelText(/Daily Cost Limit/)
    await user.clear(daily)
    await user.type(daily, '25.000')
    expect(save).toBeDisabled()
  })

  it('adopts the server-returned values after save and is not dirty', async () => {
    const { user } = await setup()
    const input = screen.getByLabelText('Daily Token Limit')
    await user.clear(input)
    await user.type(input, '12345')
    patchOverride = { daily_token_limit: 777 }
    await user.click(screen.getByRole('button', { name: /save changes/i }))
    await waitFor(() => expect(patchBodies).toHaveLength(1))
    expect(patchBodies[0]).toEqual({ daily_token_limit: 12345 })
    await waitFor(() => expect(input).toHaveValue('777'))
    expect(screen.getByRole('button', { name: /save changes/i })).toBeDisabled()
  })
})

describe.each(FORMS)('$name unsaved changes', ({ render: mount }) => {
  const QUESTION = { name: 'Discard changes?' }
  const WAITING = { name: 'Saving changes' }

  beforeEach(() => localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_x'))
  afterEach(() => {
    onlineManager.setOnline(true)
    localStorage.clear()
  })

  async function setup() {
    const utils = mount()
    await screen.findByLabelText('Name')
    await waitFor(() => expect(screen.getByLabelText(/Daily Cost Limit/)).toBeEnabled())
    const user = userEvent.setup()
    const leave = () => act(async () => void (await utils.router.navigate('/elsewhere')))
    return { ...utils, user, leave }
  }

  /** Edits the name, saves with the PATCH left open and tries to leave. */
  async function leaveWhileSaving() {
    const utils = await setup()
    let answer: (status: number) => void = () => {}
    holdPatch = new Promise((resolve) => (answer = resolve))
    await utils.user.type(screen.getByLabelText('Name'), ' v2')
    await utils.user.click(screen.getByRole('button', { name: /save changes/i }))
    await waitFor(() => expect(patchBodies).toHaveLength(1))
    await utils.leave()
    expect(screen.getByRole('dialog', WAITING)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Discard changes' })).not.toBeInTheDocument()
    return { ...utils, answer: (status: number) => act(async () => answer(status)) }
  }

  it('asks before leaving with an edited field', async () => {
    const { user, leave } = await setup()
    await user.type(screen.getByLabelText('Name'), ' v2')
    await leave()
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect((screen.getByLabelText('Name') as HTMLInputElement).value).toMatch(/ v2$/)
  })

  it('does not ask after a successful save', async () => {
    const { user, leave } = await setup()
    await user.type(screen.getByLabelText('Name'), ' v2')
    await user.click(screen.getByRole('button', { name: /save changes/i }))
    await screen.findByText(/settings saved/i)
    await leave()
    expect(screen.getByText('elsewhere')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('waits for a running save and goes on when it succeeds', async () => {
    const { answer } = await leaveWhileSaving()
    await answer(200)
    expect(await screen.findByText('elsewhere')).toBeInTheDocument()
    expect(screen.getByText(/settings saved/i)).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('stays, shows the error and asks again when the running save fails', async () => {
    const { answer } = await leaveWhileSaving()
    await answer(500)
    expect(await screen.findByRole('dialog', QUESTION)).toBeInTheDocument()
    expect(screen.getByText('Server said no')).toBeInTheDocument()
    expect(screen.queryByText('elsewhere')).not.toBeInTheDocument()
    expect((screen.getByLabelText('Name') as HTMLInputElement).value).toMatch(/ v2$/)
  })

  it('fails a save made offline instead of waiting for the network', async () => {
    const { user, leave } = await setup()
    await user.type(screen.getByLabelText('Name'), ' v2')
    onlineManager.setOnline(false)
    vi.mocked(fetch).mockRejectedValue(new TypeError('Failed to fetch'))
    await user.click(screen.getByRole('button', { name: /save changes/i }))
    expect(await screen.findByText('Failed to fetch')).toBeInTheDocument()
    await leave()
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
  })

  it('keeps asking when a license refresh discards the only edit', async () => {
    const { user, leave, queryClient } = await setup()
    const cost = screen.getByLabelText(/Daily Cost Limit/)
    await user.clear(cost)
    await user.type(cost, '30')
    await leave()
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    await act(async () => {
      queryClient.setQueryData(['license'], { edition: 'community', valid: true, features: [] })
    })
    await waitFor(() => expect(screen.getByRole('button', { name: /save changes/i })).toBeDisabled())
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    expect(screen.queryByText('elsewhere')).not.toBeInTheDocument()
  })
})
