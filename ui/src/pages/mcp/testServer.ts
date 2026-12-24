/** A mock of the MCP server endpoints, with the visibility rules of the API. */
import { screen } from '@testing-library/react'
import { vi } from 'vitest'
import type { MCPServerResponse } from '../../hooks/useMCPServers'

export function mcpServer(over: Partial<MCPServerResponse> = {}): MCPServerResponse {
  return {
    id: 's1',
    name: 'Docs MCP',
    alias: 'docs',
    url: 'https://docs.example.com/mcp',
    auth_type: 'none',
    source: 'api',
    scope: 'org',
    org_id: 'org-1',
    is_active: true,
    code_mode_enabled: false,
    protocol_version: 'auto',
    created_at: '2024-01-01T00:00:00Z',
    updated_at: '2024-01-01T00:00:00Z',
    ...over,
  }
}

export interface Caller {
  role: string
  systemAdmin?: boolean
  personal?: boolean
  teams?: { team_id: string; name: string; role: 'team_admin' | 'member' }[]
}

export const orgAdmin: Caller = { role: 'org_admin' }

export interface Backend {
  caller: Caller
  servers: MCPServerResponse[]
  /** Status of GET /mcp-servers/:id, when it is not to follow the rules. */
  getStatus?: number
  /** Status and body of every write. */
  writeError?: { status: number; code: string; message: string }
  /** Holds a response back until the promise resolves. The reply is computed when the request arrives. */
  hold?: (method: string, url: string) => Promise<unknown> | undefined
  /** Makes the tools request fail. */
  toolsFail?: boolean
  writes: { method: string; url: string; body: Record<string, unknown> }[]
}

/** Team servers and deactivated shared servers are left out of the list, as the API does. */
function listed(backend: Backend): MCPServerResponse[] {
  return backend.servers.filter((s) => s.scope !== 'team' && (s.is_active || s.scope === 'user'))
}

/** GET by id refuses global servers to all but system admins, and foreign teams to members. */
function readStatus(backend: Backend, s: MCPServerResponse): number {
  const { caller } = backend
  if (s.scope === 'user') return s.owner_user_id === 'user-1' ? 200 : 404
  if (caller.systemAdmin) return 200
  if (s.scope === 'global') return 403
  if (s.scope === 'team' && caller.role !== 'org_admin' && !caller.teams?.some((t) => t.team_id === s.team_id)) {
    return 403
  }
  return 200
}

export function serve(initial: Omit<Backend, 'writes'>): Backend {
  const backend: Backend = { ...initial, writes: [] }
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const response = answer(input, init)
      await backend.hold?.((init?.method ?? 'GET').toUpperCase(), String(input))
      return response
    }),
  )
  function answer(input: RequestInfo | URL, init?: RequestInit) {
    const url = String(input)
    const method = (init?.method ?? 'GET').toUpperCase()
    const reply = (status: number, body: unknown) => ({
      ok: status < 400,
      status,
      statusText: 'status',
      json: () => Promise.resolve(body),
    })
    const refuse = (status: number, code = 'x', message = 'refused') =>
      reply(status, { error: { code, message } })
    const body = typeof init?.body === 'string' ? (JSON.parse(init.body) as Record<string, unknown>) : {}
    const path = url.replace('/api/v1', '')
    const { caller } = backend

    if (method !== 'GET') {
      backend.writes.push({ method, url: path, body })
      if (backend.writeError) {
        return refuse(backend.writeError.status, backend.writeError.code, backend.writeError.message)
      }
    }
    if (path === '/me') {
      return reply(200, {
        id: 'user-1',
        role: caller.role,
        org_id: 'org-1',
        is_system_admin: caller.systemAdmin === true,
        mcp_personal_servers_enabled: caller.personal !== false,
        teams: caller.teams ?? [],
      })
    }
    if (path === '/license') return reply(200, { features: ['cost_reports'] })
    if (path === '/mcp-servers/health') return reply(200, [])
    if (path === '/mcp-servers/protocol-versions') {
      return reply(200, { supported_protocol_versions: ['2025-11-25'], code_mode_enabled: true })
    }
    if (path === '/me/mcp-servers' && method === 'GET') {
      return reply(200, backend.servers.filter((s) => s.scope === 'user' && s.owner_user_id === 'user-1'))
    }
    if (path === '/orgs/org-1/mcp-servers' && method === 'GET') return reply(200, listed(backend))
    if (path.startsWith('/orgs/org-1/teams?') || path === '/orgs/org-1/teams') {
      return reply(200, { data: [{ id: 'team-1', name: 'Alpha' }, { id: 'team-2', name: 'Beta' }], has_more: false })
    }
    if (path.endsWith('/oauth/connection')) return reply(200, { server_id: 's1', status: 'not_connected' })
    if (path.endsWith('/tools') && backend.toolsFail) return refuse(502, 'upstream_error', 'upstream is down')
    if (path.endsWith('/tools')) return reply(200, [{ name: 'search', description: 'Search', blocked: false }])
    if (method === 'POST' && path.endsWith('/mcp-servers')) {
      const scope = path === '/mcp-servers' ? 'global' : path === '/me/mcp-servers' ? 'user' : path.includes('/teams/') ? 'team' : 'org'
      const created = mcpServer({
        id: 'new-1',
        name: body.name as string,
        alias: body.alias as string,
        url: body.url as string,
        auth_type: body.auth_type as string,
        scope,
        team_id: scope === 'team' ? path.split('/')[4] : undefined,
        owner_user_id: scope === 'user' ? 'user-1' : undefined,
      })
      backend.servers = [...backend.servers, created]
      return reply(201, created)
    }
    const match = /^\/mcp-servers\/([^/?]+)(\/activate|\/deactivate)?$/.exec(path)
    if (match) {
      const found = backend.servers.find((s) => s.id === match[1])
      if (method === 'GET' && backend.getStatus) return refuse(backend.getStatus)
      if (!found) return refuse(404)
      if (method === 'GET') {
        const status = readStatus(backend, found)
        return status === 200 ? reply(200, found) : refuse(status)
      }
      if (method === 'DELETE') {
        backend.servers = backend.servers.filter((s) => s !== found)
        return reply(204, undefined)
      }
      const change: Record<string, unknown> = match[2] ? { is_active: match[2] === '/activate' } : { ...body }
      delete change.auth_token
      delete change.oauth_client_secret
      const updated = { ...found, ...change } as MCPServerResponse
      backend.servers = backend.servers.map((s) => (s === found ? updated : s))
      return reply(200, updated)
    }
    return reply(200, {})
  }
  return backend
}

export const box = (name: RegExp) => screen.getByRole('textbox', { name })
export const nameBox = () => box(/^name$/i)
export const urlBox = () => box(/^url$/i)
export const loaded = () => screen.findByRole('textbox', { name: /^name$/i })
export const saveButton = () => screen.queryByRole('button', { name: /save changes/i })
export const question = () => screen.queryByRole('dialog', { name: 'Discard changes?' })
