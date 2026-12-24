import { useMe } from '../../hooks/useMe'

export const serverPath = (serverId: string): string => `/mcp-servers/${encodeURIComponent(serverId)}`

const LIST_SCOPE_KEY = 'voidllm_mcp_list_scope'

/** Keeps the scope filter of the list for the way back to it, for this user. */
export function rememberListScope(userId: string, scope: string): void {
  sessionStorage.setItem(LIST_SCOPE_KEY, JSON.stringify([userId, scope]))
}

/** The list, with the scope filter this user had last. */
export function useListPath(): string {
  const userId = useMe().data?.id
  const stored = sessionStorage.getItem(LIST_SCOPE_KEY)
  if (!userId || !stored) return '/mcp-servers'
  // Only rememberListScope writes the entry.
  const [owner, scope] = JSON.parse(stored) as [string, string]
  return owner === userId && scope ? `/mcp-servers?scope=${encodeURIComponent(scope)}` : '/mcp-servers'
}
