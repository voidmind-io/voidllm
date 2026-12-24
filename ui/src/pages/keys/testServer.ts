/** A small fake of the endpoints the key pages use. All keys are invented. */
import { vi } from 'vitest'
import type { APIKeyResponse } from '../../hooks/useAPIKeys'
import type { MeTeam } from '../../hooks/useMe'

export const PLAINTEXT = 'vl_uk_invented_plaintext_0001'
export const ROTATED = 'vl_uk_invented_plaintext_0002'

export function makeKey(overrides: Partial<APIKeyResponse> = {}): APIKeyResponse {
  return {
    id: 'key-1',
    key_hint: 'vl_uk_...abcd',
    key_type: 'user_key',
    name: 'Prod Key',
    org_id: 'org-1',
    team_id: null,
    user_id: 'user-1',
    service_account_id: null,
    daily_token_limit: 1000,
    monthly_token_limit: 0,
    requests_per_minute: 60,
    tokens_per_minute: 9000,
    requests_per_day: 0,
    expires_at: null,
    last_used_at: null,
    created_by: 'user-1',
    created_at: '2024-01-01T00:00:00Z',
    updated_at: '2024-01-01T00:00:00Z',
    ...overrides,
  }
}

const me = (id: string, role: string, extra: { teams?: MeTeam[]; is_system_admin?: boolean } = {}) => ({
  id,
  email: `${id}@example.com`,
  display_name: id,
  role,
  org_id: 'org-1',
  is_system_admin: false,
  teams: [] as MeTeam[],
  ...extra,
})

export const MEMBER = me('user-1', 'member')
export const ORG_ADMIN = me('user-admin', 'org_admin')
export const SYSTEM_ADMIN = me('user-root', 'member', { is_system_admin: true })
export const TEAM_ADMIN = me('user-1', 'member', { teams: [{ team_id: 'team-1', name: 'One', role: 'team_admin' }] })

export interface Request {
  method: string
  path: string
  body: unknown
  query?: URLSearchParams
}

export interface Reply {
  status?: number
  body?: unknown
}

export interface FakeServer {
  me: ReturnType<typeof me>
  keys: APIKeyResponse[]
  access: Record<string, string[]>
  models: string[]
  teams: { id: string; name: string }[]
  requests: Request[]
  /** Answers a request itself, or returns undefined to leave it to the fake. */
  intercept: (request: Request) => Reply | Promise<Reply | undefined> | undefined
  sent: (method: string, path?: string) => Request[]
}

export function serve(setup: Partial<Pick<FakeServer, 'me' | 'keys' | 'access' | 'models' | 'teams'>> = {}): FakeServer {
  const server: FakeServer = {
    me: MEMBER,
    keys: [makeKey()],
    access: {},
    models: ['gpt-test', 'llama-test'],
    teams: [],
    requests: [],
    intercept: () => undefined,
    sent: (method, path) =>
      server.requests.filter((r) => r.method === method && (path === undefined || r.path === path)),
    ...setup,
  }

  function answer({ method, path, body, query }: Request): Reply {
    if (path === '/me') return { body: server.me }
    if (path === '/license') return { body: { edition: 'enterprise', valid: true, features: ['cost_reports'] } }
    if (path === '/me/available-models') return { body: { models: server.models.map((name) => ({ name })) } }
    if (path === '/orgs/org-1/teams') {
      // Paged as the API does it: the cursor is the last id of the page before.
      const from = server.teams.findIndex((t) => t.id === query?.get('cursor')) + 1
      const limit = Number(query?.get('limit') ?? 20)
      const data = server.teams.slice(from, from + limit)
      const hasMore = from + limit < server.teams.length
      return { body: { data, has_more: hasMore, next_cursor: hasMore ? data[data.length - 1].id : undefined } }
    }
    if (path === '/orgs/org-1/service-accounts') {
      return { body: { data: [{ id: 'sa-1', name: 'CI' }], has_more: false } }
    }
    if (path === '/orgs/org-1/keys') {
      if (method === 'GET') return { body: { data: server.keys, has_more: false } }
      const created = makeKey({ ...(body as Partial<APIKeyResponse>), id: 'key-new' })
      server.keys = [...server.keys, created]
      return { status: 201, body: { ...created, key: PLAINTEXT } }
    }
    const match = /^\/orgs\/org-1\/keys\/([^/]+)(\/model-access|\/rotate)?$/.exec(path)
    const key = match && server.keys.find((k) => k.id === match[1])
    if (!match || !key) return { status: 404, body: { error: { message: 'api key not found' } } }
    if (match[2] === '/model-access') {
      if (method === 'PUT') server.access[key.id] = (body as { models: string[] }).models
      return { body: { models: server.access[key.id] ?? [] } }
    }
    if (match[2] === '/rotate') {
      const next = { ...key, id: `${key.id}-next` }
      server.keys = [...server.keys, next]
      return { body: { new_key: { id: next.id, key: ROTATED, hint: next.key_hint }, old_key: { id: key.id } } }
    }
    if (method === 'PATCH') {
      const changed = { ...key, ...(body as Partial<APIKeyResponse>) }
      server.keys = server.keys.map((k) => (k.id === key.id ? changed : k))
      return { body: changed }
    }
    return { body: key }
  }

  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init?: RequestInit) => {
      const request: Request = {
        method: init?.method ?? 'GET',
        path: input.replace('/api/v1', '').split('?')[0],
        query: new URLSearchParams(input.split('?')[1]),
        body: init?.body ? (JSON.parse(init.body as string) as unknown) : undefined,
      }
      server.requests.push(request)
      const reply = (await server.intercept(request)) ?? answer(request)
      const status = reply.status ?? 200
      return {
        ok: status < 400,
        status,
        statusText: String(status),
        json: () => Promise.resolve(reply.body ?? {}),
      }
    }),
  )
  return server
}
