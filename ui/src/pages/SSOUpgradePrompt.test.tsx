// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, it, expect, vi } from 'vitest'
import OrgDetailSSOTab from './OrgDetailSSOTab'
import SSOConfigPage from './SSOConfigPage'

afterEach(() => vi.unstubAllGlobals())

describe('SSO upgrade prompts', () => {
  it.each([
    ['SSOConfigPage', SSOConfigPage],
    ['OrgDetailSSOTab', OrgDetailSSOTab],
  ])('%s names Enterprise, not Pro', async (_, Page) => {
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const body = String(input).endsWith('/api/v1/license') ? { features: ['cost_reports'] } : {}
      return { ok: true, status: 200, statusText: 'OK', json: () => Promise.resolve(body) }
    }))
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter>
          <Page />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByRole('heading', { name: 'This feature requires an Enterprise license' })).toBeInTheDocument()
    expect(screen.queryByText(/Pro or Enterprise/)).not.toBeInTheDocument()
  })
})
