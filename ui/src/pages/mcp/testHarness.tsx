/* eslint-disable react-refresh/only-export-components -- test helpers, never hot reloaded */
/** Renders the MCP server routes for tests, as App does. */
import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, Link, Outlet, RouterProvider, useLocation } from 'react-router-dom'
import { ToastProvider } from '../../hooks/useToast'
import { LOCAL_STORAGE_KEY } from '../../lib/constants'
import { resetSessionBinding } from '../../lib/session'
import MCPServerCreatePage from './MCPServerCreatePage'
import MCPServerPage from './MCPServerPage'
import MCPServersListPage from './MCPServersListPage'

function Frame() {
  const location = useLocation()
  return (
    <>
      <Outlet />
      <div data-testid="search">{location.search}</div>
      <Link to="/mcp-servers?oauth=error&code=access_denied">again</Link>
    </>
  )
}

export function renderMCP(entry: string = '/mcp-servers', client?: QueryClient) {
  // The unsaved-changes guard asks only while somebody is signed in.
  resetSessionBinding()
  sessionStorage.clear()
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_test')
  const queryClient =
    client ??
    new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })
  const router = createMemoryRouter(
    [
      {
        element: <Frame />,
        children: [
          { path: '/mcp-servers', element: <MCPServersListPage /> },
          { path: '/mcp-servers/new', element: <MCPServerCreatePage /> },
          { path: '/mcp-servers/:serverId', element: <MCPServerPage /> },
          { path: '*', element: <p>elsewhere</p> },
        ],
      },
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
 * The answer to GET /mcp-servers/:id for a server of the mocked list, so that
 * test data is written once. Returns undefined for every other request.
 */
export function singleServer(method: string, url: string, list: unknown): unknown {
  const match = /^\/api\/v1\/mcp-servers\/([^/?]+)$/.exec(url)
  if (method !== 'GET' || !match || !Array.isArray(list)) return undefined
  return (list as { id: string }[]).find((s) => s.id === decodeURIComponent(match[1]))
}

/** Follows "Add Server" on the list and waits for the form. */
export async function openCreatePage(): Promise<HTMLElement> {
  await userEvent.click(await screen.findByRole('button', { name: /add server/i }))
  await screen.findByRole('textbox', { name: /^name$/i })
  return document.body
}

/** Follows the name of a server in the list and waits for its page. */
export async function openServerPage(name: string): Promise<HTMLElement> {
  await userEvent.click(await screen.findByRole('link', { name }))
  await screen.findByRole('heading', { level: 1, name })
  await screen.findByRole('navigation', { name: 'Server sections' })
  return document.body
}

/**
 * Waits until no request is running or about to start. A page loads in a chain
 * of requests; this follows the chain without a limit on the time it takes.
 */
export async function settled(queryClient: QueryClient): Promise<void> {
  let idle = 0
  while (idle < 5) {
    await flush()
    idle = queryClient.isFetching() === 0 ? idle + 1 : 0
  }
}

/** Lets resolved mock requests and the renders that follow run; waits for no timer. */
export async function flush(): Promise<void> {
  await act(() => new Promise<void>((resolve) => setTimeout(resolve, 0)))
}
