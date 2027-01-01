import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { describe, it, expect, vi, afterEach } from 'vitest'
import { ToastProvider } from '../hooks/useToast'
import OrgDetailMembersTab from './OrgDetailMembersTab'

afterEach(() => vi.unstubAllGlobals())

describe('OrgDetailMembersTab - the invite link that is shown once', () => {
  it('stays on screen after Escape and closes with Done', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string, init?: RequestInit) => {
        let body: unknown = { data: [], has_more: false }
        if (url.endsWith('/me')) body = { id: 'u1', role: 'system_admin', org_id: 'org-1', is_system_admin: true }
        if (init?.method === 'POST') body = { id: 'inv-1', token: 'invite-token' }
        return { ok: true, status: 200, json: () => Promise.resolve(body) }
      }),
    )
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ToastProvider>
          <MemoryRouter initialEntries={['/orgs/org-1/members']}>
            <Routes>
              <Route path="/orgs/:orgId/members" element={<OrgDetailMembersTab />} />
            </Routes>
          </MemoryRouter>
        </ToastProvider>
      </QueryClientProvider>,
    )

    await userEvent.click((await screen.findAllByRole('button', { name: 'Invite Member' }))[0])
    const dialog = screen.getByRole('dialog', { name: 'Invite Member' })
    expect(within(dialog).getByRole('combobox', { name: 'Role' })).toBeInTheDocument()
    await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Close' })).toHaveFocus())
    await userEvent.type(within(dialog).getByPlaceholderText('user@example.com'), 'new@example.com')
    await userEvent.click(within(dialog).getByRole('button', { name: /send invite|invite/i }))
    expect(await screen.findByText(/invite\/invite-token/)).toBeInTheDocument()

    await userEvent.keyboard('{Escape}')
    expect(screen.getByText(/invite\/invite-token/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Done' }))
    expect(screen.queryByText(/invite\/invite-token/)).not.toBeInTheDocument()
  })
})
