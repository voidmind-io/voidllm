import { useQuery } from '@tanstack/react-query'
import apiClient from '../api/client'

export interface AvailableModelName {
  name: string
  type?: string
  pattern?: boolean
}

/** The models the signed-in caller can use. */
export function useAvailableModels(enabled: boolean) {
  return useQuery({
    queryKey: ['available-models'],
    queryFn: ({ signal }) => apiClient<{ models: AvailableModelName[] }>('/me/available-models', { signal }),
    enabled,
  })
}
