import { QueryClient } from '@tanstack/react-query'
import { ApiError } from '../api/client'
import { IncompleteListError } from './incompleteList'
import { SessionEndedError } from './session'

/** Application-wide React Query client, shared so non-React code can clear the cache on logout. */
export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: (failureCount: number, error: unknown) =>
        failureCount < 1 &&
        !(error instanceof SessionEndedError) &&
        !(error instanceof IncompleteListError) &&
        !(error instanceof ApiError && error.status !== 0 && error.status < 500),
      staleTime: 30_000,
    },
  },
})
