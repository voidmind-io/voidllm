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
  cache_write_price_per_1m: null,
}

interface Setup {
  models: Model[]
  admin?: boolean
  currency?: string
  lookup?: { status: number; body: unknown }
  suggestions?: unknown[]
  patchStatus?: Record<string, number>
  catalogModels?: { status: number; body: unknown }
  testConnection?: unknown
  testHold?: Promise<void>
  catalogHold?: { provider: string; promise: Promise<void> }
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
      if (url.includes('/pricing/catalog/models')) {
        if (s.catalogHold && url.includes(`provider=${s.catalogHold.provider}`)) {
          await s.catalogHold.promise
          return reply(200, { data: [], source: 'models.dev', snapshot_date: '2026-11-30' })
        }
        const c = s.catalogModels ?? { status: 200, body: { data: [], source: 'models.dev', snapshot_date: '2026-11-30' } }
        return reply(c.status, c.body)
      }
      if (url.includes('/models/test-connection')) {
        if (s.testHold) await s.testHold
        return reply(200, s.testConnection ?? { success: true, message: 'ok' })
      }
      if (url.includes('/pricing/catalog/lookup')) {
        const l = s.lookup ?? { status: 404, body: { error: { message: 'no match' } } }
        return reply(l.status, l.body)
      }
      if (url.includes('/pricing/suggestions')) {
        const data = (s.suggestions ?? []) as { reason: string }[]
        return reply(200, {
          data,
          unpriced_count: data.filter((d) => d.reason === 'unpriced').length,
          differs_count: data.filter((d) => d.reason === 'differs').length,
          source: 'models.dev',
          snapshot_date: '2026-11-30',
        })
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
  const dialog = screen.getByRole('dialog')
  // The dialog moves focus to its first control on the next frame; wait for it so typing is not interrupted.
  await waitFor(() => expect(dialog.contains(document.activeElement)).toBe(true))
  return dialog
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

  it('edit: a stored cache write price the list does not carry does not count as a difference', async () => {
    const calls = install({
      models: [makeModel({ input_price_per_1m: 2.5, output_price_per_1m: 10, cached_input_price_per_1m: 1.25, cache_write_price_per_1m: 3 })],
      lookup: LOOKUP_OK,
    })
    renderPage()
    const dialog = await openEdit('gpt-4o')
    await waitFor(() => expect(lookupCalls(calls).length).toBeGreaterThan(0), { timeout: 6000 })
    await new Promise((r) => setTimeout(r, 200))
    expect(within(dialog).queryByTestId('price-list-hint')).toBeNull()
  })

  it('create: shows n/a for an absent output price', async () => {
    install({
      models: [makeModel()],
      lookup: { status: 200, body: { match: { ...MATCH, output_price_per_1m: null }, source: 'models.dev', snapshot_date: '2026-11-30' } },
    })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'gpt-4o')
    const hint = await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    expect(hint).toHaveTextContent('out n/a')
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

describe('currency conversion', () => {
  beforeEach(() => vi.restoreAllMocks())

  it('hint asks for an exchange rate and converts on apply', async () => {
    install({ models: [makeModel()], lookup: LOOKUP_OK, currency: 'EUR' })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'gpt-4o')
    const hint = await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    expect(hint).toHaveTextContent('in $2.5')
    const apply = within(hint).getByRole('button', { name: /apply/i })
    expect(apply).toBeDisabled()
    const rate = within(hint).getByLabelText('Exchange rate (1 USD = x EUR)')
    await userEvent.type(rate, '0')
    expect(apply).toBeDisabled()
    await userEvent.clear(rate)
    await userEvent.type(rate, '0.9')
    expect(apply).toBeEnabled()
    await userEvent.click(apply)
    expect(within(dialog).getByLabelText(/^input price/i)).toHaveValue(2.25)
    expect(within(dialog).getByLabelText(/^output price/i)).toHaveValue(9)
    expect(within(dialog).getByLabelText(/cached input price/i)).toHaveValue(1.125)
  })

  it('hint shows current prices with the instance currency symbol', async () => {
    install({ models: [makeModel({ input_price_per_1m: 1, output_price_per_1m: 2 })], lookup: LOOKUP_OK, currency: 'EUR' })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'gpt-4o')
    await userEvent.type(within(dialog).getByLabelText(/^input price/i), '1')
    const hint = await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    expect(hint).toHaveTextContent('Current: in €1')
  })

  it('hint rejects rates above 1,000,000 and shows a message', async () => {
    install({ models: [makeModel()], lookup: LOOKUP_OK, currency: 'EUR' })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'gpt-4o')
    const hint = await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    await userEvent.type(within(hint).getByLabelText('Exchange rate (1 USD = x EUR)'), '1000001')
    expect(within(hint).getByRole('button', { name: /apply/i })).toBeDisabled()
    expect(hint).toHaveTextContent('up to 1,000,000')
  })

  it('hint has no exchange rate input for USD', async () => {
    install({ models: [makeModel()], lookup: LOOKUP_OK })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'gpt-4o')
    const hint = await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    expect(within(hint).queryByLabelText(/Exchange rate/)).toBeNull()
  })

  it('review dialog disables Apply until a positive rate is entered and sends converted values', async () => {
    const calls = install({ models: BULK_MODELS, suggestions: SUGGESTIONS.slice(0, 1), currency: 'EUR' })
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: /^review$/i }))
    const dialog = screen.getByRole('dialog')
    const apply = () => within(dialog).getByRole('button', { name: /apply selected/i })
    expect(apply()).toBeDisabled()
    // The dialog moves focus to its first control on the next frame; wait for it so typing is not interrupted.
    await waitFor(() => expect(dialog.contains(document.activeElement) && document.activeElement !== document.body).toBe(true))
    const rateInput = within(dialog).getByLabelText('Exchange rate (1 USD = x EUR)')
    await userEvent.type(rateInput, '0.923456789')
    await waitFor(() => expect(apply()).toBeEnabled())
    await userEvent.click(apply())
    await waitFor(() => expect(calls.filter((c) => c.method === 'PATCH')).toHaveLength(1))
    expect(JSON.parse(calls.filter((c) => c.method === 'PATCH')[0].body)).toEqual({
      input_price_per_1m: 2.308642,
      output_price_per_1m: 9.234568,
      cached_input_price_per_1m: 1.154321,
    })
  })
})

describe('stale and self-hosted lookups', () => {
  beforeEach(() => vi.restoreAllMocks())

  it('hides the hint immediately when the name changes (stale result cannot be applied)', async () => {
    install({ models: [makeModel()], lookup: LOOKUP_OK })
    renderPage()
    const dialog = await openCreate()
    const nameBox = within(dialog).getByRole('textbox', { name: /^name$/i })
    await userEvent.type(nameBox, 'gpt-4o')
    await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    await userEvent.type(nameBox, 'x')
    expect(within(dialog).queryByTestId('price-list-hint')).toBeNull()
  })

  it('hides the hint immediately when the provider becomes self-hosted', async () => {
    install({ models: [makeModel()], lookup: LOOKUP_OK })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'gpt-4o')
    await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    await userEvent.click(within(dialog).getByRole('combobox', { name: /provider/i }))
    await userEvent.click(await screen.findByRole('option', { name: /vllm/i }))
    expect(within(dialog).queryByTestId('price-list-hint')).toBeNull()
  })
})

describe('partial list prices', () => {
  beforeEach(() => vi.restoreAllMocks())

  it('edit: apply keeps existing cache prices the list price does not carry', async () => {
    install({
      models: [makeModel({ input_price_per_1m: 1, output_price_per_1m: 2, cached_input_price_per_1m: 0.5, cache_write_price_per_1m: 3 })],
      lookup: LOOKUP_OK,
    })
    renderPage()
    const dialog = await openEdit('gpt-4o')
    const hint = await within(dialog).findByTestId('price-list-hint', undefined, { timeout: 6000 })
    await userEvent.click(within(hint).getByRole('button', { name: /apply/i }))
    expect(within(dialog).getByLabelText(/^input price/i)).toHaveValue(2.5)
    expect(within(dialog).getByLabelText(/cached input price/i)).toHaveValue(1.25)
    expect(within(dialog).getByLabelText(/cache write price/i)).toHaveValue(3)
  })
})

describe('bulk list price suggestions', () => {
  beforeEach(() => vi.restoreAllMocks())

  it('shows list hint on unpriced models with a suggestion and banner counts', async () => {
    install({ models: BULK_MODELS, suggestions: SUGGESTIONS })
    renderPage()
    await screen.findByText('gpt-4o')
    const banner = await screen.findByRole('status')
    expect(banner).toHaveTextContent('2 models have no price and a list price is available')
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


describe('model id search and test connection', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  const NANO = {
    model_id: 'gpt-5-nano',
    canonical_id: 'gpt-5-nano',
    type: 'chat',
    release_date: '2025-08-07',
    input_price_per_1m: 0.05,
    output_price_per_1m: 0.4,
  }

  it('searches the catalog for the provider and fills the name on select', async () => {
    const calls = install({
      models: [makeModel()],
      catalogModels: { status: 200, body: { data: [NANO], source: 'models.dev', snapshot_date: '2026-11-30' } },
    })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByLabelText('Find model id'), 'nano')
    const option = await within(dialog).findByRole('button', { name: /gpt-5-nano/ })
    expect(option).toHaveTextContent('2025-08-07')
    expect(option).toHaveTextContent('0.05')
    await waitFor(() =>
      expect(calls.some((c) => c.url.includes('/pricing/catalog/models') && c.url.includes('provider=openai') && c.url.includes('q=nano'))).toBe(true),
    )
    await userEvent.click(await within(dialog).findByRole('button', { name: /gpt-5-nano/ }))
    expect(within(dialog).getByLabelText('Name')).toHaveValue('gpt-5-nano')
  })

  it('shows an empty state when nothing matches', async () => {
    install({ models: [makeModel()] })
    renderPage()
    const dialog = await openCreate()
    expect(await within(dialog).findByText(/no matching model ids/i)).toBeInTheDocument()
  })

  it('shows an error with retry when the search fails', async () => {
    install({ models: [makeModel()], catalogModels: { status: 500, body: { error: { message: 'boom' } } } })
    renderPage()
    const dialog = await openCreate()
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(/could not load model ids/i)
    expect(within(dialog).getByRole('button', { name: 'Retry' })).toBeInTheDocument()
  })

  it('hides the search for self-hosted providers', async () => {
    install({ models: [makeModel()] })
    renderPage()
    const dialog = await openCreate()
    expect(await within(dialog).findByLabelText('Find model id')).toBeInTheDocument()
    await userEvent.click(within(dialog).getByRole('combobox', { name: /provider/i }))
    await userEvent.click(await screen.findByRole('option', { name: 'vLLM' }))
    expect(within(dialog).queryByLabelText('Find model id')).toBeNull()
  })

  it('lists returned model ids after test connection and fills the name on click', async () => {
    install({
      models: [makeModel()],
      testConnection: { success: true, message: 'Connected, 2 models', models: ['gpt-5-nano', 'gpt-5'] },
    })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByLabelText(/base url/i), 'https://api.example.com/v1')
    await userEvent.click(within(dialog).getByRole('button', { name: /test connection/i }))
    await userEvent.click(await within(dialog).findByRole('button', { name: /show 2 model ids/i }))
    await userEvent.click(within(dialog).getByRole('button', { name: 'gpt-5' }))
    expect(within(dialog).getByLabelText('Name')).toHaveValue('gpt-5')
  })

  it('does not offer old provider results while the new provider loads', async () => {
    let release: () => void = () => {}
    const promise = new Promise<void>((r) => { release = r })
    install({
      models: [makeModel()],
      catalogModels: { status: 200, body: { data: [NANO], source: 'models.dev', snapshot_date: '2026-11-30' } },
      catalogHold: { provider: 'anthropic', promise },
    })
    renderPage()
    const dialog = await openCreate()
    await within(dialog).findByRole('button', { name: /gpt-5-nano/ })
    await userEvent.click(within(dialog).getByRole('combobox', { name: /provider/i }))
    await userEvent.click(await screen.findByRole('option', { name: 'Anthropic' }))
    await waitFor(() => expect(within(dialog).queryByRole('button', { name: /gpt-5-nano/ })).toBeNull())
    release()
  })

  it('ignores a test-connection response that finishes after the form changed', async () => {
    let release: () => void = () => {}
    const testHold = new Promise<void>((r) => { release = r })
    install({
      models: [makeModel()],
      testHold,
      testConnection: { success: true, message: 'Stale result', models: ['a', 'b'], total: 2 },
    })
    renderPage()
    const dialog = await openCreate()
    const url = within(dialog).getByLabelText(/base url/i)
    await userEvent.type(url, 'https://api.example.com/v1')
    await userEvent.click(within(dialog).getByRole('button', { name: /test connection/i }))
    await userEvent.type(url, 'x')
    release()
    await new Promise((r) => setTimeout(r, 50))
    expect(within(dialog).queryByText(/stale result/i)).toBeNull()
    expect(within(dialog).queryByRole('button', { name: /model ids/i })).toBeNull()
  })

  it('shows total and truncation for the returned model list', async () => {
    install({
      models: [makeModel()],
      testConnection: { success: true, message: 'ok', models: ['a', 'b'], total: 900, truncated: true },
    })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByLabelText(/base url/i), 'https://api.example.com/v1')
    await userEvent.click(within(dialog).getByRole('button', { name: /test connection/i }))
    expect(await within(dialog).findByText(/900 models available, showing first 2/i)).toBeInTheDocument()
  })

  it('ignores a late test-connection result after editing the name or Azure fields', async () => {
    let release: () => void = () => {}
    const testHold = new Promise<void>((r) => { release = r })
    install({
      models: [makeModel()],
      testHold,
      testConnection: { success: true, message: 'Stale result', models: ['a'], total: 1, truncated: false },
    })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByLabelText(/base url/i), 'https://api.example.com/v1')
    await userEvent.click(within(dialog).getByRole('button', { name: /test connection/i }))
    await userEvent.type(within(dialog).getByLabelText('Name'), 'gpt-4o')
    release()
    await new Promise((r) => setTimeout(r, 50))
    expect(within(dialog).queryByText(/stale result/i)).toBeNull()
  })

  it('ignores a late result after editing Azure deployment', async () => {
    let release: () => void = () => {}
    const testHold = new Promise<void>((r) => { release = r })
    install({ models: [makeModel()], testHold, testConnection: { success: true, message: 'Stale result' } })
    renderPage()
    const dialog = await openCreate()
    await userEvent.click(within(dialog).getByRole('combobox', { name: /provider/i }))
    await userEvent.click(await screen.findByRole('option', { name: 'Azure' }))
    await userEvent.type(within(dialog).getByLabelText(/base url/i), 'https://x.openai.azure.com')
    await userEvent.click(within(dialog).getByRole('button', { name: /test connection/i }))
    await userEvent.type(within(dialog).getByLabelText('Azure Deployment'), 'dep')
    release()
    await new Promise((r) => setTimeout(r, 50))
    expect(within(dialog).queryByText(/stale result/i)).toBeNull()
  })

  it('says "at least" when truncated and total equals the shown count', async () => {
    install({
      models: [makeModel()],
      testConnection: { success: true, message: 'ok', models: ['a', 'b'], total: 2, truncated: true },
    })
    renderPage()
    const dialog = await openCreate()
    await userEvent.type(within(dialog).getByLabelText(/base url/i), 'https://api.example.com/v1')
    await userEvent.click(within(dialog).getByRole('button', { name: /test connection/i }))
    expect(await within(dialog).findByText(/at least 2 models available/i)).toBeInTheDocument()
  })
})
