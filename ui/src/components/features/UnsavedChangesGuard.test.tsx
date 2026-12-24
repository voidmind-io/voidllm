import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { RequireAuth } from '../../App'
import { ToastProvider } from '../../hooks/useToast'
import { LOCAL_STORAGE_KEY, SESSION_EXPIRY_KEY } from '../../lib/constants'
import { clearSession } from '../../lib/session'
import { UnsavedChangesGuard } from './UnsavedChangesGuard'

vi.mock('../layout/Shell', async () => {
  const { Outlet } = await import('react-router-dom')
  return { Shell: () => <Outlet /> }
})

function Form() {
  const [dirty, setDirty] = useState(false)
  return (
    <form>
      <button type="button" onClick={() => setDirty(true)}>
        Edit
      </button>
      <button type="button" onClick={() => setDirty(false)}>
        Save
      </button>
      <UnsavedChangesGuard when={dirty} />
    </form>
  )
}

const QUESTION = { name: 'Discard changes?' }

function renderForm() {
  const router = createMemoryRouter(
    [
      {
        element: <RequireAuth />,
        children: [
          { path: '/', element: <div>home</div> },
          { path: '/form', element: <Form /> },
          { path: '/other', element: <div>other page</div> },
        ],
      },
      { path: '/login', element: <div>login page</div> },
    ],
    { initialEntries: ['/', '/form'], initialIndex: 1 },
  )
  render(
    <ToastProvider>
      <RouterProvider router={router} />
    </ToastProvider>,
  )
  return router
}

type Router = ReturnType<typeof renderForm>

const go = (router: Router, to: string | number) =>
  act(async () => {
    await (typeof to === 'number' ? router.navigate(to) : router.navigate(to))
  })

/** True when the browser would ask before unloading the page. */
function unloadHeldBack(): boolean {
  const event = new Event('beforeunload', { cancelable: true })
  window.dispatchEvent(event)
  return event.defaultPrevented
}

const click = (name: string) => userEvent.click(screen.getByRole('button', { name }))

beforeEach(() => {
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_x')
})

afterEach(() => {
  vi.useRealTimers()
  localStorage.clear()
})

describe('UnsavedChangesGuard', () => {
  it('lets a clean page go', async () => {
    const router = renderForm()
    expect(unloadHeldBack()).toBe(false)
    await go(router, '/other')
    expect(screen.getByText('other page')).toBeInTheDocument()
  })

  it('stays on cancel and asks again next time', async () => {
    const router = renderForm()
    await click('Edit')
    await go(router, '/other')
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    await click('Cancel')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/form')
    await go(router, '/other')
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
  })

  it('stays on Escape', async () => {
    const router = renderForm()
    await click('Edit')
    await go(router, '/other')
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/form')
  })

  it('leaves on confirm', async () => {
    const router = renderForm()
    await click('Edit')
    await go(router, '/other?x=1#y')
    await click('Discard changes')
    expect(screen.getByText('other page')).toBeInTheDocument()
    expect(router.state.location.search).toBe('?x=1')
    expect(router.state.location.hash).toBe('#y')
  })

  it('holds back the back button', async () => {
    const router = renderForm()
    await click('Edit')
    await go(router, -1)
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    await click('Discard changes')
    expect(screen.getByText('home')).toBeInTheDocument()
  })

  it('ignores query and hash changes on the same page', async () => {
    const router = renderForm()
    await click('Edit')
    await go(router, '/form?tab=2')
    await go(router, '/form?tab=2#limits')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(router.state.location.hash).toBe('#limits')
  })

  it('does not ask once saved', async () => {
    const router = renderForm()
    await click('Edit')
    await click('Save')
    expect(unloadHeldBack()).toBe(false)
    await go(router, '/other')
    expect(screen.getByText('other page')).toBeInTheDocument()
  })

  it('leaves by itself when the save finishes while it is asking', async () => {
    const router = renderForm()
    await click('Edit')
    await go(router, '/other')
    // The dialog is modal for a user; this stands for a request that returns.
    await click('Save')
    expect(screen.getByText('other page')).toBeInTheDocument()
  })

  it('holds back reload and tab close while dirty', async () => {
    renderForm()
    await click('Edit')
    expect(unloadHeldBack()).toBe(true)
  })

  it('does not hold back the page load after logout', async () => {
    const router = renderForm()
    await click('Edit')
    clearSession()
    expect(unloadHeldBack()).toBe(false)
    await go(router, '/login')
    expect(screen.getByText('login page')).toBeInTheDocument()
  })

  it('does not hold back once another tab changed the session', async () => {
    renderForm()
    await click('Edit')
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_other')
    expect(unloadHeldBack()).toBe(false)
  })

  it('does not hold back the redirect when the session expires', () => {
    vi.useFakeTimers()
    localStorage.setItem(SESSION_EXPIRY_KEY, new Date(Date.now() + 2_000).toISOString())
    const router = renderForm()
    act(() => screen.getByRole('button', { name: 'Edit' }).click())
    act(() => {
      vi.advanceTimersByTime(3_000)
    })
    expect(router.state.location.pathname).toBe('/login')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('closes the question when the session expires while it is open', async () => {
    vi.useFakeTimers()
    localStorage.setItem(SESSION_EXPIRY_KEY, new Date(Date.now() + 2_000).toISOString())
    const router = renderForm()
    act(() => screen.getByRole('button', { name: 'Edit' }).click())
    await go(router, '/other')
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3_000)
    })
    expect(router.state.location.pathname).toBe('/login')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})
