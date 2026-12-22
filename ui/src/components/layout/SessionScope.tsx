import { useState } from 'react'
import type { ReactNode } from 'react'
import { MutationCache, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { SessionToasts } from '../../hooks/useToast'
import { queryClient } from '../../lib/queryClient'
import { captureSession, SessionEndedError } from '../../lib/session'

/**
 * A client that shares the application's query cache but has its own mutations,
 * which are refused once the session it was created in has ended. A handler of
 * that session that is still running, such as a rollback, then sends nothing
 * with the token of the next one.
 */
function createSessionClient(): QueryClient {
  const ended = captureSession()
  return new QueryClient({
    queryCache: queryClient.getQueryCache(),
    mutationCache: new MutationCache({
      onMutate: () => {
        if (ended()) throw new SessionEndedError()
      },
    }),
    defaultOptions: queryClient.getDefaultOptions(),
  })
}

/** Scope of one signed-in session. Remount it when the session changes. */
export function SessionScope({ children }: { children: ReactNode }) {
  const [client] = useState(createSessionClient)
  return (
    <QueryClientProvider client={client}>
      <SessionToasts>{children}</SessionToasts>
    </QueryClientProvider>
  )
}
