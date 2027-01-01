import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, Outlet, RouterProvider } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { RequireAuth } from '../../App'
import { ToastProvider } from '../../hooks/useToast'
import { LOCAL_STORAGE_KEY } from '../../lib/constants'
import { queryClient } from '../../lib/queryClient'
import KeyCreatePage from './KeyCreatePage'
import { createForm, flush } from './testHarness'
import { PLAINTEXT, serve } from './testServer'

vi.mock('../../components/layout/Shell', () => ({ Shell: () => <Outlet /> }))

// The theme sync's own /me query is noise here.
vi.mock('../../hooks/themeSync', () => ({
  ThemeSync: () => null,
}))

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
  queryClient.clear()
})

describe('a session change in the same tab', () => {
  it('takes the shown key and the form of the previous session away', async () => {
    serve()
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_a')
    const router = createMemoryRouter(
      [{ element: <RequireAuth />, children: [{ path: '/keys/new', element: <KeyCreatePage /> }] }],
      { initialEntries: ['/keys/new'] },
    )
    render(
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <RouterProvider router={router} />
        </ToastProvider>
      </QueryClientProvider>,
    )
    await createForm()
    await userEvent.type(screen.getByRole('textbox', { name: /^name$/i }), 'Old session')
    await userEvent.click(screen.getByRole('button', { name: 'Create Key' }))
    expect(await screen.findByText(PLAINTEXT)).toBeInTheDocument()

    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_b')
    act(() => {
      window.dispatchEvent(new StorageEvent('storage', { key: LOCAL_STORAGE_KEY }))
    })
    await createForm()
    await flush()
    expect(document.body.textContent).not.toContain(PLAINTEXT)
    expect(screen.getByRole('textbox', { name: /^name$/i })).toHaveValue('')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})
