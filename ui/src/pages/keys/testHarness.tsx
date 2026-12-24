/** Renders the key routes for tests, as App does. */
import { act, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { ToastProvider } from '../../hooks/useToast'
import { LOCAL_STORAGE_KEY } from '../../lib/constants'
import { resetSessionBinding } from '../../lib/session'
import KeyCreatePage from './KeyCreatePage'
import KeyPage from './KeyPage'
import KeysListPage from './KeysListPage'

export function renderKeys(entry: string = '/keys', history: string[] = [], cachedAccount?: object) {
  // The unsaved-changes guard asks only while somebody is signed in.
  resetSessionBinding()
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_test')
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  if (cachedAccount) queryClient.setQueryData(['me'], cachedAccount)
  const router = createMemoryRouter(
    [
      { path: '/keys', element: <KeysListPage /> },
      { path: '/keys/new', element: <KeyCreatePage /> },
      { path: '/keys/:keyId', element: <KeyPage /> },
      { path: '*', element: <p>elsewhere</p> },
    ],
    { initialEntries: [...history, entry] },
  )
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <RouterProvider router={router} />
      </ToastProvider>
    </QueryClientProvider>,
  )
  return { ...view, router, queryClient }
}

/** Waits for the create form, which needs the account. */
export async function createForm(): Promise<void> {
  await screen.findByRole('textbox', { name: /^name$/i })
}

/** Waits for the page of a key. */
export async function keyPage(name: string = 'Prod Key'): Promise<void> {
  await screen.findByRole('heading', { level: 1, name })
}

/** Lets resolved mock requests and the renders that follow run; waits for no timer. */
export async function flush(): Promise<void> {
  await act(() => new Promise<void>((resolve) => setTimeout(resolve, 0)))
}
