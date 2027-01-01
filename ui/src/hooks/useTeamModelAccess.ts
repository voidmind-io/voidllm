import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'

export function useTeamModelAccess(orgId: string, teamId: string) {
  return useQuery({
    queryKey: ['team-model-access', orgId, teamId],
    queryFn: ({ signal }) =>
      apiClient<{ models: string[] }>(
        `/orgs/${orgId}/teams/${teamId}/model-access`, { signal },
      ),
    enabled: !!orgId && !!teamId,
  })
}

// The ids travel with the variables: a save that was paused offline runs with the
// newest options of the hook, which may show another team by then.
export function useSetTeamModelAccess() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ orgId, teamId, models }: { orgId: string; teamId: string; models: string[] }) =>
      apiClient<{ models: string[] }>(
        `/orgs/${orgId}/teams/${teamId}/model-access`,
        { method: 'PUT', body: JSON.stringify({ models }) },
      ),
    onSuccess: (saved, { orgId, teamId }) => {
      const key = ['team-model-access', orgId, teamId]
      // Shown also when the refresh fails: the next save starts from this list.
      queryClient.setQueryData(key, saved)
      queryClient.invalidateQueries({ queryKey: key })
      queryClient.invalidateQueries({ queryKey: ['model-options', 'team', orgId, teamId] })
      // The key editor offers what the caller can use.
      queryClient.invalidateQueries({ queryKey: ['available-models'] })
    },
  })
}
