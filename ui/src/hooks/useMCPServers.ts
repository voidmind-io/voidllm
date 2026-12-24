import { useQuery, useMutation, useQueryClient, type QueryClient } from '@tanstack/react-query'
import apiClient, { ApiError } from '../api/client'

export interface MCPServerResponse {
  id: string
  name: string
  alias: string
  url: string
  auth_type: string
  auth_header?: string
  oauth_token_url?: string
  oauth_client_id?: string
  oauth_scopes?: string
  /** How VoidLLM identifies itself to the authorization server of an oauth_user server: manual, cimd or dcr. */
  oauth_client_mode?: string
  /** Stored client registration choice of an oauth_user server: auto, cimd or dcr. */
  oauth_client_registration?: string
  oauth_issuer?: string
  oauth_resource?: string
  /** Redirect URI sign-ins send as of the last discovery; register it for a manually entered client. */
  oauth_redirect_uri?: string
  /** True when oauth_scopes came from the provider's metadata and not from an administrator. */
  oauth_scopes_from_discovery?: boolean
  /** Owning user of a personal ("user" scope) server. */
  owner_user_id?: string
  // Note: oauth_client_secret is write-only, never returned. These flags only
  // report whether a credential is stored.
  has_auth_token?: boolean
  has_oauth_client_secret?: boolean
  /** source is "api" for Admin API-created servers and "yaml" for config-file-sourced servers. */
  source: string
  scope: string
  org_id?: string
  team_id?: string
  is_active: boolean
  code_mode_enabled: boolean
  /**
   * Effective MCP protocol era pin: "auto" (the default — VoidLLM probes the
   * upstream and detects it automatically) or one of the explicit revisions
   * the server reports through GET /mcp-servers/protocol-versions.
   */
  protocol_version: string
  created_at: string
  updated_at: string
}

/**
 * A read the API answered with 403 or 404. It takes the place of what was read
 * before, which must neither stay visible nor come back when a later request
 * fails for another reason.
 */
export interface Refused {
  refused: 403 | 404
}

export function isRefused(value: unknown): value is Refused {
  return typeof value === 'object' && value !== null && 'refused' in value
}

async function unlessRefused<T>(read: Promise<T>): Promise<T | Refused> {
  try {
    return await read
  } catch (err) {
    if (err instanceof ApiError && (err.status === 403 || err.status === 404)) return { refused: err.status }
    throw err
  }
}

/** A refusal is asked about again on the next visit. */
const refusedIsStale = (query: { state: { data: unknown } }): number => (isRefused(query.state.data) ? 0 : 30_000)

export interface CreateMCPServerParams {
  name: string
  alias: string
  url: string
  auth_type: string
  auth_header?: string
  auth_token?: string
  oauth_token_url?: string
  oauth_client_id?: string
  oauth_client_secret?: string
  oauth_scopes?: string
  oauth_client_registration?: string
  /** MCP protocol era override. Omit or send "auto" to keep auto-detection. */
  protocol_version?: string
}

export interface UpdateMCPServerParams {
  name?: string
  alias?: string
  url?: string
  auth_type?: string
  auth_header?: string
  auth_token?: string
  oauth_token_url?: string
  oauth_client_id?: string
  oauth_client_secret?: string
  oauth_scopes?: string
  code_mode_enabled?: boolean
  oauth_client_registration?: string
  /** MCP protocol era override. Send "auto" to revert to auto-detection. */
  protocol_version?: string
}

export interface ToolBlocklistEntry {
  id: string
  server_id: string
  tool_name: string
  reason: string
  created_by: string | null
  created_at: string
}

export interface RefreshToolsResponse {
  tool_count: number
}

export interface TestMCPServerResponse {
  success: boolean
  tools?: number
  error?: string
}

export interface MCPProtocolVersionsResponse {
  /** MCP specification revisions VoidLLM understands, newest first. */
  supported_protocol_versions: string[]
  /** Whether Code Mode is enabled on this instance. */
  code_mode_enabled: boolean
}

export interface ProtocolVersionOption {
  value: string
  label: string
}

/**
 * Builds the Protocol Version select options: auto-detect first, then every
 * revision the server supports. While the list has not loaded, only
 * auto-detect and the currently selected pin are offered, so the select never
 * shows a value it has no option for.
 */
export function protocolVersionOptions(supported: string[] | undefined, current: string): ProtocolVersionOption[] {
  const versions = supported && supported.length > 0 ? [...supported] : []
  if (current !== 'auto' && current !== '' && !versions.includes(current)) {
    versions.push(current)
  }
  return [
    { value: 'auto', label: 'Auto-detect (recommended)' },
    ...versions.map((v) => ({ value: v, label: v })),
  ]
}

export function useMCPProtocolVersions() {
  return useQuery({
    queryKey: ['mcp-protocol-versions'],
    queryFn: ({ signal }) => apiClient<MCPProtocolVersionsResponse>('/mcp-servers/protocol-versions', { signal }),
    staleTime: 60_000,
    refetchOnWindowFocus: true,
  })
}

export const CODE_MODE_OFF_MESSAGE =
  'Code Mode is off on this instance. Enable it with settings.mcp.code_mode.enabled.'

export type CodeModeState = 'on' | 'off' | 'unknown'

/**
 * Instance Code Mode state. Unknown while the flag is loading or when the
 * request failed; only an explicit boolean from the server counts as on/off.
 */
export function useCodeModeState(): CodeModeState {
  const { data } = useMCPProtocolVersions()
  if (typeof data?.code_mode_enabled !== 'boolean') return 'unknown'
  return data.code_mode_enabled ? 'on' : 'off'
}

export function invalidateMCPServerQueries(queryClient: QueryClient): void {
  for (const key of ['mcp-servers', 'available-mcp-servers', 'mcp-access', 'mcp-server-health', 'mcp-oauth-connection', 'mcp-connections']) {
    queryClient.invalidateQueries({ queryKey: [key] })
  }
}

/**
 * The servers the caller manages or sees for management: inactive and team
 * servers included. Without an organization it lists the global servers, which
 * only system admins may do. viewer names what decides the visibility, so that
 * a changed role never shows the rows of the former one. The key starts with
 * 'mcp-servers', so server mutations refresh it.
 */
export function useManagedMCPServers(orgId: string, viewer: string, enabled: boolean) {
  return useQuery({
    queryKey: ['mcp-servers', 'manage', orgId || 'global', viewer],
    queryFn: ({ signal }) =>
      unlessRefused(
        apiClient<MCPServerResponse[]>(
          orgId ? `/orgs/${orgId}/mcp-servers?view=manage` : '/mcp-servers?view=manage',
          { signal },
        ),
      ),
    staleTime: refusedIsStale,
    enabled,
  })
}

/** A changed membership changes what the viewer sees and may use. */
export function invalidateMCPViewerQueries(queryClient: QueryClient): void {
  queryClient.invalidateQueries({ queryKey: ['me'] })
  queryClient.invalidateQueries({ queryKey: ['mcp-server-tools'] })
  invalidateMCPServerQueries(queryClient)
}

/** Query key of one server. It starts with 'mcp-servers', so server mutations refresh it. */
export const mcpServerQueryKey = (serverId: string) => ['mcp-servers', 'detail', serverId] as const

export function useMCPServer(serverId: string) {
  return useQuery({
    queryKey: mcpServerQueryKey(serverId),
    queryFn: ({ signal }) =>
      unlessRefused(apiClient<MCPServerResponse>(`/mcp-servers/${encodeURIComponent(serverId)}`, { signal })),
    staleTime: refusedIsStale,
    enabled: !!serverId,
    // The read after a save must fail while offline, not wait with the form locked.
    networkMode: 'always',
  })
}

interface MutationOpts {
  /** 'always' sends the request while offline, so it fails instead of waiting. */
  networkMode?: 'always'
}

/** Creates a shared server at the endpoint of its scope. */
export function useCreateMCPServer({ networkMode }: MutationOpts = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: ({ endpoint, params, timeoutMs }: { endpoint: string; params: CreateMCPServerParams; timeoutMs?: number }) =>
      apiClient<MCPServerResponse>(endpoint, { method: 'POST', body: JSON.stringify(params), timeoutMs }),
    onSuccess: () => {
      invalidateMCPServerQueries(queryClient)
    },
  })
}

export function useUpdateMCPServer({ networkMode }: MutationOpts = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: ({ serverId, params, timeoutMs }: { serverId: string; params: UpdateMCPServerParams; timeoutMs?: number }) =>
      apiClient<MCPServerResponse>(`/mcp-servers/${serverId}`, {
        method: 'PATCH',
        body: JSON.stringify(params),
        timeoutMs,
      }),
    onSuccess: (_, vars) => {
      invalidateMCPServerQueries(queryClient)
      queryClient.invalidateQueries({ queryKey: ['mcp-server-tools', vars.serverId] })
    },
  })
}

export function useDeleteMCPServer({ networkMode }: MutationOpts = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode,
    mutationFn: (serverId: string) =>
      apiClient<void>(`/mcp-servers/${serverId}`, { method: 'DELETE' }),
    onSuccess: (_, serverId) => {
      invalidateMCPServerQueries(queryClient)
      queryClient.invalidateQueries({ queryKey: ['mcp-server-tools', serverId] })
    },
  })
}

export function useToggleMCPServer() {
  const queryClient = useQueryClient()
  return useMutation({
    networkMode: 'always',
    mutationFn: ({ serverId, activate }: { serverId: string; activate: boolean }) =>
      apiClient<MCPServerResponse>(`/mcp-servers/${serverId}/${activate ? 'activate' : 'deactivate'}`, {
        method: 'PATCH',
      }),
    onSuccess: (_, vars) => {
      invalidateMCPServerQueries(queryClient)
      queryClient.invalidateQueries({ queryKey: ['mcp-server-tools', vars.serverId] })
    },
  })
}

export function useTestMCPServer() {
  return useMutation({
    networkMode: 'always',
    mutationFn: (serverId: string) =>
      apiClient<TestMCPServerResponse>(`/mcp-servers/${serverId}/test`, { method: 'POST' }),
  })
}

export function useMCPServerBlocklist(serverId: string) {
  return useQuery<ToolBlocklistEntry[]>({
    queryKey: ['mcp-server-blocklist', serverId],
    queryFn: ({ signal }) => apiClient<ToolBlocklistEntry[]>(`/mcp-servers/${serverId}/blocklist`, { signal }),
    enabled: !!serverId,
  })
}

export function useAddBlocklistEntry() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ serverId, toolName, reason }: { serverId: string; toolName: string; reason?: string }) =>
      apiClient<ToolBlocklistEntry>(`/mcp-servers/${serverId}/blocklist`, {
        method: 'POST',
        body: JSON.stringify({ tool_name: toolName, reason: reason ?? '' }),
      }),
    // Returned, so that the change is pending until the tool list shows it.
    onSuccess: (_, vars) =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: ['mcp-server-blocklist', vars.serverId] }),
        queryClient.invalidateQueries({ queryKey: ['mcp-server-tools', vars.serverId] }),
      ]),
  })
}

export function useRemoveBlocklistEntry() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ serverId, toolName }: { serverId: string; toolName: string }) =>
      apiClient<void>(`/mcp-servers/${serverId}/blocklist?tool_name=${encodeURIComponent(toolName)}`, {
        method: 'DELETE',
      }),
    // Returned, so that the change is pending until the tool list shows it.
    onSuccess: (_, vars) =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: ['mcp-server-blocklist', vars.serverId] }),
        queryClient.invalidateQueries({ queryKey: ['mcp-server-tools', vars.serverId] }),
      ]),
  })
}

export function useRefreshMCPServerTools() {
  const queryClient = useQueryClient()
  return useMutation<RefreshToolsResponse, Error, string>({
    networkMode: 'always',
    mutationFn: (serverId: string) =>
      apiClient<RefreshToolsResponse>(`/mcp-servers/${serverId}/refresh-tools`, { method: 'POST' }),
    onSuccess: (_, serverId) => {
      queryClient.invalidateQueries({ queryKey: ['mcp-server-blocklist'] })
      queryClient.invalidateQueries({ queryKey: ['mcp-server-tools', serverId] })
    },
  })
}

export interface MCPToolResponse {
  name: string
  description: string
  blocked: boolean
}

export function useMCPServerTools(serverId: string, enabled = true) {
  return useQuery({
    queryKey: ['mcp-server-tools', serverId],
    queryFn: ({ signal }) =>
      unlessRefused(apiClient<MCPToolResponse[]>(`/mcp-servers/${serverId}/tools`, { signal })),
    staleTime: refusedIsStale,
    enabled: !!serverId && enabled,
  })
}
