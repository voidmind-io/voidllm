import { useQuery, useMutation, useQueryClient, type QueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'

export interface AvailableMCPServer {
  id: string
  name: string
  alias: string
}

export function useAvailableGlobalMCPServers(orgId: string) {
  return useQuery({
    queryKey: ['available-mcp-servers', orgId],
    queryFn: ({ signal }) =>
      apiClient<AvailableMCPServer[]>(`/orgs/${orgId}/available-mcp-servers`, { signal }),
    enabled: !!orgId,
  })
}

/** A changed grant changes which tools and sign-ins the API answers. */
function invalidateGrantedUse(queryClient: QueryClient): void {
  queryClient.invalidateQueries({ queryKey: ['mcp-server-tools'] })
  queryClient.invalidateQueries({ queryKey: ['mcp-oauth-connection'] })
}

export function useOrgMCPAccess(orgId: string) {
  return useQuery({
    queryKey: ['mcp-access', 'org', orgId],
    queryFn: ({ signal }) =>
      apiClient<{ servers: string[] }>(`/orgs/${orgId}/mcp-access`, { signal }),
    enabled: !!orgId,
  })
}

// The ids travel with the variables: a save that was paused offline runs with the
// newest options of the hook, which may show another organization or team by then.
export function useSetOrgMCPAccess() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ orgId, servers }: { orgId: string; servers: string[] }) =>
      apiClient<{ servers: string[] }>(`/orgs/${orgId}/mcp-access`, {
        method: 'PUT',
        body: JSON.stringify({ servers }),
      }),
    onSuccess: (saved, { orgId }) => {
      // Shown also when the refresh fails: the next save starts from this list.
      queryClient.setQueryData(['mcp-access', 'org', orgId], saved)
      queryClient.invalidateQueries({ queryKey: ['mcp-access', 'org', orgId] })
      invalidateGrantedUse(queryClient)
    },
  })
}

export function useTeamMCPAccess(orgId: string, teamId: string) {
  return useQuery({
    queryKey: ['mcp-access', 'team', orgId, teamId],
    queryFn: ({ signal }) =>
      apiClient<{ servers: string[] }>(
        `/orgs/${orgId}/teams/${teamId}/mcp-access`, { signal },
      ),
    enabled: !!orgId && !!teamId,
  })
}

export function useSetTeamMCPAccess() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ orgId, teamId, servers }: { orgId: string; teamId: string; servers: string[] }) =>
      apiClient<{ servers: string[] }>(
        `/orgs/${orgId}/teams/${teamId}/mcp-access`,
        { method: 'PUT', body: JSON.stringify({ servers }) },
      ),
    onSuccess: (saved, { orgId, teamId }) => {
      const key = ['mcp-access', 'team', orgId, teamId]
      // Shown also when the refresh fails: the next save starts from this list.
      queryClient.setQueryData(key, saved)
      queryClient.invalidateQueries({ queryKey: key })
      invalidateGrantedUse(queryClient)
    },
  })
}
