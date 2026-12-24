import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { RequireRole } from './RequireRole'
import type { RequireRoleProps } from './RequireRole'
import apiClient from '../../api/client'
import type { MeResponse } from '../../hooks/useMe'

vi.mock('../../api/client', () => ({ default: vi.fn() }))

const api = vi.mocked(apiClient)
const childMounted = vi.fn()

function Child() {
  childMounted()
  return <div>protected content</div>
}

function me(role: string): MeResponse {
  return {
    id: 'u1',
    email: 'a@example.com',
    display_name: 'A',
    role,
    is_system_admin: role === 'system_admin',
    mcp_personal_servers_enabled: false,
  }
}

function renderGuard(min: RequireRoleProps['min']) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createMemoryRouter(
    [
      {
        element: <RequireRole min={min} title="Things" description="All things" deniedMessage="Not for you." />,
        children: [{ path: '/', element: <Child /> }],
      },
    ],
  )
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  api.mockReset()
  childMounted.mockClear()
})

describe('RequireRole', () => {
  it.each([
    ['system_admin', 'system_admin', true],
    ['system_admin', 'org_admin', false],
    ['system_admin', 'team_admin', false],
    ['system_admin', 'member', false],
    ['org_admin', 'system_admin', true],
    ['org_admin', 'org_admin', true],
    ['org_admin', 'team_admin', false],
    ['org_admin', 'member', false],
  ] as const)('min %s for a %s allows: %s', async (min, role, allowed) => {
    api.mockResolvedValue(me(role))
    renderGuard(min)
    expect(await screen.findByText(allowed ? 'protected content' : 'Not for you.')).toBeInTheDocument()
    if (!allowed) {
      expect(screen.getByRole('heading', { name: 'Things' })).toBeInTheDocument()
      expect(childMounted).not.toHaveBeenCalled()
    }
  })

  it('mounts nothing protected while the role is unknown', () => {
    api.mockReturnValue(new Promise(() => {}))
    renderGuard('system_admin')
    expect(screen.getByLabelText('Loading')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Things' })).toBeInTheDocument()
    expect(screen.queryByText('Not for you.')).not.toBeInTheDocument()
    expect(childMounted).not.toHaveBeenCalled()
  })

  it('offers a retry when the account cannot be loaded', async () => {
    api.mockRejectedValueOnce(new Error('boom'))
    api.mockResolvedValue(me('system_admin'))
    renderGuard('system_admin')
    expect(await screen.findByText('Failed to load your account.')).toBeInTheDocument()
    expect(childMounted).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('protected content')).toBeInTheDocument()
  })
})
