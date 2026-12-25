// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { ToastProvider } from '../../hooks/useToast'
import { BudgetAlertsView } from './BudgetAlertsView'
import OrganizationPage from '../../pages/OrganizationPage'
import OrgAlertsTab from '../../pages/OrgAlertsTab'

const CHANNEL = {
  id: 'ch-1',
  name: 'finops-slack',
  kind: 'slack',
  url_hint: 'https://hooks.slack.com/...abcd',
  has_signing_secret: false,
  thresholds: [80, 100],
  scopes: ['team'],
  enabled: true,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
}

const EVENT = {
  id: 'ev-1',
  channel_id: 'ch-1',
  channel_name: 'finops-slack',
  scope: 'team',
  scope_id: 't-1',
  scope_name: 'Platform',
  metric: 'cost',
  window: 'monthly',
  threshold: 80,
  status: 'failed',
  attempts: 3,
  last_error_code: 'http_5xx',
  created_at: '2026-01-02T00:00:00Z',
  sent_at: null,
}

interface Call {
  url: string
  method: string
  body?: Record<string, unknown>
}

interface Failure {
  status: number
  code: string
  message?: string
}

function stub(
  opts: {
    features?: string[]
    channels?: unknown[]
    role?: string
    testResult?: unknown
    createResult?: unknown
    /** Fail requests: key is the HTTP method, or "test" for the test endpoint. */
    failures?: Record<string, Failure>
    /** Test-endpoint responses wait until this promise resolves. */
    holdTests?: Promise<void>
  } = {},
) {
  const calls: Call[] = []
  const features = opts.features ?? ['cost_reports']
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input.toString()
      const method = init?.method ?? 'GET'
      calls.push({ url, method, body: init?.body ? JSON.parse(String(init.body)) : undefined })
      let body: unknown = {}
      let status = 200
      const failure = opts.failures?.[url.endsWith('/test') ? 'test' : method]
      if (failure) {
        return {
          ok: false,
          status: failure.status,
          statusText: 'error',
          json: () => Promise.resolve({ error: { code: failure.code, message: failure.message ?? failure.code } }),
        }
      }
      // A configured failure above takes precedence over holdTests.
      if (opts.holdTests && url.endsWith('/test')) await opts.holdTests
      if (url.endsWith('/license')) body = { edition: 'pro', valid: true, features }
      else if (url.endsWith('/me'))
        body = { id: 'u1', email: 'a@b.c', display_name: 'A', role: opts.role ?? 'org_admin', org_id: 'org-1', is_system_admin: false }
      else if (url.includes('/budget-alerts/events')) body = { data: [EVENT] }
      else if (url.endsWith('/test')) body = opts.testResult ?? { ok: true, status_code: 200, error: '' }
      else if (method === 'DELETE') status = 204
      else if (method === 'POST') {
        body = opts.createResult ?? { ...CHANNEL, id: 'ch-2' }
        status = 201
      } else if (method === 'PATCH') body = CHANNEL
      else if (url.endsWith('/budget-alerts')) body = { data: opts.channels ?? [CHANNEL] }
      return { ok: true, status, statusText: 'ok', json: () => Promise.resolve(body) }
    }),
  )
  return calls
}

/** The dialog moves focus to its first control on the next animation frame; wait for that before typing. */
function settleDialogFocus(): Promise<void> {
  return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())))
}

function renderView() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <BudgetAlertsView orgId="org-1" />
      </ToastProvider>
    </QueryClientProvider>,
  )
}

describe('BudgetAlertsView', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  it('renders the channel list and events table', async () => {
    stub()
    renderView()
    expect(await screen.findByText('finops-slack', { selector: 'span.font-medium' })).toBeInTheDocument()
    expect(screen.getByText('https://hooks.slack.com/...abcd')).toBeInTheDocument()
    expect(screen.getAllByText('80%').length).toBeGreaterThan(0)
    expect(await screen.findByText('Platform')).toBeInTheDocument()
    expect(screen.getByText('http_5xx')).toBeInTheDocument()
    expect(screen.getByText('failed')).toBeInTheDocument()
    expect(screen.getByText('monthly')).toBeInTheDocument()
  })

  it('keeps history, disable and delete available without the cost_reports license', async () => {
    const user = userEvent.setup()
    const calls = stub({ features: [] })
    renderView()
    expect(await screen.findByText(/require a Pro or Enterprise license/i)).toBeInTheDocument()
    // The existing channel and the history are still shown.
    expect(await screen.findByText('finops-slack', { selector: 'span.font-medium' })).toBeInTheDocument()
    expect(await screen.findByText('Platform')).toBeInTheDocument()
    // Only create and test are blocked.
    expect(screen.getByRole('button', { name: 'Add channel' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Test finops-slack' })).toBeDisabled()
    // Switching the channel off and deleting it still work.
    await user.click(screen.getByRole('switch', { name: 'Enable finops-slack' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    expect(calls.find((c) => c.method === 'PATCH')?.body).toEqual({ enabled: false })
    expect(screen.getByRole('button', { name: 'Delete finops-slack' })).toBeEnabled()
  })

  it('names both paid plans in the channel dialog without the license', async () => {
    const user = userEvent.setup()
    stub({ features: [] })
    renderView()
    await screen.findByText(/require a Pro or Enterprise license/i)
    await user.click(await screen.findByRole('button', { name: 'Edit finops-slack' }))
    expect(await screen.findByText('Enabling a channel requires a Pro or Enterprise license.')).toBeInTheDocument()
  })

  it('does not allow enabling a disabled channel without the license', async () => {
    stub({ features: [], channels: [{ ...CHANNEL, enabled: false }] })
    renderView()
    expect(await screen.findByRole('switch', { name: 'Enable finops-slack' })).toBeDisabled()
  })

  it('shows the server message, not a sticky banner, when feature_unavailable arrives while the license looks active', async () => {
    const user = userEvent.setup()
    stub({ channels: [], failures: { POST: { status: 403, code: 'feature_unavailable', message: 'budget alerts require a Pro license' } } })
    renderView()
    expect(screen.queryByText(/require a Pro or Enterprise license/i)).not.toBeInTheDocument()
    // Let the initial queries settle: a re-render while typing would move focus.
    await screen.findByText('Platform')
    await user.click(await screen.findByRole('button', { name: 'Add channel' }))
    await settleDialogFocus()
    await user.type(screen.getByLabelText('Name'), 'hook')
    await user.type(screen.getByLabelText('Webhook URL'), 'https://example.com/h')
    await user.click(screen.getByRole('button', { name: 'Create channel' }))
    expect(await screen.findByText('budget alerts require a Pro license')).toBeInTheDocument()
    expect(screen.queryByText(/require a Pro or Enterprise license/i)).not.toBeInTheDocument()
  })

  it('lifts the banner when the license query reports the feature again', async () => {
    // The license endpoint says the feature is missing.
    stub({ features: [], channels: [] })
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <BudgetAlertsView orgId="org-1" />
        </ToastProvider>
      </QueryClientProvider>,
    )
    expect(await screen.findByText(/require a Pro or Enterprise license/i)).toBeInTheDocument()

    // A license is activated: the same view, once the license is refetched, no longer shows the banner.
    vi.unstubAllGlobals()
    stub({ features: ['cost_reports'], channels: [] })
    await queryClient.invalidateQueries()
    await waitFor(() => expect(screen.queryByText(/require a Pro or Enterprise license/i)).not.toBeInTheDocument())
    expect(screen.getByRole('button', { name: 'Add channel' })).toBeEnabled()
  })

  it('does not treat a plain 403 as a missing license', async () => {
    const user = userEvent.setup()
    stub({ channels: [], failures: { POST: { status: 403, code: 'forbidden', message: 'insufficient permissions' } } })
    renderView()
    // Let the initial queries settle: a re-render while typing would move focus.
    await screen.findByText('Platform')
    await user.click(await screen.findByRole('button', { name: 'Add channel' }))
    await settleDialogFocus()
    await user.type(screen.getByLabelText('Name'), 'hook')
    await user.type(screen.getByLabelText('Webhook URL'), 'https://example.com/h')
    await user.click(screen.getByRole('button', { name: 'Create channel' }))
    expect(await screen.findByText('insufficient permissions')).toBeInTheDocument()
    expect(screen.queryByText(/require a Pro or Enterprise license/i)).not.toBeInTheDocument()
  })

  it('creates a webhook channel and shows the signing secret once', async () => {
    const user = userEvent.setup()
    const calls = stub({ channels: [], createResult: { ...CHANNEL, id: 'ch-2', kind: 'webhook', has_signing_secret: true, signing_secret: 'whsec_abc123' } })
    renderView()
    // Let the initial queries settle: a re-render while typing would move focus.
    await screen.findByText('Platform')
    await user.click(await screen.findByRole('button', { name: 'Add channel' }))
    await settleDialogFocus()
    await user.type(screen.getByLabelText('Name'), 'hook')
    await user.type(screen.getByLabelText('Webhook URL'), 'https://example.com/h')
    await user.click(screen.getByRole('button', { name: 'Create channel' }))

    expect(await screen.findByText('whsec_abc123')).toBeInTheDocument()
    expect(screen.getByText(/will not be shown again/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /copy/i })).toBeInTheDocument()
    const post = calls.find((c) => c.method === 'POST')
    expect(post?.body).toMatchObject({ name: 'hook', url: 'https://example.com/h', thresholds: [80, 100], scopes: [], enabled: true })

    await user.keyboard('{Escape}')
    expect(screen.getByText('whsec_abc123')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Done' }))
    await waitFor(() => expect(screen.queryByText('whsec_abc123')).not.toBeInTheDocument())
  })

  it('validates name and URL on create', async () => {
    const user = userEvent.setup()
    const calls = stub({ channels: [] })
    renderView()
    // Let the initial queries settle: a re-render while typing would move focus.
    await screen.findByText('Platform')
    await user.click(await screen.findByRole('button', { name: 'Add channel' }))
    await settleDialogFocus()
    await user.click(screen.getByRole('button', { name: 'Create channel' }))
    expect(await screen.findByText('Name is required')).toBeInTheDocument()
    expect(screen.getByText('URL is required')).toBeInTheDocument()
    expect(calls.some((c) => c.method === 'POST')).toBe(false)
  })

  it('validates thresholds: custom range, duplicates, max five, at least one', async () => {
    const user = userEvent.setup()
    stub({ channels: [] })
    renderView()
    // Let the initial queries settle: a re-render while typing would move focus.
    await screen.findByText('Platform')
    await user.click(await screen.findByRole('button', { name: 'Add channel' }))
    await settleDialogFocus()
    const custom = screen.getByLabelText('Custom threshold percent')
    await user.type(custom, '150')
    await user.click(screen.getByRole('button', { name: 'Add' }))
    expect(screen.getByText('Enter a whole number between 1 and 100')).toBeInTheDocument()

    await user.clear(custom)
    await user.type(custom, '50')
    await user.click(screen.getByRole('button', { name: 'Add' }))
    await user.clear(custom)
    await user.type(custom, '90')
    await user.click(screen.getByRole('button', { name: 'Add' }))
    await user.clear(custom)
    await user.type(custom, '10')
    await user.click(screen.getByRole('button', { name: 'Add' }))
    await user.clear(custom)
    await user.type(custom, '20')
    await user.click(screen.getByRole('button', { name: 'Add' }))
    // 80,100 + 50,90,10 = 5; the sixth is rejected
    expect(screen.getByText('At most 5 thresholds')).toBeInTheDocument()

    for (const n of [10, 50, 80, 90, 100]) {
      await user.click(screen.getByRole('button', { name: `Remove ${n}%` }))
    }
    await user.click(screen.getByRole('button', { name: 'Create channel' }))
    expect(await screen.findByText('Add at least one threshold')).toBeInTheDocument()
  })

  it('keeps the stored URL when the field is left blank on edit', async () => {
    const user = userEvent.setup()
    const calls = stub()
    renderView()
    await screen.findByText('Platform')
    await user.click(await screen.findByRole('button', { name: 'Edit finops-slack' }))
    await settleDialogFocus()
    const url = screen.getByLabelText('Webhook URL')
    expect(url).toHaveValue('')
    expect(screen.getByText(/Leave blank to keep the existing URL\. HTTPS is required\./)).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    const patch = calls.find((c) => c.method === 'PATCH')
    expect(patch?.body).not.toHaveProperty('url')
    expect(patch?.url).toContain('/budget-alerts/ch-1')
  })

  it('shows the test result', async () => {
    const user = userEvent.setup()
    stub({ testResult: { ok: false, status_code: 500, error: 'http_error' } })
    renderView()
    await user.click(await screen.findByRole('button', { name: 'Test finops-slack' }))
    const failed = await screen.findByText('Failed')
    expect(failed).toHaveAttribute('title', 'HTTP 500')

    vi.unstubAllGlobals()
    stub({ testResult: { ok: false, status_code: 0, error: 'unreachable' } })
    await user.click(screen.getByRole('button', { name: 'Test finops-slack' }))
    await waitFor(() => expect(screen.getByText('Failed')).toHaveAttribute('title', 'Destination unreachable'))

    vi.unstubAllGlobals()
    stub()
    await user.click(screen.getByRole('button', { name: 'Test finops-slack' }))
    expect(await screen.findByText('Delivered (200)')).toBeInTheDocument()
  })

  it('tells the user to wait when the test is rate limited', async () => {
    const user = userEvent.setup()
    stub({ failures: { test: { status: 429, code: 'rate_limited', message: 'too many alert tests' } } })
    renderView()
    await user.click(await screen.findByRole('button', { name: 'Test finops-slack' }))
    expect(await screen.findByText('Failed')).toHaveAttribute('title', 'Wait a few seconds before testing again')
  })

  it('tracks the test of every row independently', async () => {
    const user = userEvent.setup()
    let release: () => void = () => {}
    const holdTests = new Promise<void>((resolve) => {
      release = resolve
    })
    stub({ channels: [CHANNEL, { ...CHANNEL, id: 'ch-2', name: 'second' }], holdTests })
    renderView()
    try {
      await user.click(await screen.findByRole('button', { name: 'Test finops-slack' }))
      await user.click(screen.getByRole('button', { name: 'Test second' }))
      // Both rows show a pending state while their requests run ...
      expect(screen.getAllByText('Testing…')).toHaveLength(2)
      expect(screen.getByRole('button', { name: 'Test second' })).toBeDisabled()
    } finally {
      release()
    }
    // ... and both settle, not only the last one started.
    await waitFor(() => expect(screen.getAllByText('Delivered (200)')).toHaveLength(2))
  })

  it('requires confirmation before deleting', async () => {
    const user = userEvent.setup()
    const calls = stub()
    renderView()
    await user.click(await screen.findByRole('button', { name: 'Delete finops-slack' }))
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false)
    const dialog = screen.getByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE')).toBe(true))
    expect(calls.find((c) => c.method === 'DELETE')?.url).toContain('/orgs/org-1/budget-alerts/ch-1')
  })

  it('toggles enabled via PATCH', async () => {
    const user = userEvent.setup()
    const calls = stub()
    renderView()
    await user.click(await screen.findByRole('switch', { name: 'Enable finops-slack' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PATCH')).toBe(true))
    expect(calls.find((c) => c.method === 'PATCH')?.body).toEqual({ enabled: false })
  })
})

describe('Alerts tab role visibility', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  function renderOrg(path: string) {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    return render(
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <MemoryRouter initialEntries={[path]}>
            <Routes>
              <Route path="org" element={<OrganizationPage />}>
                <Route path="settings" element={<div>settings-page</div>} />
                <Route path="alerts" element={<OrgAlertsTab />} />
              </Route>
            </Routes>
          </MemoryRouter>
        </ToastProvider>
      </QueryClientProvider>,
    )
  }

  it('shows the tab to org admins', async () => {
    stub({ role: 'org_admin' })
    renderOrg('/org/alerts')
    expect(await screen.findByRole('link', { name: 'Alerts' })).toBeInTheDocument()
    expect(await screen.findByText('Alert channels')).toBeInTheDocument()
  })

  it('hides the tab from members and redirects the route', async () => {
    stub({ role: 'member' })
    renderOrg('/org/alerts')
    expect(await screen.findByText('settings-page')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Alerts' })).not.toBeInTheDocument()
  })
})
