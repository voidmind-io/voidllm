/** A mock of the model endpoints and the queries the page tests share. */
import { screen } from '@testing-library/react'
import { vi } from 'vitest'
import type { ModelResponse } from '../../hooks/useModels'

export function model(over: Partial<ModelResponse> = {}): ModelResponse {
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
    has_api_key: true,
    source: 'api',
    aliases: [],
    created_at: '2024-01-01T00:00:00Z',
    updated_at: '2024-01-01T00:00:00Z',
    ...over,
  }
}

export const deployment = {
  id: 'd1',
  model_id: 'm1',
  name: 'primary',
  provider: 'openai',
  base_url: 'https://a.example/v1',
  weight: 1,
  priority: 0,
  is_active: true,
  has_api_key: true,
  created_at: '2024-01-01T00:00:00Z',
  updated_at: '2024-01-01T00:00:00Z',
}

export const balanced = () =>
  model({ provider: '', base_url: '', strategy: 'round-robin', max_retries: 2, deployments: [deployment] })

export interface Server {
  models: ModelResponse[]
  /** Status of GET /models/:id, when it is not to succeed. */
  getStatus?: number
  features?: string[]
  /** Model ids that test-connection returns. */
  testModels?: string[]
  /** Holds a response back until the promise resolves. The reply is computed when the request arrives. */
  hold?: (method: string, url: string) => Promise<unknown> | undefined
  /** Makes a write fail with this answer. */
  fail?: (method: string, url: string) => { status: number; message: string; code?: string } | undefined
  writes: { method: string; url: string; body: Record<string, unknown> }[]
}

export const STORED_KEY_ELSEWHERE =
  'Enter the API key to test a changed provider or address. The stored key is only used for the saved one.'

export function serve(initial: Omit<Server, 'writes'>): Server {
  const server: Server = { ...initial, writes: [] }
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const response = await answer(input, init)
      await server.hold?.((init?.method ?? 'GET').toUpperCase(), String(input))
      return response
    }),
  )
  /** As the server: the stored key of model_id goes to its saved destination only. */
  function storedKeyElsewhere(body: Record<string, unknown>): boolean {
    const saved = server.models.find((m) => m.id === body.model_id)
    if (!saved?.has_api_key || body.api_key) return false
    if (body.bedrock_auth === 'iam' || saved.bedrock_auth === 'iam') return false
    const target = (provider: unknown, url: unknown, region: unknown) =>
      `${String(provider)} ${String(url || (provider === 'bedrock' ? (region ?? '') : ''))}`
    return target(saved.provider, saved.base_url, saved.region) !== target(body.provider, body.base_url, body.region)
  }
  async function answer(input: RequestInfo | URL, init?: RequestInit) {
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
      const segment = /^\/api\/v1\/models\/([^/?]+)$/.exec(url)?.[1]
      const id = segment && decodeURIComponent(segment)
      const failure = method === 'GET' ? undefined : server.fail?.(method, url)
      if (failure) return reply(failure.status, { error: { message: failure.message, code: failure.code } })
      if (url.includes('/license')) return reply(200, { features: server.features ?? [] })
      if (url.includes('/models/health')) return reply(200, { models: [] })
      if (url.includes('/test-connection')) {
        if (storedKeyElsewhere(body)) return reply(200, { success: false, message: STORED_KEY_ELSEWHERE })
        return reply(200, { success: true, message: 'Connected', models: server.testModels })
      }
      if (url.includes('/pricing/')) return reply(404, { error: { message: 'none' } })
      if (url.includes('/deployments')) {
        const target = url.split('/deployments/')[1]
        if (method !== 'PATCH' || !target) return reply(200, deployment)
        const changes = { ...body }
        delete changes.api_key
        let updated: unknown = deployment
        server.models = server.models.map((m) => ({
          ...m,
          deployments: m.deployments?.map((d) => (d.id === target ? (updated = { ...d, ...changes }) as typeof d : d)),
        }))
        return reply(200, updated)
      }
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
  }
  return server
}

export const nameBox = () => screen.getByRole('textbox', { name: /^name$/i })
export const baseUrlBox = () => screen.getByRole('textbox', { name: /base url/i })
export const saveButton = () => screen.queryByRole('button', { name: /save changes/i })
export const question = () => screen.queryByRole('dialog', { name: 'Discard changes?' })
export const loaded = () => screen.findByRole('textbox', { name: /^name$/i })
