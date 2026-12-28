// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { describe, it, expect, vi, afterEach } from 'vitest'
import AuditLogPage from './AuditLogPage'

interface Setup {
  features?: string[]
  role?: string
  events?: { resource_type: string; description: string; action?: string }[]
  license?: Record<string, unknown>
  auditStatus?: number
  recording?: boolean
  systemAdmin?: boolean
}

function mockFetch({ features = ['audit_logs'], role = 'org_admin', events = [], license, auditStatus = 200, recording = features.includes('audit_logs'), systemAdmin = false }: Setup = {}) {
  const fn = vi.fn(async (url: string) => {
    let status = 200
    let body: unknown = {}
    if (url.endsWith('/me')) body = { org_id: 'org-1', role, is_system_admin: systemAdmin }
    else if (url.endsWith('/license')) body = { edition: 'x', valid: true, features, ...license }
    else if (url.includes('/audit-logs')) {
      status = auditStatus
      body = status !== 200
        ? { error: { code: 'internal', message: 'boom' } }
        : {
            has_more: false,
            recording,
            data: events.map((e, i) => ({
              id: `e${i}`,
              timestamp: '2026-01-02T03:04:05Z',
              actor_id: 'actor-1',
              actor_type: 'user',
              action: 'update',
              ip_address: '192.0.2.1',
              status_code: 200,
              ...e,
            })),
          }
    }
    return { ok: status === 200, status, statusText: 'x', json: () => Promise.resolve(body) }
  })
  vi.stubGlobal('fetch', fn)
  return fn
}

function renderPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <AuditLogPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const auditCalls = (fn: ReturnType<typeof mockFetch>) =>
  fn.mock.calls.map((c) => String(c[0])).filter((u) => u.includes('/audit-logs'))

const keyEvent = { resource_type: 'key', description: '{"name":"demo"}' }

const change = (over: Record<string, unknown> = {}) => ({
  resource_type: 'pii_policy',
  description: JSON.stringify({
    scope: 'org',
    org_id: 'org-1',
    revision_before: 'a.1',
    revision_after: 'a.2',
    direction: 'loosened',
    always_mask: { added: 0, removed: 0 },
    never_mask: { added: 0, removed: 0 },
    ...over,
  }),
})

afterEach(() => vi.unstubAllGlobals())

describe('AuditLogPage license gating', () => {
  it('shows the upgrade prompt without the license when nothing was recorded', async () => {
    const fn = mockFetch({ features: [] })
    renderPage()
    await screen.findByText('Audit logging requires an Enterprise license.')
    expect(screen.getByRole('heading', { name: 'This feature requires an Enterprise license' })).toBeInTheDocument()
    expect(auditCalls(fn).length).toBeGreaterThan(0)
    expect(auditCalls(fn)[0]).not.toContain('from=')
  })

  it('shows recorded entries with a notice without the license, over all time', async () => {
    const fn = mockFetch({ features: [], events: [keyEvent] })
    renderPage()
    await screen.findByText('{"name":"demo"}')
    expect(screen.getByText(/Recording is off/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'All time' })).toBeInTheDocument()
    expect(screen.queryByText(/requires an Enterprise license/i)).not.toBeInTheDocument()
    expect(auditCalls(fn).every((u) => !u.includes('from='))).toBe(true)
  })

  it('says recording stops at the next restart after the license ended', async () => {
    mockFetch({ features: [], events: [keyEvent], recording: true })
    renderPage()
    expect(await screen.findByText('Recording stops at the next restart.')).toBeInTheDocument()
    expect(screen.queryByText(/Recording is off/)).not.toBeInTheDocument()
  })

  it('shows the list, not the upgrade prompt, while recording without the license', async () => {
    mockFetch({ features: [], recording: true })
    renderPage()
    expect(await screen.findByText('Recording stops at the next restart.')).toBeInTheDocument()
    expect(screen.queryByText(/requires an Enterprise license/i)).not.toBeInTheDocument()
  })

  it('shows a retry when the entries cannot be loaded without the license', async () => {
    mockFetch({ features: [], auditStatus: 500 })
    renderPage()
    expect(await screen.findByRole('button', { name: 'Retry' })).toBeInTheDocument()
    expect(screen.queryByText(/requires an Enterprise license/i)).not.toBeInTheDocument()
  })

  it('requests audit logs with the license and shows no notice', async () => {
    const fn = mockFetch({ events: [keyEvent] })
    renderPage()
    await screen.findByText('{"name":"demo"}')
    expect(auditCalls(fn).every((u) => u.includes('from='))).toBe(true)
    expect(screen.queryByText(/Recording is/)).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'All time' })).not.toBeInTheDocument()
  })

  it.each([
    [false, /Ask a system administrator/],
    [true, /Check that settings\.audit\.enabled is on/],
  ])('says that a licensed instance does not record (system admin %s)', async (systemAdmin, text) => {
    mockFetch({ recording: false, systemAdmin, role: systemAdmin ? 'system_admin' : 'org_admin', events: [keyEvent] })
    renderPage()
    expect(await screen.findByText('Recording is not running.')).toBeInTheDocument()
    expect(screen.getByText(text)).toBeInTheDocument()
  })

  it('does not infer recording from a pending restart of the license', async () => {
    mockFetch({ license: { restart_required_for: ['audit_logs'] }, recording: true, events: [keyEvent] })
    renderPage()
    await screen.findByText('{"name":"demo"}')
    expect(screen.queryByText(/Recording/)).not.toBeInTheDocument()
  })

  it.each([
    [[], 'Audit logging requires an Enterprise license.'],
    [['audit_logs'], /Only organization admins/],
  ])('sends no request for a member (features %j)', async (features, text) => {
    const fn = mockFetch({ features, role: 'member' })
    renderPage()
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(auditCalls(fn)).toHaveLength(0)
  })
})

describe('AuditLogPage pii_policy entries', () => {
  it('can filter by PII policy', async () => {
    const fn = mockFetch({ events: [keyEvent] })
    renderPage()
    await screen.findByText('{"name":"demo"}')
    await userEvent.click(screen.getByRole('combobox', { name: /Resource/ }))
    await userEvent.click(screen.getByRole('option', { name: 'PII Policy' }))
    await waitFor(() => expect(auditCalls(fn).some((u) => u.includes('resource_type=pii_policy'))).toBe(true))
  })

  it('shows direction, changed settings and term counts', async () => {
    mockFetch({
      events: [
        change({
          scope: 'team',
          team_id: 'team-1',
          enabled: { old: true, new: false },
          rules: { ip_addresses: { old: null, new: true } },
          min_score: { old: 0.4, new: null },
          always_mask: { added: 2, removed: 1 },
        }),
      ],
    })
    renderPage()
    const row = (await screen.findByText('Protection loosened')).closest('td') as HTMLElement
    expect(within(row).getByText(/Team policy/)).toBeInTheDocument()
    const items = within(row).getAllByRole('listitem').map((li) => li.textContent)
    expect(items).toEqual([
      'PII filter: On →  changed to Off',
      'IP addresses: Inherited →  changed to On',
      'Name recognition: minimum confidence: 0.4 →  changed to Inherited',
      'Always-mask terms: 2 added, 1 removed',
    ])
  })

  it.each([
    ['tightened', 'Protection tightened'],
    ['both', 'Protection loosened and tightened'],
    ['none', 'Protection unchanged'],
    ['unknown', 'Effect on protection unknown'],
  ])('words the direction %s', async (direction, text) => {
    mockFetch({ events: [change({ direction })] })
    renderPage()
    expect(await screen.findByText(text)).toBeInTheDocument()
  })

  it.each([
    ['an unknown field', change({ brand_new: true })],
    ['an unknown rule', change({ rules: { brand_new: { old: null, new: true } } })],
    ['an unknown direction', change({ direction: 'sideways' })],
    ['an unknown value type', change({ enabled: { old: null, new: 'strict' } })],
    ['an unknown scope', change({ scope: 'user' })],
    ['text that is not JSON', { resource_type: 'pii_policy', description: 'not json' }],
  ])('falls back to the raw description for %s', async (_, event) => {
    mockFetch({ events: [event] })
    renderPage()
    expect(await screen.findByText(event.description)).toBeInTheDocument()
  })
})

describe('AuditLogPage resource types and actions', () => {
  it.each([
    ['Resource', 'Deployment', 'resource_type=deployment'],
    ['Resource', 'License', 'resource_type=license'],
    ['Resource', 'MCP Sign-in', 'resource_type=mcp_oauth_connection'],
    ['Action', 'Rotate', 'action=rotate'],
    ['Action', 'Login Failed', 'action=login_failed'],
  ])('can filter by %s %s', async (filter, option, query) => {
    const fn = mockFetch({ events: [keyEvent] })
    renderPage()
    await screen.findByText('{"name":"demo"}')
    await userEvent.click(screen.getByRole('combobox', { name: new RegExp(filter) }))
    await userEvent.click(screen.getByRole('option', { name: option }))
    await waitFor(() => expect(auditCalls(fn).some((u) => u.includes(query))).toBe(true))
  })

  it('labels known values and shows unknown ones as sent', async () => {
    mockFetch({
      events: [
        { resource_type: 'deployment', action: 'rotate', description: 'a' },
        { resource_type: 'brand_new', action: 'brand_verb', description: 'b' },
      ],
    })
    renderPage()
    expect(await screen.findByText('Deployment')).toBeInTheDocument()
    expect(screen.getByText('Rotate')).toBeInTheDocument()
    expect(screen.getByText('brand_new')).toBeInTheDocument()
    expect(screen.getByText('brand_verb')).toBeInTheDocument()
  })
})
