import { render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { describe, it, expect, vi, afterEach } from 'vitest'
import OrgDetailPage from './OrgDetailPage'

afterEach(() => vi.unstubAllGlobals())

describe('OrgDetailPage', () => {
  it('renders no tab content before the role is known', () => {
    vi.stubGlobal('fetch', vi.fn(() => new Promise(() => {})))
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter initialEntries={['/orgs/o1/privacy']}>
          <Routes>
            <Route path="/orgs/:orgId" element={<OrgDetailPage />}>
              <Route path="privacy" element={<div>tab content</div>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(screen.queryByText('tab content')).not.toBeInTheDocument()
    expect(screen.getByLabelText('Loading organization')).toBeInTheDocument()
  })
})
