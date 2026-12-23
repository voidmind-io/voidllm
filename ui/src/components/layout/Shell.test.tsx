import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { BrowserRouter, Route, Routes, useLocation, useNavigate } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { Shell } from './Shell'
import { Dialog } from '../ui/Dialog'
import { Select } from '../ui/Select'
import { ToastProvider, useToast } from '../../hooks/useToast'
import { LOCAL_STORAGE_KEY } from '../../lib/constants'

const DESKTOP_QUERY = '(min-width: 64rem)'

let width = 390
const widthListeners = new Set<() => void>()

/** Answers each query from its own breakpoint, like a browser would. */
function matchMediaStub(query: string) {
  const min = /^\(min-width: (\d+)rem\)$/.exec(query)
  return {
    get matches() {
      return min !== null && width >= Number(min[1]) * 16
    },
    media: query,
    addEventListener: (_: string, listener: () => void) => {
      if (query === DESKTOP_QUERY) widthListeners.add(listener)
    },
    removeEventListener: (_: string, listener: () => void) => widthListeners.delete(listener),
  }
}

function resizeToDesktop() {
  width = 1280
  act(() => widthListeners.forEach((listener) => listener()))
}

/** Lets a test open a dialog or raise a toast as a late response would. */
const page = {
  openDialog: () => {},
  closeDialog: () => {},
  toast: () => {},
}

function mockFetch(me: Record<string, unknown>) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      let body: unknown = { id: 'u1', email: 'a@example.com', display_name: 'A', role: 'member', is_system_admin: false, ...me }
      if (url.endsWith('/license')) body = { plan: 'free', features: [] }
      if (url.endsWith('/system/update-check')) body = { current_version: '1.0.0', needs_update: false }
      return new Response(JSON.stringify(body), { status: 200 })
    }),
  )
}

function Page() {
  const [dialog, setDialog] = useState(false)
  const [team, setTeam] = useState('a')
  const { toast } = useToast()
  const { pathname } = useLocation()
  const navigate = useNavigate()
  useEffect(() => {
    page.openDialog = () => act(() => setDialog(true))
    page.closeDialog = () => act(() => setDialog(false))
    page.toast = () => act(() => void toast({ variant: 'error', message: 'It failed' }))
  }, [toast])
  return (
    <>
      <p>at {pathname}</p>
      <button onClick={() => navigate('/elsewhere')}>Elsewhere</button>
      <Dialog open={dialog} onClose={() => setDialog(false)} title="Key created">
        <Select
          label="Team"
          searchable
          value={team}
          onChange={setTeam}
          options={[{ value: 'a', label: 'Alpha' }, { value: 'b', label: 'Beta' }]}
        />
      </Dialog>
    </>
  )
}

function renderShell(me: Record<string, unknown> = {}) {
  mockFetch(me)
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <BrowserRouter>
          <Routes>
            <Route element={<Shell />}>
              <Route path="*" element={<Page />} />
            </Route>
          </Routes>
        </BrowserRouter>
      </ToastProvider>
    </QueryClientProvider>,
  )
}

const menuButton = () => screen.getByRole('button', { name: 'Open menu' })
const drawer = () => screen.queryByRole('dialog', { name: 'Menu' })
const keyDialog = () => screen.queryByRole('dialog', { name: 'Key created' })
const main = () => screen.getByRole('main', { hidden: true })

async function openMenu() {
  await userEvent.click(menuButton())
  return screen.findByRole('dialog', { name: 'Menu' })
}

async function expectClosed() {
  await waitFor(() => expect(drawer()).not.toBeInTheDocument())
  expect(menuButton()).toHaveAttribute('aria-expanded', 'false')
  expect(menuButton()).toHaveFocus()
  expect(document.body.style.overflow).toBe('')
  expect(main()).not.toHaveAttribute('inert')
}

async function goBack() {
  act(() => window.history.back())
}

/** A move of the history is over once its popstate has been handled. */
async function traverse(delta: number) {
  await act(async () => {
    const moved = new Promise((resolve) => window.addEventListener('popstate', resolve, { once: true }))
    window.history.go(delta)
    await moved
  })
}

beforeEach(() => {
  width = 390
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_x')
  vi.stubGlobal('matchMedia', matchMediaStub)
  // Two entries, so that a test can see where "back" ends up.
  window.history.pushState(null, '', '/playground')
  window.history.pushState(null, '', '/')
})

afterEach(() => {
  widthListeners.clear()
  vi.unstubAllGlobals()
  localStorage.clear()
})

describe('Shell navigation drawer', () => {
  it('leaves the page usable and shows one navigation while closed', () => {
    renderShell()
    expect(drawer()).not.toBeInTheDocument()
    expect(screen.getAllByRole('navigation')).toHaveLength(1)
    expect(screen.getByRole('main')).not.toHaveAttribute('inert')
    expect(document.body.style.overflow).toBe('')
    expect(menuButton()).toHaveAttribute('aria-expanded', 'false')
  })

  it('opens the sidebar as a modal dialog and takes the page out of reach', async () => {
    renderShell()
    const button = menuButton()
    const dialog = await openMenu()
    expect(button).toHaveAttribute('aria-expanded', 'true')
    expect(button).toHaveAttribute('aria-controls', dialog.id)
    expect(dialog).toHaveAttribute('aria-modal', 'true')
    expect(within(dialog).getByRole('navigation')).toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: 'Close menu' })).toHaveFocus()
    expect(screen.getByRole('main', { hidden: true })).toHaveAttribute('inert')
    expect(button.closest('header')).toHaveAttribute('inert')
    expect(document.body.style.overflow).toBe('hidden')
  })

  it('keeps focus inside the drawer', async () => {
    renderShell()
    const dialog = await openMenu()
    const items = [...dialog.querySelectorAll<HTMLElement>('a[href], button')]
    const last = items[items.length - 1]
    last.focus()
    await userEvent.tab()
    expect(items[0]).toHaveFocus()
    await userEvent.tab({ shift: true })
    expect(last).toHaveFocus()
  })

  it.each([
    ['Escape', () => userEvent.keyboard('{Escape}')],
    ['the close button', () => userEvent.click(screen.getByRole('button', { name: 'Close menu' }))],
    ['a click on the background', () => userEvent.click(screen.getByTestId('drawer-backdrop'))],
    ['a link to another page', () => userEvent.click(screen.getByRole('link', { name: 'Playground' }))],
    ['the link to the current page', () => userEvent.click(screen.getByRole('link', { name: 'Dashboard' }))],
    ['the profile link', () => userEvent.click(screen.getByRole('link', { name: 'Profile' }))],
  ])('closes on %s and returns focus', async (_, close) => {
    renderShell()
    await openMenu()
    await close()
    await expectClosed()
  })

  it('closes on browser back and stays on the page', async () => {
    renderShell()
    await openMenu()
    await goBack()
    await expectClosed()
    expect(screen.getByText('at /')).toBeInTheDocument()
  })

  it('leaves no entry behind once closed another way', async () => {
    renderShell()
    await openMenu()
    await userEvent.keyboard('{Escape}')
    await expectClosed()
    await traverse(-1)
    expect(screen.getByText('at /playground')).toBeInTheDocument()
  })

  it('does not reopen on browser forward', async () => {
    renderShell()
    await openMenu()
    await userEvent.keyboard('{Escape}')
    await expectClosed()
    await traverse(1)
    // The entry of the drawer is left again at once.
    await waitFor(() => expect(window.history.state?.usr?.navigationDrawer).toBeUndefined())
    expect(drawer()).not.toBeInTheDocument()
    await traverse(-1)
    expect(screen.getByText('at /playground')).toBeInTheDocument()
  })

  it('gives a page reached from the drawer a single entry', async () => {
    renderShell()
    await openMenu()
    await userEvent.click(screen.getByRole('link', { name: 'Keys' }))
    await screen.findByText('at /keys')
    await traverse(-1)
    expect(screen.getByText('at /')).toBeInTheDocument()
  })

  it('leaves the drawer entry when the page is loaded again on it', async () => {
    window.history.pushState({ usr: { navigationDrawer: 'gone' }, key: 'stale', idx: 3 }, '', '/')
    renderShell()
    await waitFor(() => expect(window.history.state?.usr?.navigationDrawer).toBeUndefined())
    expect(drawer()).not.toBeInTheDocument()
    expect(screen.getByText('at /')).toBeInTheDocument()
  })

  it('goes back only once when closed twice in a row', async () => {
    renderShell()
    await openMenu()
    act(() => {
      fireEvent.keyDown(document.body, { key: 'Escape' })
      fireEvent.keyDown(document.body, { key: 'Escape' })
    })
    await expectClosed()
    expect(screen.getByText('at /')).toBeInTheDocument()
  })

  it('closes when the window grows to desktop width and focuses the content', async () => {
    renderShell()
    await openMenu()
    resizeToDesktop()
    await waitFor(() => expect(drawer()).not.toBeInTheDocument())
    expect(main()).not.toHaveAttribute('inert')
    expect(main()).toHaveFocus()
    expect(document.body.style.overflow).toBe('')
    expect(widthListeners.size).toBe(0)
  })

  it('closes at once when the window is already wide as it opens', async () => {
    renderShell()
    width = 1280
    await userEvent.click(menuButton())
    await waitFor(() => expect(main()).toHaveFocus())
    expect(drawer()).not.toBeInTheDocument()
  })

  it('unlocks the page when a dialog appears over the drawer and both close', async () => {
    renderShell()
    await openMenu()
    page.openDialog()
    // The drawer goes first, the dialog that came later stays.
    resizeToDesktop()
    await waitFor(() => expect(drawer()).not.toBeInTheDocument())
    expect(keyDialog()).toBeInTheDocument()
    expect(document.body.style.overflow).toBe('hidden')
    page.closeDialog()
    expect(document.body.style.overflow).toBe('')
  })

  it('gives Escape to the dialog over the drawer only', async () => {
    renderShell()
    await openMenu()
    page.openDialog()
    await userEvent.keyboard('{Escape}')
    expect(keyDialog()).not.toBeInTheDocument()
    expect(drawer()).toBeInTheDocument()
    expect(document.body.style.overflow).toBe('hidden')
    await userEvent.keyboard('{Escape}')
    await expectClosed()
  })

  it('keeps the dialog over the drawer on browser back', async () => {
    renderShell()
    await openMenu()
    page.openDialog()
    await waitFor(() => expect(keyDialog()!.contains(document.activeElement)).toBe(true))
    await goBack()
    await waitFor(() => expect(drawer()).not.toBeInTheDocument())
    expect(keyDialog()).toBeInTheDocument()
    expect(keyDialog()!.contains(document.activeElement)).toBe(true)
  })

  it('closes only an open select inside a dialog on Escape', async () => {
    renderShell()
    page.openDialog()
    // The dialog and the menu move focus a frame after they open.
    await waitFor(() => expect(screen.getByRole('button', { name: 'Close' })).toHaveFocus())
    await userEvent.click(screen.getByRole('combobox'))
    await waitFor(() => expect(screen.getByPlaceholderText('Search...')).toHaveFocus())
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
    expect(keyDialog()).toBeInTheDocument()
    expect(screen.getByRole('combobox')).toHaveFocus()
  })

  it('returns focus to the drawer after a toast is dismissed', async () => {
    renderShell()
    const dialog = await openMenu()
    page.toast()
    await userEvent.click(screen.getByRole('button', { name: 'Dismiss notification' }))
    await waitFor(() => expect(dialog.contains(document.activeElement)).toBe(true))
  })

  it('brings Tab from a toast back into the drawer', async () => {
    renderShell()
    const dialog = await openMenu()
    page.toast()
    page.toast()
    screen.getAllByRole('button', { name: 'Dismiss notification' })[0].focus()
    await userEvent.tab()
    expect(dialog.contains(document.activeElement)).toBe(true)
  })

  it.each([
    ['member', { role: 'member' }, [], ['Teams', 'Audit Log', 'Models', 'License']],
    ['team admin', { role: 'member', teams: [{ team_id: 't1', role: 'team_admin' }] }, ['Teams'], ['Audit Log', 'Models']],
    ['system admin', { role: 'system_admin', is_system_admin: true }, ['Teams', 'Audit Log', 'Models', 'License'], []],
  ])('shows the entries of a %s in the drawer', async (_, me, shown, hidden) => {
    renderShell(me)
    const dialog = await openMenu()
    await waitFor(() => expect(within(dialog).getByText('A')).toBeInTheDocument())
    for (const name of ['Dashboard', 'Keys', ...shown]) {
      expect(within(dialog).getByRole('link', { name })).toBeInTheDocument()
    }
    for (const name of hidden) {
      expect(within(dialog).queryByRole('link', { name })).not.toBeInTheDocument()
    }
  })
})
