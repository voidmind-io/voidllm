import React from 'react'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { ToastProvider } from '../../hooks/useToast'
import ModelsAccessTab from '../ModelsAccessTab'
import { openCreatePage, openModelPage, renderModels, singleModel } from './testHarness'

interface MockModel {
  id: string
  name: string
  type: string
  provider: string
  base_url: string
  max_context_tokens: number
  input_price_per_1m: number
  output_price_per_1m: number
  is_active: boolean
  source: string
  has_api_key: boolean
  aliases: string[]
  created_at: string
  updated_at: string
  is_pattern?: boolean
  probe_model?: string
}

function makeModel(overrides: Partial<MockModel> = {}): MockModel {
  return {
    id: 'model-1',
    name: 'gpt-4o',
    type: 'chat',
    provider: 'openai',
    base_url: 'https://api.openai.com/v1',
    max_context_tokens: 0,
    input_price_per_1m: 0,
    output_price_per_1m: 0,
    is_active: true,
    source: 'api',
    has_api_key: true,
    aliases: [],
    created_at: '2024-01-01T00:00:00Z',
    updated_at: '2024-01-01T00:00:00Z',
    ...overrides,
  }
}

const MODELS: MockModel[] = [
  makeModel({ id: 'model-1', name: 'gpt-4o' }),
  makeModel({ id: 'model-2', name: 'claude-*', provider: 'anthropic', base_url: 'https://api.anthropic.com', is_pattern: true }),
  makeModel({ id: 'model-3', name: 'llama-70b', provider: 'vllm', base_url: 'http://localhost:8000/v1' }),
]

const LICENSE_FALLBACK = {
  edition: 'enterprise',
  valid: true,
  features: ['fallback_chains'],
  max_orgs: -1,
  max_teams: -1,
  fallback_max_depth: 3,
}

interface Entry {
  matcher: (url: string) => boolean
  method?: string
  response: unknown
}

function setupFetch(entries: Entry[], captured?: Map<string, string>) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input.toString()
      const method = (init?.method ?? 'GET').toUpperCase()
      captured?.set(`${method}:${url}`, typeof init?.body === 'string' ? init.body : '')
      const list = entries.find((e) => e.method === 'GET' && e.matcher('/api/v1/models?'))?.response
      const entry = entries.find((e) => e.matcher(url) && (!e.method || e.method === method))
      const single = singleModel(method, url, list)
      return {
        ok: true,
        status: 200,
        statusText: 'OK',
        json: () => Promise.resolve(single ?? (entry ? entry.response : {})),
      }
    }),
  )
}

function modelEntries(models = MODELS): Entry[] {
  return [
    { matcher: (u) => u.includes('/api/v1/models') && !u.includes('/health'), method: 'GET', response: { data: models, has_more: false } },
    { matcher: (u) => u.includes('/api/v1/license'), response: LICENSE_FALLBACK },
    { matcher: (u) => u.includes('/api/v1/models/health'), response: { models: [] } },
  ]
}

function wrap(ui: React.ReactElement) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>{ui}</ToastProvider>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.restoreAllMocks()
})

describe('Models page - pattern entries', () => {
  it('shows the pattern badge in the list only for pattern entries', async () => {
    setupFetch(modelEntries())
    renderModels()
    const nameEl = await screen.findByText('claude-*')
    expect(within(nameEl.closest('tr') as HTMLElement).getByText('pattern')).toBeInTheDocument()
    const plain = (await screen.findByText('gpt-4o')).closest('tr') as HTMLElement
    expect(within(plain).queryByText('pattern')).toBeNull()
  })

  it('shows inline help only when the name ends with *', async () => {
    setupFetch(modelEntries())
    renderModels()
    const dialog = await openCreatePage()
    const name = within(dialog).getByRole('textbox', { name: /^name$/i })
    await userEvent.type(name, 'gpt-5')
    expect(within(dialog).queryByText(/matches any model id starting with/i)).toBeNull()
    await userEvent.type(name, '*')
    expect(
      within(dialog).getByText("Matches any model id starting with 'gpt-5'. The requested id is sent to the provider."),
    ).toBeInTheDocument()
  })

  it.each(['cl*ude', '*a*', 'a**'])('rejects invalid asterisk usage in %s', async (value) => {
    const captured = new Map<string, string>()
    setupFetch(modelEntries(), captured)
    renderModels()
    const dialog = await openCreatePage()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), value)
    expect(within(dialog).getByText(/only a single '\*'/i)).toBeInTheDocument()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /base url/i }), 'https://x.test')
    await userEvent.click(within(dialog).getByRole('button', { name: /add model/i }))
    expect([...captured.keys()].some((k) => k.startsWith('POST:'))).toBe(false)
  })

  it('disables azure and bedrock providers for pattern names', async () => {
    setupFetch(modelEntries())
    renderModels()
    const dialog = await openCreatePage()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'claude-*')
    expect(within(dialog).getByText(/not available for azure and aws bedrock/i)).toBeInTheDocument()
    const combos = within(dialog).getAllByRole('combobox')
    const provider = combos.find((c) => c.getAttribute('aria-labelledby') && document.getElementById(c.getAttribute('aria-labelledby') as string)?.textContent === 'Provider')
    expect(provider).toBeDefined()
    await userEvent.click(provider as HTMLElement)
    expect(screen.getByRole('option', { name: 'Azure' })).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByRole('option', { name: 'AWS Bedrock' })).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByRole('option', { name: 'Anthropic' })).not.toHaveAttribute('aria-disabled')
  })

  it('hides aliases and shows probe model for patterns, and sends probe_model', async () => {
    const captured = new Map<string, string>()
    setupFetch(
      [{ matcher: (u) => u.endsWith('/api/v1/models'), method: 'POST', response: makeModel({ name: 'claude-*' }) }, ...modelEntries()],
      captured,
    )
    renderModels()
    const dialog = await openCreatePage()
    expect(within(dialog).getByRole('textbox', { name: /aliases/i })).toBeInTheDocument()
    expect(within(dialog).queryByRole('textbox', { name: /probe model/i })).toBeNull()

    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'claude-*')
    expect(within(dialog).queryByRole('textbox', { name: /aliases/i })).toBeNull()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /probe model/i }), 'claude-haiku-4-5')
    await userEvent.type(within(dialog).getByRole('textbox', { name: /base url/i }), 'https://api.anthropic.com')
    await userEvent.click(within(dialog).getByRole('button', { name: /add model/i }))

    await waitFor(() => expect(captured.has('POST:/api/v1/models')).toBe(true))
    const body = JSON.parse(captured.get('POST:/api/v1/models') as string) as Record<string, unknown>
    expect(body.name).toBe('claude-*')
    expect(body.match_prefix).toBe(true)
    expect(body.probe_model).toBe('claude-haiku-4-5')
    expect(body.aliases).toBeUndefined()
  })

  it('does not reject an unchanged existing exact name that contains *', async () => {
    const captured = new Map<string, string>()
    const legacy = makeModel({ id: 'model-9', name: 'foo*bar', is_pattern: false })
    setupFetch(
      [{ matcher: (u) => u.includes('/api/v1/models/model-9'), method: 'PATCH', response: legacy }, ...modelEntries([legacy])],
      captured,
    )
    renderModels()
    const dialog = await openModelPage('foo*bar')
    expect(within(dialog).queryByText(/only a single/i)).toBeNull()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /base url/i }), '/')
    await userEvent.click(within(dialog).getByRole('button', { name: /save/i }))
    await waitFor(() => expect(captured.has('PATCH:/api/v1/models/model-9')).toBe(true))
    const body = JSON.parse(captured.get('PATCH:/api/v1/models/model-9') as string) as Record<string, unknown>
    expect(body.match_prefix).toBeUndefined()
  })

  it('excludes pattern entries from the fallback select', async () => {
    setupFetch(modelEntries())
    renderModels()
    const dialog = await openCreatePage()
    await userEvent.type(within(dialog).getByRole('textbox', { name: /^name$/i }), 'other')
    await userEvent.click(screen.getByRole('tab', { name: /load balanced/i }))
    const fallback = within(dialog)
      .getAllByRole('combobox')
      .find((el) => document.getElementById(el.getAttribute('aria-labelledby') ?? '')?.textContent?.includes('Fallback Model')) as HTMLElement
    await waitFor(() => expect(fallback).not.toBeDisabled())
    await userEvent.click(fallback)
    const names = screen.getAllByRole('option').map((o) => o.textContent)
    expect(names).toContain('gpt-4o')
    expect(names).not.toContain('claude-*')
  })
})

describe('ModelsAccessTab - pattern entries', () => {
  it('shows a pattern badge with the access tooltip', async () => {
    setupFetch([
      {
        matcher: (u) => u.includes('/model-access/options'),
        response: {
          models: [
            { name: 'claude-*', provider: 'anthropic', is_pattern: true },
            { name: 'gpt-4o', provider: 'openai', is_pattern: false },
          ],
        },
      },
      { matcher: (u) => u.includes('/model-access'), response: { models: [] } },
      { matcher: (u) => u.includes('/api/v1/me'), response: { org_id: 'org-1' } },
      ...modelEntries(),
    ])
    wrap(<ModelsAccessTab />)
    const row = (await screen.findByText('claude-*')).closest('label') as HTMLElement
    const badge = within(row).getByText('pattern')
    expect(badge).toHaveAttribute('title', 'grants all matching models, including future ones')
    expect(within((await screen.findByText('gpt-4o')).closest('label') as HTMLElement).queryByText('pattern')).toBeNull()
  })
})
