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

export function useSetTeamModelAccess(orgId: string, teamId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    // The team at the start of the save: the hook may show another one when it ends.
    onMutate: () => ({
      key: ['team-model-access', orgId, teamId],
      optionsKey: ['model-options', 'team', orgId, teamId],
    }),
    mutationFn: (models: string[]) =>
      apiClient<{ models: string[] }>(
        `/orgs/${orgId}/teams/${teamId}/model-access`,
        { method: 'PUT', body: JSON.stringify({ models }) },
      ),
    onSuccess: (saved, _sent, { key, optionsKey }) => {
      // Shown also when the refresh fails: the next save starts from this list.
      queryClient.setQueryData(key, saved)
      queryClient.invalidateQueries({ queryKey: key })
      queryClient.invalidateQueries({ queryKey: optionsKey })
      // The key editor offers what the caller can use.
      queryClient.invalidateQueries({ queryKey: ['available-models'] })
    },
  })
}
