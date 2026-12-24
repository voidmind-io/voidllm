import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { onlineManager } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { modelQueryKey, type ModelResponse } from '../../hooks/useModels'
import { flush, renderModels } from './testHarness'

function model(over: Partial<ModelResponse> = {}): ModelResponse {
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
    ...over,
  }
}

const deployment = {
  id: 'd1',
  model_id: 'm1',
  name: 'primary',
  provider: 'openai',
  base_url: 'https://a.example/v1',
  weight: 1,
  priority: 0,
  is_active: true,
  created_at: '2024-01-01T00:00:00Z',
  updated_at: '2024-01-01T00:00:00Z',
}

const balanced = () =>
  model({ provider: '', base_url: '', strategy: 'round-robin', max_retries: 2, deployments: [deployment] })

interface Server {
  models: ModelResponse[]
  /** Status of GET /models/:id, when it is not to succeed. */
  getStatus?: number
  features?: string[]
  writes: { method: string; url: string; body: Record<string, unknown> }[]
}

function serve(initial: Omit<Server, 'writes'>): Server {
  const server: Server = { ...initial, writes: [] }
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      const reply = (status: number, body: unknown) => ({
        ok: status < 400,
        status,
        statusText: 'status',
        json: () => Promise.resolve(body),
      })
      const body = typeof init?.body === 'string' ? (JSON.parse(init.body) as Record<string, unknown>) : {}
      if (method !== 'GET') server.writes.push({ method, url, body })
      const id = /^\/api\/v1\/models\/([^/?]+)$/.exec(url)?.[1]
      if (url.includes('/license')) return reply(200, { features: server.features ?? [] })
      if (url.includes('/models/health')) return reply(200, { models: [] })
      if (url.includes('/test-connection')) return reply(200, { success: true, message: 'Connected' })
      if (url.includes('/pricing/')) return reply(404, { error: { message: 'none' } })
      if (url.includes('/deployments')) return reply(200, deployment)
      if (method === 'POST' && url.endsWith('/models')) {
        const created = model({ ...(body as Partial<ModelResponse>), id: 'm2', aliases: [] })
        server.models = [...server.models, created]
        return reply(201, created)
      }
      if (id && method === 'GET') {
        if (server.getStatus) return reply(server.getStatus, { error: { message: 'no' } })
        const found = server.models.find((m) => m.id === id)
        return found ? reply(200, found) : reply(404, { error: { message: 'model not found' } })
      }
      if (id && method === 'PATCH') {
        const found = server.models.find((m) => m.id === id)
        const updated = { ...found, ...body }
        delete (updated as { api_key?: unknown }).api_key
        server.models = server.models.map((m) => (m.id === id ? (updated as ModelResponse) : m))
        return reply(200, { ...updated, deployments: undefined })
      }
      if (id && method === 'DELETE') {
        server.models = server.models.filter((m) => m.id !== id)
        return reply(204, undefined)
      }
      if (url.startsWith('/api/v1/models')) return reply(200, { data: server.models, has_more: false })
      return reply(200, {})
    }),
  )
  return server
}

const nameBox = () => screen.getByRole('textbox', { name: /^name$/i })
const baseUrlBox = () => screen.getByRole('textbox', { name: /base url/i })
const saveButton = () => screen.queryByRole('button', { name: /save changes/i })
const question = () => screen.queryByRole('dialog', { name: 'Discard changes?' })
const loaded = () => screen.findByRole('textbox', { name: /^name$/i })

beforeEach(() => vi.restoreAllMocks())
afterEach(() => onlineManager.setOnline(true))

describe('loading one model', () => {
  it('says that an unknown id does not exist and links back', async () => {
    serve({ models: [] })
    renderModels('/models/nope')
    expect(await screen.findByText(/model not found/i)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /back to models/i })).toHaveAttribute('href', '/models')
  })

  it('says when permission is missing', async () => {
    serve({ models: [model()], getStatus: 403 })
    renderModels('/models/m1')
    expect(await screen.findByText(/do not have permission to view/i)).toBeInTheDocument()
  })

  it('offers a retry after a server error', async () => {
    const server = serve({ models: [model()], getStatus: 500 })
    renderModels('/models/m1')
    const retry = await screen.findByRole('button', { name: /retry/i })
    server.getStatus = undefined
    await userEvent.click(retry)
    expect(await loaded()).toHaveValue('gpt-4o')
  })

  it('keeps the draft and blocks saving when the model is deleted while open', async () => {
    const server = serve({ models: [model()] })
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(baseUrlBox(), '/x')
    server.models = []
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    expect(await screen.findByText(/no longer exists/i)).toBeInTheDocument()
    expect(baseUrlBox()).toHaveValue('https://api.openai.com/v1/x')
    expect(saveButton()).toBeDisabled()
  })

  it('takes over server changes and keeps the edited fields', async () => {
    const server = serve({ models: [model()] })
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(baseUrlBox(), '/x')
    server.models = [model({ name: 'renamed', base_url: 'https://other.example' })]
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    await waitFor(() => expect(nameBox()).toHaveValue('renamed'))
    expect(baseUrlBox()).toHaveValue('https://api.openai.com/v1/x')
    await userEvent.click(saveButton()!)
    await waitFor(() => expect(server.writes).toHaveLength(1))
    expect(server.writes[0].body).toEqual({ base_url: 'https://api.openai.com/v1/x' })
  })

  it('shows a model from the config file read-only', async () => {
    serve({ models: [model({ source: 'yaml' })] })
    renderModels('/models/m1')
    expect(await loaded()).toBeDisabled()
    expect(screen.getByText(/comes from the configuration file/i)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^delete$/i })).toBeNull()
    expect(screen.getByRole('button', { name: /duplicate/i })).toBeEnabled()
  })
})

describe('saving', () => {
  it('shows the save bar only while something differs, and discards', async () => {
    serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    expect(saveButton()).toBeNull()
    await userEvent.type(nameBox(), 'x')
    expect(screen.getByText('Unsaved changes (1)')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /discard/i }))
    expect(nameBox()).toHaveValue('gpt-4o')
    expect(saveButton()).toBeNull()
  })

  it('saves strategy and max retries of a load-balanced model', async () => {
    const server = serve({ models: [balanced()] })
    renderModels('/models/m1')
    await loaded()
    const retries = screen.getByRole('spinbutton', { name: /max retries/i })
    await userEvent.clear(retries)
    await userEvent.type(retries, '4')
    await userEvent.click(screen.getByRole('combobox', { name: /strategy/i }))
    await userEvent.click(screen.getByRole('option', { name: /weighted/i }))
    await userEvent.click(saveButton()!)
    expect(await screen.findByText('Model updated')).toBeInTheDocument()
    expect(server.writes[0].body).toEqual({ strategy: 'weighted', max_retries: 4 })
    await waitFor(() => expect(saveButton()).toBeNull())
  })

  it('sends the save while offline instead of waiting', async () => {
    const server = serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    onlineManager.setOnline(false)
    await userEvent.click(saveButton()!)
    await waitFor(() => expect(server.writes).toHaveLength(1))
  })

  it('requires a name and jumps to the field', async () => {
    const server = serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.clear(nameBox())
    await userEvent.click(saveButton()!)
    expect(await screen.findByText('Name is required')).toBeInTheDocument()
    await waitFor(() => expect(nameBox()).toHaveFocus())
    const nav = screen.getByRole('navigation', { name: /sections/i })
    expect(within(nav).getByRole('link', { name: /general/i })).toHaveTextContent('1')
    expect(server.writes).toHaveLength(0)
  })

  it('tests the connection with a typed key only', async () => {
    const server = serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    expect(screen.getByText(/stored api key is not used by this test/i)).toBeInTheDocument()
    await userEvent.type(screen.getByLabelText(/^api key/i), 'sk-typed')
    await userEvent.click(screen.getByRole('button', { name: /test connection/i }))
    expect(await screen.findByText(/Connected/)).toBeInTheDocument()
    expect(server.writes[0].body).toEqual({
      provider: 'openai',
      base_url: 'https://api.openai.com/v1',
      api_key: 'sk-typed',
      model_name: 'gpt-4o',
    })
  })
})

describe('sections', () => {
  it('links each section by hash without asking about unsaved changes', async () => {
    serve({ models: [balanced()] })
    const { router } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    const nav = screen.getByRole('navigation', { name: /sections/i })
    expect(within(nav).getAllByRole('link').map((l) => l.getAttribute('href'))).toEqual(
      ['general', 'upstream', 'deployments', 'limits', 'privacy', 'health'].map((id) => `/models/m1#${id}`),
    )
    await userEvent.click(within(nav).getByRole('link', { name: /privacy/i }))
    expect(router.state.location.hash).toBe('#privacy')
    expect(question()).toBeNull()
  })

  it('has no deployments section for a single endpoint', async () => {
    serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    expect(screen.queryByRole('link', { name: /deployments/i })).toBeNull()
  })
})

describe('deployment cards and the guard', () => {
  it('opens a card from the list and keeps the form draft when the card is saved', async () => {
    const server = serve({ models: [balanced()] })
    renderModels('/models')
    await userEvent.click(await screen.findByRole('button', { name: 'Expand row' }))
    await userEvent.click(screen.getByRole('link', { name: '+ Add Deployment' }))
    const card = await screen.findByRole('group', { name: 'New Deployment' })
    await userEvent.type(screen.getAllByRole('textbox', { name: /^name$/i })[0], 'x')
    await userEvent.type(within(card).getByRole('textbox', { name: /^name$/i }), 'second')
    await userEvent.type(within(card).getByRole('textbox', { name: /base url/i }), 'https://b.example/v1')
    await userEvent.click(within(card).getByRole('button', { name: 'Add Deployment' }))
    expect(await screen.findByText('Deployment added')).toBeInTheDocument()
    expect(screen.queryByRole('group', { name: 'New Deployment' })).toBeNull()
    await waitFor(() => expect(nameBox()).toHaveValue('gpt-4ox'))
    expect(server.writes.map((w) => `${w.method} ${w.url}`)).toEqual(['POST /api/v1/models/m1/deployments'])
  })

  it.each([
    ['the form', async () => userEvent.type(nameBox(), 'x')],
    [
      'a deployment card',
      async () => {
        await userEvent.click(screen.getByRole('button', { name: /add deployment/i }))
        const card = screen.getByRole('group', { name: 'New Deployment' })
        await userEvent.type(within(card).getByRole('textbox', { name: /^name$/i }), 'x')
      },
    ],
  ])('asks before leaving with an edit in %s', async (_, edit) => {
    serve({ models: [balanced()] })
    const { router } = renderModels('/models/m1')
    await loaded()
    await edit()
    await act(() => router.navigate('/models'))
    expect(question()).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/models/m1')
  })

  it('keeps asking after the model is saved while a card is still edited', async () => {
    serve({ models: [balanced()] })
    const { router } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    await userEvent.click(screen.getByRole('button', { name: /add deployment/i }))
    const card = screen.getByRole('group', { name: 'New Deployment' })
    await userEvent.type(within(card).getByRole('textbox', { name: /^name$/i }), 'second')
    await userEvent.click(saveButton()!)
    expect(await screen.findByText('Model updated')).toBeInTheDocument()
    await act(() => router.navigate('/models'))
    expect(question()).toBeInTheDocument()
  })

  it('leaves without asking after deleting an edited model', async () => {
    serve({ models: [model()] })
    const { router } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    await userEvent.click(screen.getByRole('button', { name: /^delete$/i }))
    const confirm = screen.getByRole('dialog', { name: 'Delete Model' })
    await userEvent.click(within(confirm).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/models'))
    expect(question()).toBeNull()
  })
})

describe('creating and duplicating', () => {
  it('opens the new model without the unsaved question and offers a fallback for a single endpoint', async () => {
    const server = serve({ models: [model()], features: ['fallback_chains'] })
    const { router } = renderModels('/models/new')
    await userEvent.type(await loaded(), 'llama')
    await userEvent.type(baseUrlBox(), 'https://c.example/v1')
    const fallback = screen.getByRole('combobox', { name: /fallback model/i })
    await waitFor(() => expect(fallback).toBeEnabled())
    await userEvent.click(fallback)
    await userEvent.click(await screen.findByRole('option', { name: 'gpt-4o' }))
    await userEvent.click(screen.getByRole('button', { name: /add model/i }))
    expect(await screen.findByText('Model added')).toBeInTheDocument()
    expect(question()).toBeNull()
    expect(server.writes[0].body.fallback_model_name).toBe('gpt-4o')
    expect(await screen.findByRole('heading', { name: 'llama' })).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/models/m2')
  })

  it('asks before leaving a filled create form', async () => {
    serve({ models: [] })
    const { router } = renderModels('/models/new')
    await userEvent.type(await loaded(), 'llama')
    await act(() => router.navigate('/models'))
    expect(question()).toBeInTheDocument()
  })

  it('starts load balanced from the address', async () => {
    serve({ models: [] })
    renderModels('/models/new?mode=loadbalanced')
    await loaded()
    expect(screen.getByRole('tab', { name: /load balanced/i })).toHaveAttribute('aria-selected', 'true')
  })

  it('copies settings but no secrets, name or aliases', async () => {
    const server = serve({
      models: [
        model({
          provider: 'azure',
          base_url: 'https://user:pass@x.openai.azure.com',
          azure_deployment: 'dep',
          aliases: ['fast'],
          input_price_per_1m: 2,
        }),
      ],
    })
    renderModels('/models/new?from=m1')
    expect(await loaded()).toHaveValue('')
    expect(screen.getByText(/api keys are not copied/i)).toBeInTheDocument()
    expect(baseUrlBox()).toHaveValue('https://x.openai.azure.com')
    expect(screen.getByLabelText(/^api key/i)).toHaveValue('')
    expect(screen.getByRole('textbox', { name: /aliases/i })).toHaveValue('')
    expect(screen.getByRole('spinbutton', { name: /^input price/i })).toHaveValue(2)
    await flush()
    expect(server.writes).toHaveLength(0)
  })
})
