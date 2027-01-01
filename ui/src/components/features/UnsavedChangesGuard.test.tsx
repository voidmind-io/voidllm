import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { createBrowserRouter, RouterProvider, useNavigate } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { RequireAuth } from '../../App'
import { ToastProvider } from '../../hooks/useToast'
import { useUnsavedChanges } from '../../hooks/useUnsavedChanges'
import { LOCAL_STORAGE_KEY } from '../../lib/constants'
import { queryClient } from '../../lib/queryClient'
import { clearSession } from '../../lib/session'
import { ThemeProvider } from '../../lib/theme'
import { UnsavedChangesGuard } from './UnsavedChangesGuard'

// A real browser router with the real layout: history entries, the skip link,
// the drawer and the logout button are what is under test.

function Form() {
  const [dirty, setDirty] = useState(false)
  const [saving, setSaving] = useState(false)
  const guard = useUnsavedChanges(dirty, saving)
  const navigate = useNavigate()
  const step = (label: string, run: () => void) => (
    <button type="button" onClick={run}>
      {label}
    </button>
  )
  return (
    <form>
      {step('Edit', () => setDirty(true))}
      {step('Undo edit', () => setDirty(false))}
      {step('Start save', () => setSaving(true))}
      {step('Save succeeds', () => {
        guard.saved()
        setSaving(false)
        setDirty(false)
      })}
      {step('Save fails', () => setSaving(false))}
      {step('Create', () => {
        guard.saved()
        void navigate('/other')
      })}
      {step('Create here', () => {
        guard.saved()
        void navigate('/form?created=1')
      })}
      <UnsavedChangesGuard guard={guard} />
    </form>
  )
}

const QUESTION = { name: 'Discard changes?' }
const WAITING = { name: 'Saving changes' }

let router: ReturnType<typeof createBrowserRouter>

/** Lets history traversal, which is asynchronous, finish. */
const settle = () => act(() => new Promise<void>((resolve) => setTimeout(resolve, 30)))

const go = async (to: string) => {
  await act(async () => {
    await router.navigate(to)
  })
}

const back = async () => {
  window.history.back()
  await settle()
  await settle()
}

const address = () => window.location.pathname + window.location.search + window.location.hash

/** The dialogs are modal, so buttons behind them are clicked directly. */
const click = async (name: string) => {
  await act(async () => screen.getByRole('button', { name }).click())
}

/** True when the browser would ask before unloading the page. */
function unloadHeldBack(): boolean {
  const event = new Event('beforeunload', { cancelable: true })
  window.dispatchEvent(event)
  return event.defaultPrevented
}

async function renderForm() {
  window.history.replaceState(null, '', '/')
  router = createBrowserRouter([
    {
      element: <RequireAuth />,
      children: [
        { path: '/', element: <div>home</div> },
        { path: '/form', element: <Form /> },
        { path: '/other', element: <div>other page</div> },
        { path: '/third', element: <div>third page</div> },
      ],
    },
    { path: '/login', element: <div>login page</div> },
  ])
  render(
    <ThemeProvider>
      <ToastProvider>
        <RouterProvider router={router} />
      </ToastProvider>
    </ThemeProvider>,
  )
  await go('/form')
}

async function renderEdited() {
  await renderForm()
  await click('Edit')
}

beforeEach(() => {
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_x')
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => new Response('{"features":[]}', { headers: { 'Content-Type': 'application/json' } })),
  )
})

afterEach(() => {
  router.dispose()
  vi.unstubAllGlobals()
  localStorage.clear()
  queryClient.clear()
})

describe('leaving an edited page', () => {
  it('lets a clean page go', async () => {
    await renderForm()
    expect(unloadHeldBack()).toBe(false)
    await go('/other')
    expect(screen.getByText('other page')).toBeInTheDocument()
  })

  it('stays on cancel and asks again next time', async () => {
    await renderEdited()
    await go('/other')
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    await click('Cancel')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(address()).toBe('/form')
    await go('/other')
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
  })

  it('stays on Escape', async () => {
    await renderEdited()
    await go('/other')
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(address()).toBe('/form')
  })

  it('leaves on confirm, with query and hash', async () => {
    await renderEdited()
    await go('/other?x=1#y')
    await click('Discard changes')
    expect(screen.getByText('other page')).toBeInTheDocument()
    expect(address()).toBe('/other?x=1#y')
  })

  it('holds back the back button', async () => {
    await renderEdited()
    await back()
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    expect(address()).toBe('/form')
    await click('Discard changes')
    await settle()
    expect(screen.getByText('home')).toBeInTheDocument()
    expect(address()).toBe('/')
  })

  it('still holds back the back button after the skip link was used', async () => {
    await renderForm()
    await go('/')
    await userEvent.click(screen.getByRole('link', { name: 'Skip to content' }))
    await settle()
    expect(screen.getByRole('main')).toHaveFocus()
    expect(address()).toBe('/')
    await go('/form')
    await click('Edit')
    await back()
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    expect(address()).toBe('/form')
  })

  it('ignores query and hash changes on the same page', async () => {
    await renderEdited()
    await go('/form?tab=2')
    await go('/form?tab=2#limits')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(address()).toBe('/form?tab=2#limits')
  })

  it('goes to the page asked for last', async () => {
    await renderEdited()
    await go('/other')
    await go('/third')
    await click('Discard changes')
    expect(screen.getByText('third page')).toBeInTheDocument()
  })

  it('keeps the question open through a query or hash change', async () => {
    await renderEdited()
    await go('/other')
    await go('/form?tab=2')
    await go('/form#limits')
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    await click('Discard changes')
    expect(screen.getByText('other page')).toBeInTheDocument()
  })

  it('keeps the question open through Back within the same page', async () => {
    await renderForm()
    await go('/form?tab=2')
    await click('Edit')
    await go('/other')
    await back()
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    expect(address()).toBe('/form?tab=2')
    await click('Discard changes')
    expect(screen.getByText('other page')).toBeInTheDocument()
  })

  it('starts over after a history entry of its own closed the question', async () => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    await renderEdited()
    await go('/other')
    // As typed into the address bar: the router cannot hold this one back.
    window.location.hash = 'typed'
    await settle()
    await go('/form#again')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(address()).toBe('/form#again')
  })

  it('waits for no undo of a history entry the router cannot hold back', async () => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    await renderEdited()
    await go('/other')
    const listen = vi.spyOn(window, 'addEventListener')
    window.location.hash = 'typed'
    await settle()
    expect(listen.mock.calls.filter(([type]) => type === 'popstate')).toEqual([])
    listen.mockRestore()
  })

  it('keeps asking when the edit goes away without a save', async () => {
    await renderEdited()
    await go('/other')
    await click('Undo edit')
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    expect(address()).toBe('/form')
  })

  it('closes the drawer for the question', async () => {
    vi.stubGlobal('matchMedia', () => ({
      matches: false,
      addEventListener: () => {},
      removeEventListener: () => {},
    }))
    await renderEdited()
    await userEvent.click(screen.getByRole('button', { name: 'Open menu' }))
    await userEvent.click(screen.getByRole('link', { name: 'Dashboard' }))
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    expect(screen.queryByRole('dialog', { name: 'Menu' })).not.toBeInTheDocument()

    await click('Cancel')
    await userEvent.click(screen.getByRole('button', { name: 'Open menu' }))
    await back()
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    expect(screen.queryByRole('dialog', { name: 'Menu' })).not.toBeInTheDocument()
  })
})

describe('leaving while a save runs', () => {
  async function blockedWhileSaving() {
    await renderEdited()
    await click('Start save')
    await go('/other')
    expect(screen.getByRole('dialog', WAITING)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Discard changes' })).not.toBeInTheDocument()
  }

  it('goes on once the save succeeds', async () => {
    await blockedWhileSaving()
    await click('Save succeeds')
    expect(screen.getByText('other page')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('asks again when the save fails', async () => {
    await blockedWhileSaving()
    await click('Save fails')
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
    expect(address()).toBe('/form')
  })

  it('stays after a successful save when the user chose to stay', async () => {
    await blockedWhileSaving()
    await click('Stay on this page')
    await click('Save succeeds')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(address()).toBe('/form')
    // The form got to apply the result, so nothing is left to lose.
    expect(unloadHeldBack()).toBe(false)
  })

  it('lets a create page move on right after saving', async () => {
    await renderEdited()
    await click('Create')
    expect(screen.getByText('other page')).toBeInTheDocument()
  })

  it('passes only the one navigation right after saving', async () => {
    await renderEdited()
    await click('Create here')
    await go('/other')
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
  })

  it('goes on when the save returns before the blocked navigation is rendered', async () => {
    await renderEdited()
    await click('Start save')
    // One act: nothing renders between the navigation and the response.
    await act(async () => {
      void router.navigate('/other')
      screen.getByRole('button', { name: 'Save succeeds' }).click()
    })
    expect(screen.getByText('other page')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('guards the next edit after a save', async () => {
    await renderEdited()
    await click('Start save')
    await click('Save succeeds')
    await click('Edit')
    await go('/other')
    expect(screen.getByRole('dialog', QUESTION)).toBeInTheDocument()
  })

  it('does not ask after a successful save', async () => {
    await renderEdited()
    await click('Start save')
    await click('Save succeeds')
    expect(unloadHeldBack()).toBe(false)
    await go('/other')
    expect(screen.getByText('other page')).toBeInTheDocument()
  })
})

describe('leaving the document or the session', () => {
  it('holds back reload and tab close while dirty', async () => {
    await renderEdited()
    expect(unloadHeldBack()).toBe(true)
  })

  it('does not hold back the page load of the Logout button', async () => {
    await renderEdited()
    // jsdom cannot load a page and reports the assignment as not implemented.
    await userEvent.click(screen.getByRole('button', { name: 'Logout' }))
    await waitFor(() => expect(localStorage.getItem(LOCAL_STORAGE_KEY)).toBeNull())
    expect(unloadHeldBack()).toBe(false)
  })

  it('does not hold back once another tab changed the session', async () => {
    await renderEdited()
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_other')
    expect(unloadHeldBack()).toBe(false)
  })

  it('leaves the login address when the session ends before a blocked Back is undone', async () => {
    await renderEdited()
    // Runs after the router has asked for the undo and before it arrives.
    window.addEventListener('popstate', () => clearSession(), { once: true })
    await back()
    expect(address()).toBe('/login?next=%2Fform')
  })
})
