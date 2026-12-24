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

export function useSetOrgMCPAccess(orgId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (servers: string[]) =>
      apiClient<{ servers: string[] }>(`/orgs/${orgId}/mcp-access`, {
        method: 'PUT',
        body: JSON.stringify({ servers }),
      }),
    onSuccess: () => {
      queryClient.invalidateQueries({
        queryKey: ['mcp-access', 'org', orgId],
      })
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

export function useSetTeamMCPAccess(orgId: string, teamId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (servers: string[]) =>
      apiClient<{ servers: string[] }>(
        `/orgs/${orgId}/teams/${teamId}/mcp-access`,
        { method: 'PUT', body: JSON.stringify({ servers }) },
      ),
    onSuccess: () => {
      queryClient.invalidateQueries({
        queryKey: ['mcp-access', 'team', orgId, teamId],
      })
      invalidateGrantedUse(queryClient)
    },
  })
}
