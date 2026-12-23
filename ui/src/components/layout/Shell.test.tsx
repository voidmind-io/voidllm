import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useNavigate } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { Shell } from './Shell'
import { LOCAL_STORAGE_KEY } from '../../lib/constants'

let desktop = false
const widthListeners = new Set<() => void>()

function resizeToDesktop() {
  desktop = true
  act(() => widthListeners.forEach((listener) => listener()))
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
  const navigate = useNavigate()
  return <button onClick={() => navigate(-1)}>Back</button>
}

function renderShell(me: Record<string, unknown> = {}) {
  mockFetch(me)
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={['/playground', '/']} initialIndex={1}>
        <Routes>
          <Route element={<Shell />}>
            <Route path="*" element={<Page />} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const menuButton = () => screen.getByRole('button', { name: 'Open menu' })
const drawer = () => screen.queryByRole('dialog', { name: 'Menu' })

async function openMenu() {
  await userEvent.click(menuButton())
  return screen.getByRole('dialog', { name: 'Menu' })
}

function expectClosed() {
  expect(drawer()).not.toBeInTheDocument()
  expect(menuButton()).toHaveAttribute('aria-expanded', 'false')
  expect(menuButton()).toHaveFocus()
  expect(document.body.style.overflow).toBe('')
  expect(screen.getByRole('main')).not.toHaveAttribute('inert')
}

beforeEach(() => {
  desktop = false
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_x')
  vi.stubGlobal('matchMedia', () => ({
    get matches() {
      return desktop
    },
    addEventListener: (_: string, listener: () => void) => widthListeners.add(listener),
    removeEventListener: (_: string, listener: () => void) => widthListeners.delete(listener),
  }))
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
    expectClosed()
  })

  it('closes when the history moves', async () => {
    renderShell()
    await openMenu()
    // The page is inert in a browser; this stands in for its back button.
    await userEvent.click(screen.getByText('Back'))
    expectClosed()
  })

  it('closes when the window grows to desktop width', async () => {
    renderShell()
    await openMenu()
    resizeToDesktop()
    expect(drawer()).not.toBeInTheDocument()
    expect(screen.getByRole('main')).not.toHaveAttribute('inert')
    expect(document.body.style.overflow).toBe('')
    expect(widthListeners.size).toBe(0)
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
