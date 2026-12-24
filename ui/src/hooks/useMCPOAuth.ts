import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient, { ApiError } from '../api/client'
import { invalidateMCPServerQueries } from './useMCPServers'
import type { MCPServerResponse } from './useMCPServers'

/** Sign-in state of the caller for one oauth_user server. */
export type MCPConnectionStatus = 'connected' | 'not_connected' | 'refresh_failed'

export interface MCPOAuthConnection {
  server_id: string
  status: MCPConnectionStatus
  scopes?: string
  connected_at?: string
  expires_at?: string
}

/** One connected account as listed by GET /me/mcp-connections. */
export interface MyMCPConnection extends MCPOAuthConnection {
  alias: string
  name: string
  /** global, org, team or user. */
  scope: string
  /** Present when the API reports it; a disabled server cannot be connected. */
  is_active?: boolean
}

export interface MCPOAuthDiscovery {
  issuer: string
  authorization_endpoint: string
  token_endpoint: string
  resource: string
  scopes: string
  /** manual, cimd or dcr. */
  client_mode: string
  iss_parameter_supported: boolean
  revocation_supported: boolean
  /** The redirect URI to register with the authorization server for a manual client. */
  redirect_uri: string
  redirect_uri_changed?: boolean
  /** The registration choice the result was computed for: auto, cimd or dcr. */
  oauth_client_registration?: string
  /** False when the client metadata document is not publicly reachable. */
  client_metadata_public?: boolean
  /** Why a mode was chosen, or the error text when no mode applies. */
  client_mode_reason?: string
}

export interface MCPOAuthConnectResponse {
  authorization_url: string
  expires_at: string
}

export function invalidateMCPOAuthQueries(queryClient: ReturnType<typeof useQueryClient>): void {
  queryClient.invalidateQueries({ queryKey: ['mcp-oauth-connection'] })
  queryClient.invalidateQueries({ queryKey: ['mcp-connections'] })
  // A sign-in change alters what the caller sees on the server.
  queryClient.invalidateQueries({ queryKey: ['mcp-server-tools'] })
}

/** Sign-in calls may run discovery, which can take longer than the default request timeout. */
const OAUTH_TIMEOUT_MS = 35_000

/**
 * Timeout for calls that may run discovery and then client registration, each
 * within its own 30s budget on the server.
 */
export const OAUTH_LONG_TIMEOUT_MS = 65_000

/** Reads the caller's sign-in state fresh, bypassing the cache. */
export async function refetchMCPOAuthConnection(
  queryClient: ReturnType<typeof useQueryClient>,
  serverId: string,
): Promise<MCPOAuthConnection> {
  // A direct request: fetchQuery would join a row query that may already be in
  // flight and could return a status from before the sign-in finished.
  const conn = await apiClient<MCPOAuthConnection>(`/mcp-servers/${serverId}/oauth/connection`)
  queryClient.setQueryData(['mcp-oauth-connection', serverId], conn)
  return conn
}

export function useMCPOAuthConnection(serverId: string, enabled = true) {
  return useQuery({
    queryKey: ['mcp-oauth-connection', serverId],
    queryFn: ({ signal }) =>
      apiClient<MCPOAuthConnection>(`/mcp-servers/${serverId}/oauth/connection`, { signal }),
    enabled: enabled && !!serverId,
  })
}

export function useMyMCPConnections() {
  return useQuery({
    queryKey: ['mcp-connections'],
    queryFn: ({ signal }) => apiClient<MyMCPConnection[]>('/me/mcp-connections', { signal }),
  })
}

export function useCheckMCPOAuth() {
  return useMutation({
    mutationFn: ({ url, registration, clientId }: { url: string; registration?: string; clientId?: string }) =>
      apiClient<MCPOAuthDiscovery>('/mcp-servers/oauth-check', {
        method: 'POST',
        body: JSON.stringify({
          url,
          ...(registration ? { oauth_client_registration: registration } : {}),
          ...(clientId ? { oauth_client_id: clientId } : {}),
        }),
        timeoutMs: OAUTH_TIMEOUT_MS,
      }),
  })
}

/** Connect and disconnect share it, so that a page can tell when one is running. */
export const MCP_CONNECTION_MUTATION_KEY = ['mcp-connection-change']

export function useConnectMCPServer() {
  return useMutation({
    mutationKey: MCP_CONNECTION_MUTATION_KEY,
    // Offline it fails at once. A paused request would keep the server page from saving.
    networkMode: 'always',
    mutationFn: (serverId: string) =>
      apiClient<MCPOAuthConnectResponse>(`/mcp-servers/${serverId}/oauth/connect`, {
        method: 'POST',
        timeoutMs: OAUTH_TIMEOUT_MS,
      }),
  })
}

export function useDisconnectMCPServer() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationKey: MCP_CONNECTION_MUTATION_KEY,
    // Offline it fails at once. A paused request would keep the server page from saving.
    networkMode: 'always',
    mutationFn: (serverId: string) =>
      apiClient<void>(`/mcp-servers/${serverId}/oauth/connection`, { method: 'DELETE' }),
    onSuccess: () => {
      invalidateMCPOAuthQueries(queryClient)
    },
  })
}

export function useDiscoverMCPServerOAuth() {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode: 'always',
    mutationFn: ({ serverId, resetClient }: { serverId: string; resetClient?: boolean }) =>
      apiClient<MCPOAuthDiscovery>(`/mcp-servers/${serverId}/oauth/discover`, {
        method: 'POST',
        body: JSON.stringify({ reset_client: resetClient === true }),
        timeoutMs: OAUTH_LONG_TIMEOUT_MS,
      }),
    onSuccess: () => {
      invalidateMCPServerQueries(queryClient)
      invalidateMCPOAuthQueries(queryClient)
    },
  })
}

/** Creates a personal server owned by the caller. */
export function useCreatePersonalMCPServer({ networkMode }: { networkMode?: 'always' } = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: ({ params, timeoutMs }: { params: object; timeoutMs?: number }) =>
      apiClient<MCPServerResponse>('/me/mcp-servers', {
        method: 'POST',
        body: JSON.stringify(params),
        timeoutMs,
      }),
    onSuccess: () => {
      invalidateMCPServerQueries(queryClient)
    },
  })
}

/**
 * Sends the browser to the authorization server. It is a same-tab navigation
 * so the binding cookie set by the connect call comes back with the callback.
 * Returns false when the URL is not an http(s) URL and nothing was done.
 */
export function navigateToAuthorization(authorizationUrl: string): boolean {
  let parsed: URL
  try {
    parsed = new URL(authorizationUrl)
  } catch {
    return false
  }
  if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') return false
  window.location.assign(authorizationUrl)
  return true
}

// Friendly text for the fixed error codes of the sign-in API.
const API_ERROR_MESSAGES: Record<string, string> = {
  public_url_required:
    'Per-user sign-in needs server.public_url to be set in the VoidLLM configuration. Ask an administrator to set it.',
  feature_unavailable:
    'Per-user sign-in on shared servers needs a Pro license. Use a personal server or upgrade the license.',
  oauth_not_ready:
    'The OAuth configuration of this server is incomplete or outdated. Run Rediscover and try again.',
  server_changed:
    'The server was changed while discovery was running and nothing was stored. Run Rediscover again.',
  server_inactive: 'This MCP server is disabled.',
  rate_limited: 'Discovery was requested too recently. Try again in a few seconds.',
}

/** Turns an API error of a sign-in call into a plain message. */
export function describeOAuthApiError(err: unknown, fallback: string): string {
  if (err instanceof ApiError) {
    // These carry a specific explanation from the server; show it as sent.
    if ((err.code === 'oauth_not_ready' || err.code === 'oauth_client_required') && err.message) return err.message
    if (err.code && API_ERROR_MESSAGES[err.code]) return API_ERROR_MESSAGES[err.code]
    if (err.status === 429) return API_ERROR_MESSAGES.rate_limited
    return err.message
  }
  return err instanceof Error ? err.message : fallback
}

/** Summary of a personal MCP server as shown to org admins for offboarding. */
export interface PersonalMCPServerSummary {
  id: string
  alias: string
  name: string
  owner_user_id: string
  owner_email?: string
  owner_name?: string
  is_active: boolean
  created_at: string
}

export function useMyMCPServers() {
  return useQuery({
    queryKey: ['mcp-servers', 'me'],
    queryFn: ({ signal }) => apiClient<MCPServerResponse[]>('/me/mcp-servers', { signal }),
  })
}

export function useOrgPersonalMCPServers(orgId: string) {
  return useQuery({
    queryKey: ['mcp-servers', 'org', orgId, 'personal'],
    queryFn: ({ signal }) =>
      apiClient<PersonalMCPServerSummary[]>(`/orgs/${orgId}/mcp-servers/personal`, { signal }),
    enabled: !!orgId,
  })
}
