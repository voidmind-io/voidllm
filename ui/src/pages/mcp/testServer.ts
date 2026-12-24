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
  /** A system admin who belongs to no organization. */
  noOrg?: boolean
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
  /** The organization has no access grant for the global servers. */
  noGrant?: boolean
  /** Teams of the organization; Alpha and Beta unless given. */
  teams?: { id: string; name: string }[]
  /** Makes the team list fail. */
  teamsFail?: boolean
  /** Teams per page of the team list; all on one page unless given. */
  teamPage?: number
  /** Makes the server list fail. */
  listFails?: boolean
  /** Makes the tools request answer that an account has to be connected. */
  toolsNeedAccount?: boolean
  writes: { method: string; url: string; body: Record<string, unknown> }[]
}

const isSystemAdmin = (c: Caller) => c.systemAdmin === true
const isOrgAdmin = (c: Caller) => c.role === 'org_admin' || isSystemAdmin(c)
const teamRole = (c: Caller, s: MCPServerResponse) => c.teams?.find((t) => t.team_id === s.team_id)?.role

/** Without view, team servers and deactivated shared servers are left out. */
function listed(backend: Backend): MCPServerResponse[] {
  return backend.servers.filter((s) => s.scope !== 'team' && (s.is_active || s.scope === 'user'))
}

/** The management view of the organization list. */
function manageable(backend: Backend): MCPServerResponse[] {
  const { caller } = backend
  return backend.servers.filter((s) => {
    if (s.scope === 'user') return s.owner_user_id === 'user-1'
    if (s.scope === 'global') return s.is_active || isSystemAdmin(caller)
    if (s.scope === 'org') return s.is_active || isOrgAdmin(caller)
    if (isOrgAdmin(caller)) return true
    const role = teamRole(caller, s)
    return role === 'team_admin' || (role === 'member' && s.is_active)
  })
}

/** The rules of GET /mcp-servers/:id. */
function readStatus(backend: Backend, s: MCPServerResponse): number {
  const { caller } = backend
  if (s.scope === 'user') return s.owner_user_id === 'user-1' ? 200 : 404
  if (isSystemAdmin(caller) || s.scope === 'org') return 200
  if (s.scope === 'global') return s.is_active ? 200 : 403
  if (isOrgAdmin(caller)) return 200
  const role = teamRole(caller, s)
  return role === 'team_admin' || (role === 'member' && s.is_active) ? 200 : 403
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
        org_id: caller.noOrg ? undefined : 'org-1',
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
    if (backend.listFails && path.endsWith('?view=manage')) return refuse(500)
    if (path === '/orgs/org-1/mcp-servers?view=manage') return reply(200, manageable(backend))
    if (path === '/mcp-servers?view=manage') {
      if (!isSystemAdmin(caller)) return refuse(403)
      return reply(200, backend.servers.filter((s) => s.scope === 'global'))
    }
    if (path.startsWith('/orgs/org-1/teams?') || path === '/orgs/org-1/teams') {
      if (backend.teamsFail) return refuse(500)
      const teams = backend.teams ?? [{ id: 'team-1', name: 'Alpha' }, { id: 'team-2', name: 'Beta' }]
      const from = Number(new URLSearchParams(path.split('?')[1]).get('cursor') ?? 0)
      const to = from + (backend.teamPage ?? teams.length)
      const more = to < teams.length
      return reply(200, { data: teams.slice(from, to), has_more: more, next_cursor: more ? String(to) : undefined })
    }
    const signIn = /^\/mcp-servers\/([^/]+)\/oauth\/connection$/.exec(path)
    if (signIn) {
      // A session key is bound to no team, so team servers are for org admins only.
      const server = backend.servers.find((s) => s.id === signIn[1])
      if (server?.scope === 'team' && !isOrgAdmin(caller)) return refuse(404, 'not_found', 'MCP server not found')
      return reply(200, { server_id: signIn[1], status: 'not_connected' })
    }
    const tools = /^\/mcp-servers\/([^/]+)\/tools$/.exec(path)
    if (tools && backend.noGrant && !isSystemAdmin(caller)) {
      const server = backend.servers.find((s) => s.id === tools[1])
      if (server?.scope === 'global') return refuse(403, 'forbidden', 'not enabled')
    }
    if (path.endsWith('/tools') && backend.toolsNeedAccount) {
      return refuse(409, 'oauth_connection_required', 'connect your account for this MCP server first')
    }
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
