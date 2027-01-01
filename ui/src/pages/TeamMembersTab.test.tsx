import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import TeamMembersTab from './TeamMembersTab'
import { ToastProvider } from '../hooks/useToast'
import { LOCAL_STORAGE_KEY, SESSION_EXPIRY_KEY } from '../lib/constants'

type TeamRole = 'team_admin' | 'member'

function stubFetch(me: Record<string, unknown>) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      let body: unknown = {}
      if (url.endsWith('/api/v1/me')) {
        body = { id: 'u1', email: 'a@b.c', display_name: 'A', org_id: 'org-1', is_system_admin: false, mcp_personal_servers_enabled: false, ...me }
      } else if (url.includes('/members')) {
        body = {
          data: [
            { id: 'm1', team_id: 't1', user_id: 'u1', role: 'member', created_at: '2026-01-01T00:00:00Z' },
            { id: 'm2', team_id: 't1', user_id: 'u9', role: 'member', created_at: '2026-01-01T00:00:00Z' },
          ],
          has_more: false,
        }
      } else if (url.includes('/users/')) {
        body = { id: 'u9', email: 'other@b.c', display_name: 'Other' }
      }
      return { ok: true, status: 200, json: () => Promise.resolve(body) }
    }),
  )
}

function renderTab() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <MemoryRouter initialEntries={['/teams/t1/members']}>
          <Routes>
            <Route path="/teams/:teamId/members" element={<TeamMembersTab />} />
          </Routes>
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  )
}

function team(role: TeamRole, id = 't1') {
  return [{ team_id: id, name: 'T', role }]
}

beforeEach(() => {
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_x')
  localStorage.setItem(SESSION_EXPIRY_KEY, '2099-01-01T00:00:00Z')
})

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

describe('TeamMembersTab edit controls', () => {
  it('shows add and role controls for a team admin of this team', async () => {
    stubFetch({ role: 'member', teams: team('team_admin') })
    renderTab()
    expect(await screen.findByRole('button', { name: /add member/i })).toBeInTheDocument()
    await waitFor(() => expect(screen.getAllByText(/Member|Team Admin/).length).toBeGreaterThan(0))
    expect(screen.getByLabelText('Remove member', { exact: false })).toBeInTheDocument()
  })

  it('hides edit controls for a plain member of this team', async () => {
    stubFetch({ role: 'member', teams: team('member') })
    renderTab()
    await screen.findByText('Other')
    expect(screen.queryByRole('button', { name: /add member/i })).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Remove member', { exact: false })).not.toBeInTheDocument()
  })

  it('hides edit controls for a team admin of a different team', async () => {
    stubFetch({ role: 'member', teams: team('team_admin', 't2') })
    renderTab()
    await screen.findByText('Other')
    expect(screen.queryByRole('button', { name: /add member/i })).not.toBeInTheDocument()
  })

  it('hides edit controls for a legacy org-level team_admin role', async () => {
    stubFetch({ role: 'team_admin', teams: [] })
    renderTab()
    await screen.findByText('Other')
    expect(screen.queryByRole('button', { name: /add member/i })).not.toBeInTheDocument()
  })

  it('labels the role picker in the add member dialog', async () => {
    stubFetch({ role: 'org_admin', teams: [] })
    renderTab()
    await userEvent.click(await screen.findByRole('button', { name: 'Add Member' }))
    const dialog = screen.getByRole('dialog', { name: 'Add Team Member' })
    expect(within(dialog).getByRole('combobox', { name: 'Role' })).toBeInTheDocument()
  })

  it('names the role picker of a row after its person', async () => {
    stubFetch({ role: 'org_admin', teams: [] })
    renderTab()
    const picker = await screen.findByRole('combobox', { name: 'Role of Other' })
    // The name is for screen readers only.
    expect(screen.getByText('Role of Other')).not.toBeVisible()
    await userEvent.click(picker)
    expect(screen.getByRole('listbox', { name: 'Role of Other' })).toBeInTheDocument()
  })

  it('shows edit controls for org admins', async () => {
    stubFetch({ role: 'org_admin', teams: [] })
    renderTab()
    expect(await screen.findByRole('button', { name: /add member/i })).toBeInTheDocument()
  })
})
