// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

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
import { messages } from './locale'
import { ENDPOINTS } from './locale/keys'
import { TYPE_LABELS } from '../typeLabels'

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
  unprotected_private_targets: 0,
  unprotected_external_targets: 0,
  unprotected_reasons: [],
  fallback_models: [],
  coverage_if_enabled: 'all',
  reason_if_enabled: 'ok',
  ...over,
})

const models = (items: PIIReportModel[], over: Partial<PIIReport['models']> = {}): PIIReport['models'] => ({
  total: items.length,
  unprotected: 0,
  unprotected_external: 0,
  unprotected_private_only: 0,
  not_reachable: 0,
  truncated: false,
  items,
  ...over,
})

function report(over: Partial<PIIReport> = {}): PIIReport {
  return {
    org: { id: 'org-1', name: 'Acme' },
    period: { from: '2026-11-01T00:00:00Z', to: '2026-12-01T00:00:00Z' },
    generated_at: '2026-12-22T10:30:00Z',
    version: '1.0.0',
    stored_policies_match: true,
    detectors: {
      always_on: ['email', 'phone', 'iban_de_compact'],
      format_only: [
        { id: 'card_digit_run', active_when_off: ['checksums'] },
        { id: 'tax_id_digit_run', active_when_off: ['german_ids'] },
      ],
      active_format_only: [],
      custom_patterns_count: 0,
      word_list_packs: [],
      custom_word_lists_count: 0,
    },
    limits: {
      counts: 'best_effort',
      targets_basis: 'configured_targets',
      coverage_endpoints: ['chat/completions', 'embeddings'],
      wildcard_names_reroutable: true,
      file_uploads_covered: false,
      mcp_covered: false,
    },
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
      never_mask_active: true,
      configured: true,
      version: 4,
      updated_at: '2026-10-05T08:00:00Z',
    },
    teams: { total: 0, enabling_pii: 0, truncated: false, items: [] },
    models: models([model()]),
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
      } else if (url.endsWith('/license')) {
        reply.body = { valid: true, features: ['pii_governance'] }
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
  const show = async (over: Partial<PIIReport> = {}) => {
    stubFetch({ report: () => ({ status: 200, body: report(over) }) })
    const view = renderAt('/org/privacy/report?range=30d')
    await loaded()
    return view
  }

  it('shows head, summary, settings and method', async () => {
    await show()

    expect(screen.getByText('Acme')).toBeInTheDocument()
    expect(
      screen.getByText('2026-11-01 00:00 UTC up to 2026-12-01 00:00 UTC, in whole hours'),
    ).toBeInTheDocument()
    expect(screen.getByText('2026-12-22 10:30 UTC')).toBeInTheDocument()
    expect(screen.getByText('Pseudonymization is on for the organization.')).toBeInTheDocument()
    expect(screen.getByText('0 values were replaced by pseudonyms in the period.')).toBeInTheDocument()

    const settings = within(part('Effective settings'))
    expect(settings.getByText('Server configuration (the organization cannot switch it off)')).toBeInTheDocument()
    expect(settings.getByText(/version 4, last changed 2026-10-05 08:00 UTC/)).toBeInTheDocument()
    expect(settings.getByText(/Name recognition by a model is not set up/)).toBeInTheDocument()
    expect(within(part('Teams with their own policy')).getByText(/No team has its own policy/)).toBeInTheDocument()
    expect(within(part('Replaced values')).getByText(/No values were replaced/)).toBeInTheDocument()
    expect(part('What is counted')).toHaveTextContent('kept without a time limit')
    expect(part('What is never stored')).toHaveTextContent('prompts or responses')
    expect(screen.queryByText(/Please note|Warning/)).not.toBeInTheDocument()
  })

  it('speaks of pseudonymization only and makes no compliance claim', async () => {
    await show()
    expect(document.body.textContent).not.toMatch(/anonymi[sz]/i)
    expect(document.body.textContent).not.toContain('GDPR-compliant')
    expect(part('What this report does not prove')).toHaveTextContent('designed to support GDPR compliance')
  })

  it('titles the PDF with the last included day', async () => {
    await show()
    expect(document.title).toBe('Data protection report - Acme - 2026-11-01 to 2026-11-30')
  })

  it('separates external from private exposure with the totals of the server', async () => {
    await show({
      models: models([model()], {
        total: 900,
        unprotected: 12,
        unprotected_external: 5,
        unprotected_private_only: 7,
        not_reachable: 2,
        truncated: true,
      }),
    })
    const summary = part('Summary')
    expect(summary).toHaveTextContent('5 of 900 models can send unprotected text to an external provider.')
    expect(summary).toHaveTextContent(
      '7 of 900 models pass unprotected text only to private addresses.',
    )
    expect(document.body.textContent).not.toContain('your own network')
    expect(summary).toHaveTextContent('2 models cannot be reached by any request and count as neither protected nor unprotected.')
    expect(part('Protection per model')).toHaveTextContent('shows 1 of 900 models')
  })

  it('warns at the very top when stored policies differ or could not be read', async () => {
    const { container } = await show({ stored_policies_match: false })
    const first = container.querySelector('article')!.firstElementChild!
    expect(first).toHaveTextContent('Warning: stored policies differ or could not be read.')
    expect(first).toHaveTextContent('This report shows what is enforced. Check the server log')
    expect(first.closest('[class*="print:hidden"]')).toBeNull()
  })

  it('says that the organization policy cannot be read, also for print', async () => {
    const base = report()
    const { container } = await show({
      stored_policies_match: false,
      policy: { ...base.policy, configured: false, unreadable: true },
    })
    const article = container.querySelector('article')!
    expect(article).toHaveTextContent('Warning: a stored policy cannot be read.')
    expect(part('Summary')).toHaveTextContent('requests that need the filter are refused')
    expect(part('Summary')).not.toHaveTextContent('Pseudonymization is on')
    expect(part('Effective settings')).toHaveTextContent('A policy is stored but cannot be read.')
    expect(part('Effective settings')).not.toHaveTextContent('No policy is stored')
    expect(part('Teams with their own policy')).toHaveTextContent('cannot be shown')
    expect(part('Teams with their own policy')).not.toHaveTextContent('Every team follows')
    expect(screen.getByText('Warning: a stored policy cannot be read.').closest('[class*="print:hidden"]')).toBeNull()
  })

  it('lists the teams whose policy cannot be read', async () => {
    const base = report()
    await show({
      teams: { ...base.teams, total: 2, unreadable_team_ids: ['t-named', 't-other'] },
      detections: { ...base.detections, total: 1, by_team: [{ team_id: 't-named', name: 'Sales', deleted: false, count: 1 }] },
    })
    expect(screen.getByText(/2 teams have a policy that cannot be read/)).toBeInTheDocument()
    const teams = part('Teams with their own policy')
    expect(teams).toHaveTextContent('Sales (t-named)')
    expect(teams).toHaveTextContent('t-other')
    expect(teams).not.toHaveTextContent('Every team follows')
    expect(within(teams).queryByRole('table')).not.toBeInTheDocument()
  })

  it('keeps the server order and explains every state without claiming more', async () => {
    const items = [
      model({
        name: 'mixed',
        coverage: 'partial',
        reason: 'partial',
        unprotected: true,
        targets: 3,
        unprotected_targets: 1,
        unprotected_external_targets: 1,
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
        unprotected_private_targets: 1,
        unprotected_reasons: ['model_private'],
      }),
      model({ name: 'ghost/*', coverage: 'not_reachable', reason: 'no_target', targets: 0 }),
      model({ name: 'future', coverage: 'mostly', reason: 'ok' }),
      model({ name: 'odd', coverage: 'none', reason: 'brand_new' }),
      model({ name: 'safe' }),
    ]
    await show({ models: models(items) })

    const table = within(part('Protection per model'))
    const rows = table.getAllByRole('row').slice(1)
    expect(rows.map((r) => r.querySelector('p')?.textContent)).toEqual([
      'mixed',
      'vendor/*',
      'ghost/*',
      'future',
      'odd',
      'safe',
    ])
    expect(rows[0]).toHaveTextContent('Partly pseudonymized')
    expect(rows[0]).toHaveTextContent('1 of 3 destinations receives the text unchanged.')
    expect(rows[0]).toHaveTextContent('Unprotected destination: 1 external.')
    expect(rows[0]).toHaveTextContent('Falls back to: backup')
    expect(rows[1]).toHaveTextContent('Not pseudonymized')
    expect(rows[1]).toHaveTextContent('wildcard')
    expect(rows[1]).toHaveTextContent('Unprotected destination: 1 at a private address.')
    expect(rows[1]).not.toHaveTextContent('1 of 1')
    expect(rows[2]).toHaveTextContent('Not reachable')
    expect(rows[2]).toHaveTextContent('neither as protected nor as unprotected')
    expect(rows[3]).toHaveTextContent('Unknown state (mostly)')
    expect(rows[3]).not.toHaveTextContent('replaces the values')
    expect(rows[3].textContent).not.toContain('Pseudonymized')
    expect(rows[4]).toHaveTextContent('does not know (brand_new)')
    expect(rows[5]).toHaveTextContent('VoidLLM replaces the values by pseudonyms before it sends the text')
  })

  it('takes the number of teams turning it on from the server', async () => {
    await show({
      policy: { ...report().policy, enabled: { value: false, set_by: 'global' }, configured: false },
      teams: {
        total: 800,
        enabling_pii: 600,
        truncated: true,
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
      models: models([
        model({
          coverage: 'none',
          reason: 'pii_disabled',
          unprotected: true,
          unprotected_targets: 1,
          unprotected_external_targets: 1,
          unprotected_reasons: ['pii_disabled'],
          coverage_if_enabled: 'partial',
          reason_if_enabled: 'partial',
        }),
      ]),
    })

    expect(part('Summary')).toHaveTextContent('600 teams turn it on for their own requests.')
    expect(part('Protection per model')).toHaveTextContent(
      'Where a team turns pseudonymization on: Partly pseudonymized.',
    )
    const teams = part('Teams with their own policy')
    expect(teams).toHaveTextContent('shows 2 of 800 teams')
    expect(teams).toHaveTextContent('Turns pseudonymization on')
    expect(teams).toHaveTextContent('Also detects: IP addresses')
    expect(teams).toHaveTextContent('from confidence 0.3')
    expect(teams).toHaveTextContent('2 additional terms are always replaced')
    expect(teams).toHaveTextContent('Nothing')
    expect(screen.getByText(/No organization policy is in force/)).toBeInTheDocument()
  })

  it('lists the detectors, their conditions and the word lists', async () => {
    const base = report()
    await show({
      policy: { ...base.policy, rules: { ...base.policy.rules, checksums: { value: false, set_by: 'org' } } },
      detectors: {
        ...base.detectors,
        active_format_only: ['card_digit_run'],
        custom_patterns_count: 4,
        word_list_packs: ['de-surnames', 'new-pack'],
        custom_word_lists_count: 2,
      },
    })
    const detected = part('What is detected besides the settings above')
    expect(detected).toHaveTextContent('German IBANs written without spaces')
    const [card, tax] = within(detected).getAllByRole('row').slice(1)
    expect(card).toHaveTextContent('13 to 19 digits')
    expect(card).toHaveTextContent('Running')
    expect(tax).toHaveTextContent('German, Swiss and Austrian identifiers')
    expect(tax).toHaveTextContent('Not running')
    expect(detected).toHaveTextContent('Custom patterns in the server configuration4')
    expect(detected).toHaveTextContent('German, Austrian and Swiss family names and new-pack')
    expect(detected).toHaveTextContent('Your own word lists2')
  })

  it('says how private and external are judged, with or without a field from the server', async () => {
    await show()
    expect(part('What this report does not prove')).toHaveTextContent(
      'An egress proxy behind it or an internal DNS name is not considered.',
    )
  })

  it('shows no detector as running while pseudonymization is off', async () => {
    const base = report()
    await show({
      policy: { ...base.policy, enabled: { value: false, set_by: 'global' } },
      detectors: { ...base.detectors, active_format_only: ['card_digit_run', 'tax_id_digit_run'] },
    })
    const rows = within(part('What is detected besides the settings above')).getAllByRole('row').slice(1)
    for (const row of rows) expect(row).toHaveTextContent('Not running: pseudonymization is off')
    expect(rows[1]).toHaveTextContent('that do not start with 0')
  })

  it('shows an unknown model source as unknown', async () => {
    await show({ name_recognition: { configured: true, source: 'remote', model_id: 'abc', digest: 'sha256:abc' } })
    const model = part('Name recognition model')
    expect(model).toHaveTextContent('Unknown kind of model (reported as: remote)')
    expect(model).not.toHaveTextContent('abc')
  })

  it('says that counts can still arrive', async () => {
    await show()
    expect(part('What is counted')).toHaveTextContent('can still be missing and appear in a later export')
  })

  it('labels the token counting endpoint', async () => {
    await show({ limits: { ...report().limits, coverage_endpoints: ['messages/count_tokens'] } })
    expect(part('What this report does not prove')).toHaveTextContent('Anthropic token counting')
  })

  it('says when the exempted words change nothing', async () => {
    await show({ policy: { ...report().policy, never_mask_active: false } })
    const settings = part('Effective settings')
    expect(settings).toHaveTextContent('Words exempted from the name recognition model')
    expect(settings).toHaveTextContent('1 (no effect at present)')
    expect(settings).toHaveTextContent('At present they change nothing.')
  })

  it('states every limit', async () => {
    await show()
    const limits = part('What this report does not prove')
    for (const line of [
      'not a record of where a single request went',
      'chat completions and embeddings',
      'through an alias or a more specific name',
      'File uploads are not checked.',
      'Tool calls over MCP are not covered.',
    ]) {
      expect(limits).toHaveTextContent(line)
    }
    expect(part('What is counted')).toHaveTextContent('best effort')
    expect(part('What is counted')).toHaveTextContent('The running hour is not part of a report.')
  })

  it('says that a period is empty', async () => {
    await show({ period: { from: '2026-12-22T00:00:00Z', to: '2026-12-22T00:00:00Z' } })
    expect(part('Summary')).toHaveTextContent('The period is empty')
    expect(part('Replaced values')).toHaveTextContent('The period is empty')
    expect(part('Summary')).not.toHaveTextContent('0 values were replaced')
    expect(document.title).toBe('Data protection report - Acme - 2026-12-22 to 2026-12-22')
  })

  it('shows counts, deleted and missing teams, truncation, retention and the model digest', async () => {
    const long = 'x'.repeat(200)
    const base = report()
    await show({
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
    })

    const counts = part('Replaced values')
    expect(counts).toHaveTextContent('1,234 replacements in total.')
    expect(counts).toHaveTextContent('Email addresses')
    expect(counts).toHaveTextContent('NEW_KIND')
    expect(counts).toHaveTextContent('Old (deleted)')
    expect(counts).toHaveTextContent('No team')
    // An unbroken name may wrap anywhere, also on paper.
    expect(within(counts).getByText(long)).toHaveClass('wrap-anywhere')
    expect(within(counts).getAllByText(/Please note/)).toHaveLength(2)
    expect(part('Summary')).toHaveTextContent('Counts are deleted after 90 days')
    expect(part('Name recognition model')).toHaveTextContent('distil')
    expect(part('Name recognition model')).toHaveTextContent('sha256:abc')
  })

  it.each([
    [true, 'Names are only found by rules and word lists.'],
    [false, 'The name rules are off, so names are found by word lists and term lists only, or not at all'],
  ])('says without a model how names are found, name rules on: %s', async (value, text) => {
    const base = report()
    await show({
      policy: { ...base.policy, rules: { ...base.policy.rules, names: { value, set_by: 'org' } } },
    })
    expect(part('Name recognition model')).toHaveTextContent(text)
  })

  it('says that a fallback can still receive the text while name recognition is down', async () => {
    await show()
    expect(part('What this report does not prove')).toHaveTextContent('can still receive the text unchanged')
  })

  it('does not name the model of a custom setup', async () => {
    await show({ name_recognition: { configured: true, source: 'custom' } })
    expect(part('Name recognition model')).toHaveTextContent('provided by the operator')
  })

  it.each([
    ['process_group', 'A helper process started by VoidLLM'],
    ['own_service', 'A separate service'],
  ])('says how name recognition runs: %s', async (runsAs, text) => {
    await show({ name_recognition: { configured: true, source: 'custom', runs_as: runsAs } })
    expect(part('Name recognition model')).toHaveTextContent(text)
  })

  it('never asks for or shows term lists', async () => {
    const leaky = report() as PIIReport & { policy: { always_mask?: unknown } }
    leaky.policy.always_mask = [{ term: 'Zanzibar Secret', type: 'NAME' }]
    await show(leaky)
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
    expect(await screen.findByText('This feature requires a Pro or Enterprise license')).toBeInTheDocument()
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

/** A report that shows every part with all the fixed wording it can have. */
function everything(): PIIReport {
  const base = report()
  const open = {
    unprotected: true,
    unprotected_targets: 1,
  }
  return report({
    org: { id: 'org-1', name: 'Zeta' },
    stored_policies_match: false,
    policy: { ...base.policy, enabled: { value: false, set_by: 'global' }, never_mask_active: false },
    detectors: {
      ...base.detectors,
      custom_patterns_count: 1234,
      word_list_packs: ['company-forms', 'de-places', 'en-places'],
      custom_word_lists_count: 2,
    },
    teams: {
      total: 18432,
      enabling_pii: 2,
      truncated: true,
      unreadable_team_ids: ['t7', 't6'],
      items: [
        {
          team_id: 't1',
          name: 'Zwei',
          enabled: true,
          enables_pii: true,
          enables_rules: ['ip_addresses'],
          min_score: 0.85,
          common_word_min_score: 0.7,
          always_mask_added: 2,
        },
        { team_id: 't2', name: 'Drei', enabled: false, enables_pii: false, enables_rules: [], always_mask_added: 0 },
      ],
    },
    models: models(
      [
        model({
          ...open,
          name: 'eins',
          coverage: 'partial',
          reason: 'partial',
          targets: 3,
          unprotected_external_targets: 1,
          unprotected_reasons: ['pii_filter_off', 'model_private'],
          fallback_models: ['zwei'],
          coverage_if_enabled: 'partial',
          reason_if_enabled: 'mixed_off',
        }),
        model({
          ...open,
          name: 'drei/*',
          type: 'audio_transcription',
          pattern: true,
          coverage: 'none',
          reason: 'pii_disabled',
          unprotected_private_targets: 1,
          unprotected_reasons: ['pii_disabled'],
        }),
        model({ name: 'vier', coverage: 'not_reachable', reason: 'no_target', targets: 0 }),
        model({ name: 'fünf', type: 'tts', coverage: 'mostly', reason: 'brand_new' }),
        model({ name: 'sechs', type: 'embedding' }),
      ],
      { total: 18432, unprotected_external: 1, unprotected_private_only: 1, not_reachable: 1, truncated: true },
    ),
    detections: {
      total: 18432,
      by_type: Object.keys(TYPE_LABELS).map((type) => ({ type, count: 1 })),
      by_team: [
        { team_id: 't9', name: 'Alt', deleted: true, count: 1 },
        { team_id: '', name: '', deleted: false, count: 1 },
        { team_id: 't8', name: '', deleted: false, count: 1 },
      ],
      by_model: [{ model: 'eins', count: 18432 }],
      teams_truncated: true,
      models_truncated: true,
    },
    limits: { ...base.limits, coverage_endpoints: [...ENDPOINTS] },
    name_recognition: { configured: true, source: 'custom' },
    counting: { ...base.counting, retention_days: 90, period_exceeds_retention: true },
  })
}

describe('report language', () => {
  const prefer = (language: string) => vi.spyOn(navigator, 'languages', 'get').mockReturnValue([language])
  const show = async (path: string, data: PIIReport = report()) => {
    stubFetch({ report: () => ({ status: 200, body: data }) })
    const view = renderAt(path)
    await screen.findByRole('article')
    return view
  }
  const article = () => screen.getByRole('article')

  it.each([
    ['de-DE', 'de', 'Zusammenfassung'],
    ['de', 'de', 'Zusammenfassung'],
    ['en-GB', 'en', 'Summary'],
    ['fr-FR', 'en', 'Summary'],
  ])('follows a browser that prefers %s', async (preferred, lang, heading) => {
    prefer(preferred)
    await show('/org/privacy/report')
    expect(article()).toHaveAttribute('lang', lang)
    expect(screen.getByRole('heading', { name: heading })).toBeInTheDocument()
    expect(location()).toBe('/org/privacy/report')
  })

  it.each([
    ['en-US', 'de', 'de'],
    ['de-DE', 'en', 'en'],
    ['de-DE', 'fr', 'de'],
  ])('with a browser in %s reads lang=%s from the address', async (preferred, param, lang) => {
    prefer(preferred)
    await show(`/org/privacy/report?lang=${param}`)
    expect(article()).toHaveAttribute('lang', lang)
  })

  it('switches, keeps the choice in the address and asks the server nothing anew', async () => {
    await show('/org/privacy/report?range=90d')
    const sent = reportRequests().length

    await userEvent.click(screen.getByRole('button', { name: 'Deutsch' }))
    expect(location()).toBe('/org/privacy/report?range=90d&lang=de')
    expect(article()).toHaveAttribute('lang', 'de')
    expect(screen.getByRole('button', { name: 'Deutsch' })).toHaveAttribute('aria-pressed', 'true')
    expect(reportRequests()).toHaveLength(sent)

    await userEvent.click(screen.getByRole('button', { name: 'Letzte 30 Tage' }))
    await screen.findByRole('article')
    expect(location()).toBe('/org/privacy/report?range=30d&lang=de')

    await userEvent.click(screen.getByRole('button', { name: 'English' }))
    expect(location()).toBe('/org/privacy/report?range=30d&lang=en')
    expect(article()).toHaveAttribute('lang', 'en')
  })

  it('keeps typed dates over a switch and words their errors anew', async () => {
    stubFetch()
    renderAt('/org/privacy/report?from=2024-01-01&to=2026-01-01')
    expect(await screen.findByText('The period must not be longer than 400 days.')).toBeInTheDocument()
    await userEvent.clear(screen.getByLabelText('From (UTC)'))
    await userEvent.type(screen.getByLabelText('From (UTC)'), '2025-02-03')
    await userEvent.click(screen.getByRole('button', { name: 'Deutsch' }))
    expect(screen.getByLabelText('Von (UTC)')).toHaveValue('2025-02-03')
    expect(screen.getByText('Der Zeitraum darf höchstens 400 Tage umfassen.')).toBeInTheDocument()
  })

  it('keeps the switch out of print', async () => {
    await show('/org/privacy/report')
    expect(screen.getByRole('group', { name: 'Report language' }).closest('[class*="print:hidden"]')).not.toBeNull()
  })

  it('formats numbers, dates and the PDF title in German', async () => {
    await show('/org/privacy/report?lang=de', everything())
    const text = article().textContent
    expect(text).toContain('01.11.2026, 00:00 UTC bis 01.12.2026, 00:00 UTC, in vollen Stunden')
    expect(text).toContain('22.12.2026, 10:30 UTC')
    expect(text).toContain('18.432 Ersetzungen insgesamt.')
    expect(text).toContain('Namenserkennung ab Konfidenz 0,85')
    expect(text).toContain('1.234')
    expect(document.title).toBe('Datenschutzbericht - Zeta - 01.11.2026 bis 30.11.2026')
  })

  // An unreadable organization policy hides what an unreadable team policy shows.
  it.each([
    ['team policies', everything, 'Teams mit nicht lesbarer Richtlinie:'],
    [
      'the organization policy',
      () => {
        const full = everything()
        return { ...full, policy: { ...full.policy, configured: false, unreadable: true } }
      },
      'Die Richtlinie der Organisation kann nicht gelesen werden.',
    ],
  ])('leaves no English on the German page, with %s unreadable', async (_, fixture, expected) => {
    // Word by word of each text node: adjacent elements must not run into one word.
    const words = () => {
      const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
      const found = new Set<string>()
      while (walker.nextNode()) {
        for (const word of walker.currentNode.textContent?.match(/\p{L}{3,}/gu) ?? []) found.add(word.toLowerCase())
      }
      return found
    }

    const english = await show('/org/privacy/report?lang=en', fixture())
    screen.getByTestId('location').textContent = ''
    const englishWords = words()
    english.unmount()

    await show('/org/privacy/report?lang=de', fixture())
    screen.getByTestId('location').textContent = ''
    const found = words()
    // The switch names each language in itself, and the address holds `lang=de`.
    found.delete('english')

    // Words that are the same in German, names of products and interfaces, and the data of the fixture.
    const shared = [
      // Also German words.
      'deutsch', 'was', 'version', 'text', 'private', 'installation', 'pseudonym', 'last', 'export', 'uploads',
      'tool', 'software', 'filter',
      'voidllm', 'proxy', 'server', 'status', 'team', 'teams', 'name', 'pro', 'enterprise', 'utc', 'csv', 'pdf',
      'ibans', 'mcp', 'alias', 'prompts', 'chat', 'completions', 'embeddings', 'rerank', 'reranking', 'score',
      'anthropic', 'messages', 'responses', 'token', 'dns', 'url', 'reasoning', 'digest',
      'zeta', 'zwei', 'drei', 'eins', 'vier', 'fünf', 'sechs', 'alt', 'mostly', 'brand', 'new',
    ]
    const left = [...found].filter((w) => englishWords.has(w) && !shared.includes(w))
    expect(left).toEqual([])
    // Neither the English short form nor a claim of compliance or of anonymity.
    const german = document.body.textContent!
    expect(german).not.toMatch(/\bPII\b|anonym|konform|compliant|—/i)
    expect(german).toContain('soll die Einhaltung der DSGVO unterstützen')
    expect(german).toContain('Warnung: Eine gespeicherte Richtlinie kann nicht gelesen werden.')
    expect(german).toContain(expected)
  })

  it('words the states, the download and its failures in German', async () => {
    let fail = true
    stubFetch({
      report: () => (fail ? { status: 500, body: {} } : { status: 200, body: report() }),
      csv: () => ({ status: 500, body: { error: { code: 'internal', message: 'server said no' } } }),
    })
    renderAt('/org/privacy/report?lang=de')
    expect(screen.getByLabelText('Bericht wird geladen')).toBeInTheDocument()
    expect(await screen.findByText('Der Bericht konnte nicht geladen werden.')).toBeInTheDocument()
    fail = false
    await userEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    await screen.findByRole('article')
    await userEvent.click(screen.getByRole('button', { name: 'CSV herunterladen' }))
    expect(await screen.findByText('Die CSV-Datei konnte nicht heruntergeladen werden.')).toBeInTheDocument()
    expect(screen.queryByText(/server said no/)).not.toBeInTheDocument()
  })

  it('words the upgrade prompt in German', async () => {
    stubFetch({
      report: () => ({ status: 403, body: { error: { code: 'feature_unavailable', message: 'requires Pro' } } }),
    })
    renderAt('/org/privacy/report?lang=de')
    expect(await screen.findByText('Diese Funktion erfordert eine Pro- oder Enterprise-Lizenz')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Mehr erfahren →' })).toBeInTheDocument()
  })

  it('has the same languages as the switch', () => {
    expect(Object.keys(messages)).toEqual(['en', 'de'])
    for (const [language, texts] of Object.entries(messages)) expect(texts.lang).toBe(language)
  })
})
