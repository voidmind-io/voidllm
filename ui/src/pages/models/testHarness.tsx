/** Renders the model routes for tests, as App does. */
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { ToastProvider } from '../../hooks/useToast'
import { LOCAL_STORAGE_KEY } from '../../lib/constants'
import { resetSessionBinding } from '../../lib/session'
import ModelCreatePage from './ModelCreatePage'
import ModelPage from './ModelPage'
import ModelsListPage from './ModelsListPage'

export function renderModels(entry: string = '/models') {
  // The unsaved-changes guard asks only while somebody is signed in.
  resetSessionBinding()
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_test')
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const router = createMemoryRouter(
    [
      { path: '/models', element: <ModelsListPage /> },
      { path: '/models/new', element: <ModelCreatePage /> },
      { path: '/models/:modelId', element: <ModelPage /> },
      { path: '*', element: <p>elsewhere</p> },
    ],
    { initialEntries: [entry] },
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

/**
 * The answer to GET /models/:id for a model of the mocked list, so that test
 * data is written once. Returns undefined for every other request.
 */
export function singleModel(method: string, url: string, list: unknown): unknown {
  const match = /^\/api\/v1\/models\/([^/?]+)$/.exec(url)
  if (method !== 'GET' || !match || match[1] === 'health') return undefined
  const data = (list as { data?: { id: string }[] } | undefined)?.data
  return data?.find((m) => m.id === decodeURIComponent(match[1]))
}

/** Follows "Add Model" on the list and waits for the form and the license. */
export async function openCreatePage(): Promise<HTMLElement> {
  await userEvent.click(screen.getByRole('button', { name: /add model/i }))
  await screen.findByRole('textbox', { name: /^name$/i })
  await waitFor(() => {
    const calls = (fetch as unknown as { mock: { calls: unknown[][] } }).mock.calls
    expect(calls.some((c) => String(c[0]).includes('/api/v1/license'))).toBe(true)
  })
  return document.body
}

/** Follows "Edit model" in the list row of the model and waits for its page. */
export async function openModelPage(name: string): Promise<HTMLElement> {
  const row = (await screen.findByText(name)).closest('tr')
  if (!row) throw new Error(`Could not find table row for model "${name}"`)
  await userEvent.click(row.querySelector('[title="Edit model"]') as HTMLElement)
  await screen.findByRole('textbox', { name: /^name$/i })
  return document.body
}

/**
 * Lets everything already due run: resolved mock requests and the renders that
 * follow. For checks that something does not happen; it waits for no timer.
 */
export async function flush(): Promise<void> {
  await act(() => new Promise<void>((resolve) => setTimeout(resolve, 0)))
}
