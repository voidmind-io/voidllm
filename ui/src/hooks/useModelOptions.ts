import { useQuery } from '@tanstack/react-query'
import apiClient from '../api/client'

/** A model that can be put on an allowlist. */
export interface ModelOption {
  name: string
  provider: string
  is_pattern: boolean
}

interface ModelOptions {
  models: ModelOption[]
}

/** The models the organization allowlist accepts. */
export function useOrgModelOptions(orgId: string) {
  return useQuery({
    queryKey: ['model-options', 'org', orgId],
    queryFn: ({ signal }) => apiClient<ModelOptions>(`/orgs/${orgId}/model-access/options`, { signal }),
    enabled: !!orgId,
  })
}

/** The models the allowlist of one team accepts, which the organization allowlist narrows. */
export function useTeamModelOptions(orgId: string, teamId: string) {
  return useQuery({
    queryKey: ['model-options', 'team', orgId, teamId],
    queryFn: ({ signal }) =>
      apiClient<ModelOptions>(`/orgs/${orgId}/teams/${teamId}/model-access/options`, { signal }),
    enabled: !!orgId && !!teamId,
  })
}
