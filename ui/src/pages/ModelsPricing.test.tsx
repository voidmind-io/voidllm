import React from 'react'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { ToastProvider } from '../hooks/useToast'
import ModelsPage from './ModelsPage'

interface Model {
  id: string
  name: string
  type: string
  provider: string
  base_url: string
  max_context_tokens: number
  input_price_per_1m: number
  output_price_per_1m: number
  cached_input_price_per_1m?: number
  cache_write_price_per_1m?: number
  is_active: boolean
  source: string
  aliases: string[]
  created_at: string
  updated_at: string
}

function makeModel(o: Partial<Model> = {}): Model {
  return {
    id: 'm1',
    name: 'gpt-4o',
    type: 'chat',
    provider: 'openai',
    base_url: 'https://api.openai.com/v1',
    max_context_tokens: 0,
    input_price_per_1m: 0,
    output_price_per_1m: 0,
    is_active: true,
    source: 'api',
    aliases: [],
    created_at: '2024-01-01T00:00:00Z',
    updated_at: '2024-01-01T00:00:00Z',
    ...o,
  }
}

const LIST = {
  input_price_per_1m: 2.5,
  output_price_per_1m: 10,
  cached_input_price_per_1m: 1.25,
  cache_write_price_per_1m: 0,
}

interface Setup {
  models: Model[]
  admin?: boolean
  currency?: string
  lookup?: { status: number; body: unknown }
  suggestions?: unknown[]
  patchStatus?: Record<string, number>
}

function install(s: Setup) {
  const calls: { method: string; url: string; body: string }[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      calls.push({ method, url, body: typeof init?.body === 'string' ? init.body : '' })
      const reply = (status: number, body: unknown) => ({
        ok: status < 400,
        status,
        statusText: status < 400 ? 'OK' : 'error',
        json: () => Promise.resolve(body),
      })
      if (url.includes('/pricing/catalog/lookup')) {
        const l = s.lookup ?? { status: 404, body: { error: { message: 'no match' } } }
        return reply(l.status, l.body)
      }
      if (url.includes('/pricing/suggestions')) {
        return reply(200, { data: s.suggestions ?? [], source: 'models.dev', snapshot_date: '2026-11-30' })
      }
      if (url.includes('/pricing/catalog/info')) {
        return reply(200, { source: 'models.dev', license: 'MIT', snapshot_date: '2026-11-30', refresh_enabled: true, entries: 10 })
      }
      if (url.includes('/api/v1/me')) {
        return reply(200, { id: 'u', email: 'a@b.c', display_name: 'A', role: 'system_admin', is_system_admin: s.admin ?? true, currency: s.currency ?? 'USD' })
      }
      if (url.includes('/models/health')) return reply(200, { models: [] })
      if (url.includes('/api/v1/license')) {
        return reply(200, { edition: 'community', valid: true, features: [], max_orgs: 1, max_teams: 3 })
      }
      if (method === 'PATCH' && url.includes('/api/v1/models/')) {
        const id = url.split('/api/v1/models/')[1]
        const status = s.patchStatus?.[id] ?? 200
        return reply(status, status < 400 ? makeModel({ id }) : { error: { message: 'boom' } })
      }
      if (url.includes('/api/v1/models')) return reply(200, { data: s.models, has_more: false })
      return reply(200, {})
    }),
  )
  return calls
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(<ModelsPage />, {
    wrapper: ({ children }: { children: React.ReactNode }) => (
      <QueryClientProvider client={client}>
        <ToastProvider>{children}</ToastProvider>
      </QueryClientProvider>
    ),
  })
}

const MATCH = { model_id: 'openai/gpt-4o', canonical_id: 'gpt-4o', ...LIST }
const LOOKUP_OK = { status: 200, body: { match: MATCH, source: 'models.dev', snapshot_date: '2026-11-30' } }

async function openCreate() {
  await screen.findByText('gpt-4o')
  await userEvent.click(screen.getAllByRole('button', { name: /add model/i })[0])
  return screen.getByRole('dialog')
}

async function openEdit(name: string) {
  const row = (await screen.findByText(name)).closest('tr')
  if (!row) throw new Error('row not found')
  await userEvent.click(within(row).getByTitle('Edit model'))
  return screen.getByRole('dialog')
}

function lookupCalls(calls: { url: string }[]) {
  return calls.filter((c) => c.url.includes('/pricing/catalog/lookup'))
}

vi.setConfig({ testTimeout: 20000 })

describe('list price hint in dialogs', () => {
  beforeEach(() => vi.restoreAllMocks())

  it('create: shows list price, Apply fills the four fields', async () => {
    install({ models: [makeModel()], lookup: LOOKUP_OK })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'gpt-4o')
    const hint = await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    expect(hint).toHaveTextContent('List price (models.dev, 2026-11-30)')
    expect(hint).toHaveTextContent('in $2.5')
    expect(hint).toHaveTextContent('out $10')
    expect(hint).toHaveTextContent('cache read $1.25')
    expect(hint).not.toHaveTextContent('cache write')
    expect(within(dialog).getByLabelText(/^input price/i)).toHaveValue(null)
    await userEvent.click(within(hint).getByRole('button', { name: /apply/i }))
    expect(within(dialog).getByLabelText(/^input price/i)).toHaveValue(2.5)
    expect(within(dialog).getByLabelText(/^output price/i)).toHaveValue(10)
    expect(within(dialog).getByLabelText(/cached input price/i)).toHaveValue(1.25)
    expect(within(dialog).getByLabelText(/cache write price/i)).toHaveValue(null)
  })

  it('create: no lookup for vllm', async () => {
    const calls = install({ models: [makeModel()], lookup: LOOKUP_OK })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'llama')
    await userEvent.click(within(dialog).getByRole('combobox', { name: /provider/i }))
    await userEvent.click(await screen.findByRole('option', { name: /vllm/i }))
    await new Promise((r) => setTimeout(r, 700))
    expect(lookupCalls(calls).every((c) => !c.url.includes('provider=vllm'))).toBe(true)
    expect(within(dialog).queryByTestId('price-list-hint')).toBeNull()
  })

  it('shows an approximate note', async () => {
    install({
      models: [makeModel()],
      lookup: { status: 200, body: { match: { ...MATCH, canonical_id: 'gpt-4o-2024', approximate: true }, source: 'models.dev', snapshot_date: '2026-11-30' } },
    })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'gpt-4o')
    const hint = await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    expect(hint).toHaveTextContent(/approximate match/i)
  })

  it('edit: shows differs line when stored prices differ, Apply fills fields', async () => {
    install({
      models: [makeModel({ input_price_per_1m: 1, output_price_per_1m: 2 })],
      lookup: LOOKUP_OK,
    })
    renderPage()
    const dialog = await openEdit('gpt-4o')
    const hint = await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    expect(hint).toHaveTextContent('List price differs')
    await userEvent.click(within(hint).getByRole('button', { name: /apply/i }))
    expect(within(dialog).getByLabelText(/^input price/i)).toHaveValue(2.5)
    await waitFor(() => expect(within(dialog).queryByTestId('price-list-hint')).toBeNull())
  })

  it('edit: no hint when stored prices equal the list price', async () => {
    const calls = install({
      models: [makeModel({ input_price_per_1m: 2.5, output_price_per_1m: 10, cached_input_price_per_1m: 1.25 })],
      lookup: LOOKUP_OK,
    })
    renderPage()
    const dialog = await openEdit('gpt-4o')
    await waitFor(() => expect(lookupCalls(calls).length).toBeGreaterThan(0), { timeout: 6000 })
    expect(within(dialog).queryByTestId('price-list-hint')).toBeNull()
  })
})

const SUGGESTIONS = [
  { model_id: 'm1', model_name: 'gpt-4o', provider: 'openai', reason: 'unpriced', read_only: false, current: { input_price_per_1m: 0, output_price_per_1m: 0 }, list: { ...LIST, approximate: true } },
  { model_id: 'm2', model_name: 'claude-x', provider: 'anthropic', reason: 'unpriced', read_only: true, current: { input_price_per_1m: 0, output_price_per_1m: 0 }, list: { ...LIST } },
  { model_id: 'm3', model_name: 'gpt-mini', provider: 'openai', reason: 'differs', read_only: false, current: { input_price_per_1m: 1, output_price_per_1m: 1 }, list: { ...LIST } },
]

const BULK_MODELS = [
  makeModel({ id: 'm1', name: 'gpt-4o' }),
  makeModel({ id: 'm2', name: 'claude-x', provider: 'anthropic', source: 'yaml' }),
  makeModel({ id: 'm3', name: 'gpt-mini', input_price_per_1m: 1, output_price_per_1m: 1 }),
  makeModel({ id: 'm4', name: 'no-list', provider: 'vllm' }),
]

describe('currency warning', () => {
  beforeEach(() => vi.restoreAllMocks())

  it('hint warns when instance currency is not USD', async () => {
    install({ models: [makeModel()], lookup: LOOKUP_OK, currency: 'EUR' })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'gpt-4o')
    const hint = await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    expect(hint).toHaveTextContent('List prices are in USD; your instance uses EUR. Convert before applying.')
  })

  it('hint has no warning for USD', async () => {
    install({ models: [makeModel()], lookup: LOOKUP_OK })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'gpt-4o')
    const hint = await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    expect(hint).not.toHaveTextContent(/List prices are in USD/)
  })

  it('review dialog disables Apply until the USD confirmation is ticked', async () => {
    const calls = install({ models: BULK_MODELS, suggestions: SUGGESTIONS, currency: 'EUR' })
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: /^review$/i }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText(/your instance uses EUR/)).toBeInTheDocument()
    const apply = within(dialog).getByRole('button', { name: /apply selected/i })
    expect(apply).toBeDisabled()
    await userEvent.click(within(dialog).getByLabelText(/I converted \/ apply USD values anyway/))
    expect(apply).toBeEnabled()
    await userEvent.click(apply)
    await waitFor(() => expect(calls.filter((c) => c.method === 'PATCH').length).toBeGreaterThan(0))
  })
})

describe('bulk list price suggestions', () => {
  beforeEach(() => vi.restoreAllMocks())

  it('shows list hint on unpriced models with a suggestion and banner counts', async () => {
    install({ models: BULK_MODELS, suggestions: SUGGESTIONS })
    renderPage()
    await screen.findByText('gpt-4o')
    const banner = await screen.findByRole('status')
    expect(banner).toHaveTextContent('3 models have no price; list prices are available for 2 of them')
    expect(banner).toHaveTextContent('1 model differs from the current list price')
    expect(screen.getAllByRole('img', { name: 'List price available' })).toHaveLength(2)
  })

  it('shows no banner for non system admins', async () => {
    const calls = install({ models: BULK_MODELS, suggestions: SUGGESTIONS, admin: false })
    renderPage()
    await screen.findByText('gpt-4o')
    await new Promise((r) => setTimeout(r, 50))
    expect(screen.queryByRole('button', { name: /^review$/i })).toBeNull()
    expect(calls.some((c) => c.url.includes('/pricing/suggestions'))).toBe(false)
  })

  it('applies only selected, skips read-only, reports errors', async () => {
    const calls = install({ models: BULK_MODELS, suggestions: SUGGESTIONS, patchStatus: { m3: 500 } })
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: /^review$/i }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('defined in config file')).toBeInTheDocument()
    expect(within(dialog).getByText('approximate')).toBeInTheDocument()
    expect(within(dialog).getByLabelText('Select claude-x')).toBeDisabled()
    expect(within(dialog).getByText(/Prices from models.dev \(MIT\), snapshot 2026-11-30; automatic refresh on/)).toBeInTheDocument()

    await userEvent.click(within(dialog).getByRole('button', { name: /apply selected \(2\)/i }))

    await waitFor(() => expect(within(dialog).getByRole('alert')).toHaveTextContent('boom'))
    const patches = calls.filter((c) => c.method === 'PATCH')
    expect(patches.map((p) => p.url).sort()).toEqual(['/api/v1/models/m1', '/api/v1/models/m3'])
    expect(JSON.parse(patches.find((p) => p.url.endsWith('/m1'))!.body)).toEqual({
      input_price_per_1m: 2.5,
      output_price_per_1m: 10,
      cached_input_price_per_1m: 1.25,
      cache_write_price_per_1m: 0,
    })
  })

  it('does not patch unchecked models', async () => {
    const calls = install({ models: BULK_MODELS, suggestions: SUGGESTIONS })
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: /^review$/i }))
    const dialog = screen.getByRole('dialog')
    await userEvent.click(within(dialog).getByLabelText('Select gpt-mini'))
    await userEvent.click(within(dialog).getByRole('button', { name: /apply selected \(1\)/i }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'PATCH')).toHaveLength(1))
    expect(calls.filter((c) => c.method === 'PATCH')[0].url).toBe('/api/v1/models/m1')
  })
})
