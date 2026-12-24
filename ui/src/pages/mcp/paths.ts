export const serverPath = (serverId: string): string => `/mcp-servers/${encodeURIComponent(serverId)}`

const LIST_SCOPE_KEY = 'voidllm_mcp_list_scope'

/** Keeps the scope filter of the list for the way back to it. */
export function rememberListScope(scope: string): void {
  sessionStorage.setItem(LIST_SCOPE_KEY, scope)
}

/** The list, with the scope filter it had last. */
export function listPath(): string {
  const scope = sessionStorage.getItem(LIST_SCOPE_KEY)
  return scope ? `/mcp-servers?scope=${encodeURIComponent(scope)}` : '/mcp-servers'
}
