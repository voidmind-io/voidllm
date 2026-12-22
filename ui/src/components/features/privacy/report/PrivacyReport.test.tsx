import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import OrgPrivacyReportPage from '../../../../pages/OrgPrivacyReportPage'
import OrgDetailPrivacyReportPage from '../../../../pages/OrgDetailPrivacyReportPage'
import OrgPrivacyTab from '../../../../pages/OrgPrivacyTab'
import { ToastProvider } from '../../../../hooks/useToast'
import { LOCAL_STORAGE_KEY } from '../../../../lib/constants'
import { resetSessionBinding } from '../../../../lib/session'
import type { PIIReport, PIIReportModel } from '../../../../hooks/usePIIReport'

const on = { value: true, set_by: 'global' } as const

const model = (over: Partial<PIIReportModel> = {}): PIIReportModel => ({
  name: 'gpt',
  type: 'chat',
  pattern: false,
  coverage: 'all',
  reason: 'ok',
  unprotected: false,
  targets: 1,
  unprotected_targets: 0,
  unprotected_reasons: [],
  fallback_models: [],
  coverage_if_enabled: 'all',
  reason_if_enabled: 'ok',
  ...over,
})

function report(over: Partial<PIIReport> = {}): PIIReport {
  return {
    org: { id: 'org-1', name: 'Acme' },
    period: { from: '2026-11-01T00:00:00Z', to: '2026-12-01T00:00:00Z' },
    generated_at: '2026-12-22T10:30:00Z',
    version: '1.0.0',
    policy: {
      enabled: { value: true, set_by: 'global', locked_by: 'global' },
      rules: { checksums: on, german_ids: on, names: on, ip_addresses: { value: false, set_by: 'org' } },
      ner: {
        min_score: { value: 0.5, set_by: 'global' },
        common_word_min_score: { value: 0.9, set_by: 'org' },
        context_rule: on,
      },
      always_mask_count: 3,
      never_mask_count: 1,
      configured: true,
      version: 4,
      updated_at: '2026-10-05T08:00:00Z',
    },
    teams: { total: 0, truncated: false, items: [] },
    models: { total: 1, unprotected: 0, truncated: false, items: [model()] },
    detections: {
      total: 0,
      by_type: [],
      by_team: [],
      by_model: [],
      teams_truncated: false,
      models_truncated: false,
    },
    name_recognition: { configured: false },
    counting: {
      unit: 'replaced_values',
      repeats_counted: true,
      requests: 'forwarded_successful',
      time_bucket: 'utc_hour',
      model_basis: 'configured_model_entry',
      stored_fields: ['org_id', 'team_id', 'model', 'type', 'hour', 'count'],
      never_stored: ['original_values', 'pseudonyms', 'text', 'positions', 'request_ids'],
      retention_days: 0,
      period_exceeds_retention: false,
    },
    ...over,
  }
}

interface Reply {
  status: number
  body: unknown
}

interface Stub {
  role?: string
  isSystemAdmin?: boolean
  report?: () => Reply
  csv?: () => Reply
  /** Runs while the CSV request is under way. */
  duringCsv?: () => void
}

let requests: { url: string; token?: string }[] = []

function stubFetch({ role = 'org_admin', isSystemAdmin = false, report: rep, csv, duringCsv }: Stub = {}) {
  requests = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      requests.push({ url, token: (init?.headers as Record<string, string>).Authorization })
      let reply: Reply = { status: 200, body: {} }
      if (url.endsWith('/me')) {
        reply.body = { id: 'u1', role, org_id: 'org-1', is_system_admin: isSystemAdmin, teams: [] }
      } else if (url.includes('/pii/report.csv')) {
        duringCsv?.()
        reply = csv?.() ?? { status: 200, body: 'day,team,model,type,count\n' }
      } else if (url.includes('/pii/report')) {
        reply = rep?.() ?? { status: 200, body: report() }
      } else if (url.endsWith('/pii-policy')) {
        const view = {
          enabled: false,
          rules: { checksums: false, german_ids: false, names: false, ip_addresses: false },
          always_mask_count: 0,
          never_mask_count: 0,
          ner: { min_score: 0.5, common_word_min_score: 0.9, context_rule: true },
        }
        reply.body = { active: true, policy: {}, effective: view, inherited: view, locked_by: {}, revision: 'none' }
      } else if (url.includes('/pii/stats')) {
        reply.body = { from: '2026-12-01T00:00:00Z', to: '2026-12-02T00:00:00Z', total: 0, totals: [], daily: [] }
      } else if (url.includes('/teams')) {
        reply.body = { data: [], has_more: false }
      }
      return {
        ok: reply.status < 300,
        status: reply.status,
        statusText: '',
        headers: new Headers({ 'Content-Disposition': 'attachment; filename="pii-detections_a_b.csv"' }),
        json: () => Promise.resolve(reply.body),
        blob: () => Promise.resolve(new Blob([String(reply.body)])),
      }
    }),
  )
}

function Location() {
  const location = useLocation()
  return <p data-testid="location">{location.pathname + location.search}</p>
}

function renderAt(path: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <MemoryRouter initialEntries={[path]}>
          <Routes>
            <Route path="/org/privacy" element={<OrgPrivacyTab />} />
            <Route path="/org/privacy/report" element={<OrgPrivacyReportPage />} />
            <Route path="/orgs/:orgId/privacy/report" element={<OrgDetailPrivacyReportPage />} />
            <Route path="*" element={null} />
          </Routes>
          <Location />
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  )
}

const part = (name: string) => screen.getByRole('region', { name })
const loaded = () => screen.findByRole('heading', { name: 'Summary' })
const reportRequests = () => requests.filter((r) => r.url.includes('/pii/report'))
const location = () => screen.getByTestId('location').textContent

const createObjectURL = vi.fn<(blob: Blob) => string>(() => 'blob:report')
const revokeObjectURL = vi.fn()
let saved: string[] = []

beforeEach(() => {
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_x')
  resetSessionBinding()
  saved = []
  createObjectURL.mockClear()
  revokeObjectURL.mockClear()
  URL.createObjectURL = createObjectURL
  URL.revokeObjectURL = revokeObjectURL
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
    saved.push(this.download)
  })
})

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  localStorage.clear()
})

describe('report content', () => {
  it('shows head, summary, settings and method', async () => {
    stubFetch()
    renderAt('/org/privacy/report?range=30d')
    await loaded()

    expect(screen.getByText('Acme')).toBeInTheDocument()
    expect(screen.getByText('2026-11-01 00:00 UTC up to 2026-12-01 00:00 UTC')).toBeInTheDocument()
    expect(screen.getByText('2026-12-22 10:30 UTC')).toBeInTheDocument()
    expect(screen.getByText('Anonymization is on for the organization.')).toBeInTheDocument()
    expect(screen.getByText('0 of 1 model may receive unprotected text.')).toBeInTheDocument()
    expect(screen.getByText('0 values were replaced by pseudonyms in the period.')).toBeInTheDocument()

    const settings = within(part('Effective settings'))
    expect(settings.getByText('Server configuration (the organization cannot switch it off)')).toBeInTheDocument()
    expect(settings.getByText(/version 4, last changed 2026-10-05 08:00 UTC/)).toBeInTheDocument()
    expect(settings.getByText(/Name recognition by a model is not set up/)).toBeInTheDocument()
    expect(within(part('Teams with their own policy')).getByText(/No team has its own policy/)).toBeInTheDocument()
    expect(within(part('Replaced values')).getByText(/No values were replaced/)).toBeInTheDocument()
    expect(within(part('What is counted')).getByText(/kept without a time limit/)).toBeInTheDocument()
    expect(within(part('What is never stored')).getByText('prompts or responses')).toBeInTheDocument()
    expect(part('What this report does not prove')).toHaveTextContent('designed to support GDPR compliance')
    expect(document.body.textContent).not.toContain('GDPR-compliant')
    expect(screen.queryByText(/Please note/)).not.toBeInTheDocument()
    expect(document.title).toBe('Data protection report - Acme - 2026-11-01 to 2026-12-01')
  })

  it('lists exposed models first and explains every state in words', async () => {
    const items = [
      model({ name: 'safe' }),
      model({
        name: 'mixed',
        coverage: 'partial',
        reason: 'partial',
        unprotected: true,
        targets: 3,
        unprotected_targets: 1,
        unprotected_reasons: ['pii_filter_off'],
        fallback_models: ['backup'],
      }),
      model({
        name: 'vendor/*',
        pattern: true,
        coverage: 'none',
        reason: 'model_private',
        unprotected: true,
        unprotected_targets: 1,
        unprotected_reasons: ['model_private'],
      }),
      model({
        name: 'both',
        coverage: 'none',
        reason: 'mixed_off',
        unprotected: true,
        targets: 2,
        unprotected_targets: 2,
        unprotected_reasons: ['model_private', 'pii_disabled'],
      }),
    ]
    stubFetch({
      report: () => ({ status: 200, body: report({ models: { total: 900, unprotected: 3, truncated: true, items } }) }),
    })
    renderAt('/org/privacy/report')
    await loaded()

    const models = within(part('Protection per model'))
    const rows = models.getAllByRole('row').slice(1)
    expect(rows.map((r) => r.querySelector('p')?.textContent)).toEqual(['vendor/*', 'both', 'mixed', 'safe'])
    expect(rows[0]).toHaveTextContent('Not anonymized')
    expect(rows[0]).toHaveTextContent('wildcard')
    expect(rows[0]).toHaveTextContent('Private destination')
    expect(rows[1]).toHaveTextContent('for different reasons')
    expect(rows[1]).toHaveTextContent('Anonymization is switched off.')
    expect(rows[2]).toHaveTextContent('Partly anonymized')
    expect(rows[2]).toHaveTextContent('1 of 3 destinations receives the text unchanged.')
    expect(rows[2]).toHaveTextContent('Falls back to: backup')
    expect(rows[2]).toHaveTextContent('switched off for this destination')
    expect(rows[3]).toHaveTextContent('Every destination that can receive a request anonymizes the text.')
    expect(models.getByText(/shows 4 of 900 models/)).toBeInTheDocument()
    expect(screen.getByText('3 of 900 models may receive unprotected text.')).toBeInTheDocument()
  })

  it('says who turns it on when the organization has it off, and what would then apply', async () => {
    stubFetch({
      report: () => ({
        status: 200,
        body: report({
          policy: { ...report().policy, enabled: { value: false, set_by: 'global' }, configured: false },
          teams: {
            total: 2,
            truncated: false,
            items: [
              {
                team_id: 't1',
                name: 'Legal',
                enabled: true,
                enables_pii: true,
                enables_rules: ['ip_addresses'],
                min_score: 0.3,
                common_word_min_score: 0.7,
                always_mask_added: 2,
              },
              { team_id: 't2', name: 'Ops', enabled: false, enables_pii: false, enables_rules: [], always_mask_added: 0 },
            ],
          },
          models: {
            total: 1,
            unprotected: 1,
            truncated: false,
            items: [
              model({
                coverage: 'none',
                reason: 'pii_disabled',
                unprotected: true,
                unprotected_targets: 1,
                unprotected_reasons: ['pii_disabled'],
                coverage_if_enabled: 'partial',
                reason_if_enabled: 'partial',
              }),
            ],
          },
        }),
      }),
    })
    renderAt('/org/privacy/report')
    await loaded()

    expect(
      screen.getByText('Anonymization is off for the organization. 1 team turns it on for its own requests.'),
    ).toBeInTheDocument()
    expect(part('Protection per model')).toHaveTextContent('Where a team turns anonymization on: Partly anonymized.')
    const teams = part('Teams with their own policy')
    expect(teams).toHaveTextContent('Turns anonymization on')
    expect(teams).toHaveTextContent('Also detects: IP addresses')
    expect(teams).toHaveTextContent('from confidence 0.3')
    expect(teams).toHaveTextContent('2 additional terms are always replaced')
    expect(teams).toHaveTextContent('Nothing')
    expect(screen.getByText(/has no policy of its own/)).toBeInTheDocument()
  })

  it('shows counts, deleted and missing teams, truncation, retention and the model digest', async () => {
    const long = 'a-very-long-model-name-'.repeat(10)
    const base = report()
    stubFetch({
      report: () => ({
        status: 200,
        body: report({
          detections: {
            total: 1234,
            by_type: [{ type: 'EMAIL', count: 1000 }, { type: 'NEW_KIND', count: 234 }],
            by_team: [
              { team_id: 't9', name: 'Old', deleted: true, count: 1000 },
              { team_id: '', name: '', deleted: false, count: 234 },
            ],
            by_model: [{ model: long, count: 1234 }],
            teams_truncated: true,
            models_truncated: true,
          },
          name_recognition: { configured: true, source: 'catalog', model_id: 'distil', digest: 'sha256:abc' },
          counting: { ...base.counting, retention_days: 90, period_exceeds_retention: true },
        }),
      }),
    })
    renderAt('/org/privacy/report')
    await loaded()

    const counts = part('Replaced values')
    expect(counts).toHaveTextContent('1,234 replacements in total.')
    expect(counts).toHaveTextContent('Email addresses')
    expect(counts).toHaveTextContent('NEW_KIND')
    expect(counts).toHaveTextContent('Old (deleted)')
    expect(counts).toHaveTextContent('No team')
    expect(counts).toHaveTextContent(long)
    expect(within(counts).getAllByText(/Please note/)).toHaveLength(2)
    expect(part('Summary')).toHaveTextContent('Counts are deleted after 90 days')
    expect(part('Name recognition model')).toHaveTextContent('distil')
    expect(part('Name recognition model')).toHaveTextContent('sha256:abc')
  })

  it('does not name the model of a custom setup', async () => {
    stubFetch({
      report: () => ({ status: 200, body: report({ name_recognition: { configured: true, source: 'custom' } }) }),
    })
    renderAt('/org/privacy/report')
    await loaded()
    expect(part('Name recognition model')).toHaveTextContent('provided by the operator')
  })

  it('never asks for or shows term lists', async () => {
    const leaky = report() as PIIReport & { policy: { always_mask?: unknown } }
    leaky.policy.always_mask = [{ term: 'Zanzibar Secret', type: 'NAME' }]
    stubFetch({ report: () => ({ status: 200, body: leaky }) })
    renderAt('/org/privacy/report')
    await loaded()
    expect(document.body.textContent).not.toContain('Zanzibar')
    expect(requests.some((r) => r.url.includes('pii-policy'))).toBe(false)
  })
})

describe('report states', () => {
  it('offers a retry after a failure', async () => {
    let fail = true
    stubFetch({
      report: () => (fail ? { status: 500, body: { error: { message: 'x' } } } : { status: 200, body: report() }),
    })
    renderAt('/org/privacy/report')
    expect(screen.getByLabelText('Loading report')).toBeInTheDocument()
    expect(await screen.findByText('Failed to load the report.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Print / Save as PDF' })).toBeDisabled()
    fail = false
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await loaded()
  })

  it('shows the upgrade prompt without the license', async () => {
    stubFetch({
      report: () => ({ status: 403, body: { error: { code: 'feature_unavailable', message: 'requires Pro' } } }),
    })
    renderAt('/org/privacy/report')
    expect(await screen.findByText(/requires a Pro or Enterprise subscription/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Download CSV' })).not.toBeInTheDocument()
  })

  it.each([
    ['member', '/org/privacy/report', '/org/settings'],
    ['team_admin', '/org/privacy/report', '/org/settings'],
    ['org_admin', '/orgs/org-2/privacy/report', '/'],
  ])('sends nothing for a %s on %s', async (role, path, target) => {
    stubFetch({ role })
    renderAt(path)
    await waitFor(() => expect(location()).toBe(target))
    expect(reportRequests()).toHaveLength(0)
  })

  it('lets a system admin read the report of another organization', async () => {
    stubFetch({ role: 'system_admin', isSystemAdmin: true })
    renderAt('/orgs/org-2/privacy/report')
    await loaded()
    expect(reportRequests()[0].url).toContain('/api/v1/orgs/org-2/pii/report?')
    expect(reportRequests()[0].token).toBe('Bearer vl_sk_x')
  })

  it('is reached from the statistics view', async () => {
    stubFetch()
    renderAt('/org/privacy?view=statistics')
    await userEvent.click(await screen.findByRole('button', { name: 'Data protection report' }))
    await loaded()
    expect(location()).toBe('/org/privacy/report?range=30d')
  })
})

describe('report period', () => {
  const params = () => new URL(reportRequests().at(-1)!.url, 'http://x').searchParams

  it('puts a preset and a free range into the URL and the request', async () => {
    stubFetch()
    renderAt('/org/privacy/report')
    await loaded()

    await userEvent.click(screen.getByRole('button', { name: 'Last 90 days' }))
    await loaded()
    expect(location()).toBe('/org/privacy/report?range=90d')
    expect(Date.parse(params().get('to')!) - Date.parse(params().get('from')!)).toBe(90 * 86_400_000)

    await userEvent.type(screen.getByLabelText('From (UTC)'), '2026-01-01')
    await userEvent.type(screen.getByLabelText('To (UTC, included)'), '2026-01-31')
    await userEvent.click(screen.getByRole('button', { name: 'Show period' }))
    await loaded()
    expect(location()).toBe('/org/privacy/report?from=2026-01-01&to=2026-01-31')
    expect(params().get('from')).toBe('2026-01-01T00:00:00.000Z')
    expect(params().get('to')).toBe('2026-02-01T00:00:00.000Z')
  })

  it('explains an unusable range and sends nothing', async () => {
    stubFetch()
    renderAt('/org/privacy/report?from=2024-01-01&to=2026-01-01')
    expect(await screen.findByText('The period must not be longer than 400 days.')).toBeInTheDocument()
    await userEvent.clear(screen.getByLabelText('From (UTC)'))
    await userEvent.click(screen.getByRole('button', { name: 'Show period' }))
    expect(screen.getByText('Enter a start date.')).toBeInTheDocument()
    expect(reportRequests()).toHaveLength(0)
  })

  it('names an unknown preset', async () => {
    stubFetch()
    renderAt('/org/privacy/report?range=1y')
    expect(await screen.findByText(/unknown period/)).toBeInTheDocument()
    expect(reportRequests()).toHaveLength(0)
  })
})

describe('print and CSV', () => {
  const csvButton = () => screen.getByRole('button', { name: 'Download CSV' })

  it('prints', async () => {
    const print = vi.fn()
    vi.stubGlobal('print', print)
    stubFetch()
    renderAt('/org/privacy/report')
    await loaded()
    await userEvent.click(screen.getByRole('button', { name: 'Print / Save as PDF' }))
    expect(print).toHaveBeenCalledOnce()
  })

  it('saves the period of the report under the name of the server', async () => {
    stubFetch()
    renderAt('/org/privacy/report')
    await loaded()
    await userEvent.click(csvButton())

    expect(await screen.findByText('CSV downloaded.')).toBeInTheDocument()
    expect(saved).toEqual(['pii-detections_a_b.csv'])
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:report')
    const sent = reportRequests().at(-1)!
    expect(sent.url).toBe(
      '/api/v1/orgs/org-1/pii/report.csv?from=2026-11-01T00%3A00%3A00Z&to=2026-12-01T00%3A00%3A00Z',
    )
    expect(sent.token).toBe('Bearer vl_sk_x')
  })

  it.each([
    ['report_too_large', /Choose a shorter period/],
    ['internal', /server said no/],
  ])('reports the error %s', async (code, message) => {
    stubFetch({ csv: () => ({ status: 400, body: { error: { code, message: 'server said no' } } }) })
    renderAt('/org/privacy/report')
    await loaded()
    await userEvent.click(csvButton())
    expect(await screen.findByText(message)).toBeInTheDocument()
    expect(saved).toEqual([])
  })

  it('saves nothing when the session changes during the download', async () => {
    stubFetch({ duringCsv: () => localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_other') })
    renderAt('/org/privacy/report')
    await loaded()
    await userEvent.click(csvButton())
    await waitFor(() => expect(csvButton()).toBeEnabled())
    expect(saved).toEqual([])
    expect(createObjectURL).not.toHaveBeenCalled()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('sends nothing once another session is stored', async () => {
    stubFetch()
    renderAt('/org/privacy/report')
    await loaded()
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_other')
    const before = requests.length
    await userEvent.click(csvButton())
    await waitFor(() => expect(csvButton()).toBeEnabled())
    expect(requests).toHaveLength(before)
  })
})
