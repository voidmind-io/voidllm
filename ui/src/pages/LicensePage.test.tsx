import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { ToastProvider } from '../hooks/useToast'
import LicensePage from './LicensePage'
import { licenseCatalog } from '../test/licenseCatalog'

const ME_ADMIN = {
  id: 'u1',
  email: 'admin@example.com',
  display_name: 'Admin',
  role: 'system_admin',
  org_id: 'org-1',
  is_system_admin: true,
}

const COMMUNITY = {
  edition: 'community',
  valid: true,
  features: [],
  max_orgs: 1,
  max_teams: 3,
  fallback_max_depth: 0,
}

function setupFetch(license: unknown) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = typeof input === 'string' ? input : input.toString()
    let body: unknown = {}
    if (url.endsWith('/api/v1/me')) body = ME_ADMIN
    else if (url.endsWith('/api/v1/license')) body = license
    return { ok: true, status: 200, statusText: 'OK', json: () => Promise.resolve(body) }
  }))
}

function renderPage() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <MemoryRouter>
          <LicensePage />
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  )
}

describe('LicensePage trial card', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  it('shows the trial card for community', async () => {
    setupFetch(COMMUNITY)
    renderPage()
    expect(await screen.findByText('Try Enterprise free for 30 days')).toBeInTheDocument()
  })

  it('hints that Redis is configured but inactive without the license', async () => {
    setupFetch({ ...COMMUNITY, redis_configured: true, redis_active: false, redis_status: 'unlicensed', redis_restart_required: false })
    renderPage()
    expect(await screen.findByText(/Redis is configured but inactive/)).toBeInTheDocument()
    expect(screen.getByText(/requires an Enterprise license/)).toBeInTheDocument()
  })

  it('asks for a restart once the license includes multi-instance support', async () => {
    setupFetch({ ...COMMUNITY, redis_configured: true, redis_active: false, redis_status: 'unlicensed', redis_restart_required: true })
    renderPage()
    expect(await screen.findByText(/Restart VoidLLM to start using Redis/)).toBeInTheDocument()
  })

  it('says when Redis did not answer at startup', async () => {
    setupFetch({ ...COMMUNITY, redis_configured: true, redis_active: false, redis_status: 'unreachable' })
    renderPage()
    expect(await screen.findByText(/Redis did not answer at startup/)).toBeInTheDocument()
    expect(screen.queryByText(/Restart VoidLLM to start using Redis/)).not.toBeInTheDocument()
  })

  it('reports an invalid Redis configuration without a restart hint', async () => {
    setupFetch({ ...COMMUNITY, redis_configured: true, redis_active: false, redis_status: 'config_error', redis_restart_required: false })
    renderPage()
    expect(await screen.findByText(/Redis configuration is invalid/)).toBeInTheDocument()
    expect(screen.queryByText(/Restart VoidLLM to start using Redis/)).not.toBeInTheDocument()
  })

  it('asks for a restart when the license no longer entitles active Redis', async () => {
    setupFetch({ ...COMMUNITY, redis_configured: true, redis_active: true, redis_status: 'active', redis_restart_required: true })
    renderPage()
    expect(await screen.findByText(/Restart required: Redis is no longer licensed/)).toBeInTheDocument()
  })

  it('shows no Redis hint when Redis is active', async () => {
    setupFetch({ ...COMMUNITY, redis_configured: true, redis_active: true, redis_status: 'active' })
    renderPage()
    await screen.findByText('Try Enterprise free for 30 days')
    expect(screen.queryByText(/Redis is configured but inactive/)).not.toBeInTheDocument()
  })

  it('shows no trial link until the license has loaded, then links with the encoded instance id', async () => {
    let release: () => void = () => {}
    const gate = new Promise<void>((resolve) => { release = resolve })
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      let body: unknown = {}
      if (url.endsWith('/api/v1/me')) body = ME_ADMIN
      else if (url.endsWith('/api/v1/license')) {
        await gate
        body = { ...COMMUNITY, instance_id: 'a b/1' }
      }
      return { ok: true, status: 200, statusText: 'OK', json: () => Promise.resolve(body) }
    }))
    renderPage()
    expect(screen.queryByRole('link', { name: 'Request trial on voidllm.ai' })).not.toBeInTheDocument()
    release()
    const link = await screen.findByRole('link', { name: 'Request trial on voidllm.ai' })
    expect(link).toHaveAttribute('href', 'https://voidllm.ai/trial?instance_id=a%20b%2F1')
    expect(link).toHaveAttribute('target', '_blank')
    expect(link).toHaveAttribute('rel', 'noopener noreferrer')
  })

  it('links without a query param when the instance id is empty', async () => {
    setupFetch({ ...COMMUNITY, instance_id: '' })
    renderPage()
    const link = await screen.findByRole('link', { name: 'Request trial on voidllm.ai' })
    expect(link).toHaveAttribute('href', 'https://voidllm.ai/trial')
  })

  it('has no trial form fields or consent checkboxes', async () => {
    setupFetch({ ...COMMUNITY, instance_id: 'inst-1' })
    renderPage()
    await screen.findByText('Try Enterprise free for 30 days')
    expect(screen.queryByLabelText('Work email')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Company (optional)')).not.toBeInTheDocument()
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /trial/i })).not.toBeInTheDocument()
  })
})

describe('LicensePage banners and pricing', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  it('shows the trial banner with time left and a pricing link', async () => {
    setupFetch({
      ...COMMUNITY,
      edition: 'enterprise',
      trial: true,
      plan: 'enterprise',
      days_left: 0,
      expires_at: new Date(Date.now() + 12 * 24 * 60 * 60 * 1000 + 60 * 60 * 1000).toISOString(),
    })
    renderPage()
    expect(await screen.findByText('Enterprise trial expires in 12 days')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'View pricing' })).toHaveAttribute('href', 'https://voidllm.ai/#pricing')
    expect(screen.queryByText('Try Enterprise free for 30 days')).not.toBeInTheDocument()
  })

  it('shows the expired banner with restart hint', async () => {
    setupFetch({ ...COMMUNITY, trial: false, expired: true, expired_trial: true, restart_required: true })
    renderPage()
    expect(await screen.findByText('Your trial has ended. Enterprise features are off.')).toBeInTheDocument()
    expect(screen.getByText('Restart VoidLLM to finish switching off the features that started with the license.')).toBeInTheDocument()
  })

  it('shows the license-expired banner for a paid expiry', async () => {
    setupFetch({ ...COMMUNITY, trial: false, expired: true, expired_trial: false, restart_required: true })
    renderPage()
    expect(await screen.findByText('Your license has expired. Paid features are off.')).toBeInTheDocument()
    expect(screen.queryByText('Your trial has ended. Enterprise features are off.')).not.toBeInTheDocument()
    expect(screen.getByText('Restart VoidLLM to finish switching off the features that started with the license.')).toBeInTheDocument()
  })

  it('omits the restart hint when no restart is required', async () => {
    setupFetch({ ...COMMUNITY, trial: false, expired: true, expired_trial: true, restart_required: false })
    renderPage()
    await screen.findByText('Your trial has ended. Enterprise features are off.')
    expect(screen.queryByText(/Restart VoidLLM to finish/)).not.toBeInTheDocument()
  })

  it('shows the new prices and links', async () => {
    setupFetch(COMMUNITY)
    renderPage()
    expect(await screen.findByText('99 EUR/month')).toBeInTheDocument()
    expect(screen.getByText('399 EUR/month')).toBeInTheDocument()
    expect(screen.getByText('from about 1,000 EUR/month, billed annually')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Contact us' })).toHaveAttribute('href', 'mailto:hello@voidmind.io')
    expect(screen.getByRole('link', { name: 'Upgrade to Pro' })).toHaveAttribute('href', 'https://voidllm.ai/#pricing')
    expect(screen.getByRole('link', { name: 'Upgrade to Enterprise' })).toHaveAttribute('href', 'https://voidllm.ai/#pricing')
    expect(screen.queryByText(/\$299|\$799/)).not.toBeInTheDocument()
  })
})

describe('LicensePage version stat', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  it('renders the Version stat even when the license request fails', async () => {
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      if (url.endsWith('/api/v1/me')) {
        return { ok: true, status: 200, statusText: 'ok', json: () => Promise.resolve(ME_ADMIN) }
      }
      if (url.endsWith('/api/v1/system/update-check')) {
        return {
          ok: true,
          status: 200,
          statusText: 'ok',
          json: () => Promise.resolve({ current_version: '1.2.3' }),
        }
      }
      return { ok: false, status: 500, statusText: 'err', json: () => Promise.resolve({}) }
    }))
    renderPage()
    expect(await screen.findByText('Version')).toBeInTheDocument()
    expect(await screen.findByText('1.2.3')).toBeInTheDocument()
    expect(screen.queryByText('Plan')).not.toBeInTheDocument()
  })
})

describe('LicensePage plan display', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  const future = (ms: number) => new Date(Date.now() + ms).toISOString()
  const DAY = 24 * 60 * 60 * 1000

  it('shows Pro for an enterprise-edition license with plan pro', async () => {
    setupFetch({ ...COMMUNITY, edition: 'enterprise', plan: 'pro', features: ['cost_reports'], max_orgs: -1, max_teams: -1 })
    renderPage()
    expect(await screen.findAllByText('Pro')).not.toHaveLength(0)
    expect(screen.getByText('Upgrade to Enterprise')).toBeInTheDocument()
  })

  it('shows Enterprise for plan enterprise without upgrade cards', async () => {
    setupFetch({ ...COMMUNITY, edition: 'enterprise', plan: 'enterprise', max_orgs: -1, max_teams: -1 })
    renderPage()
    expect((await screen.findAllByText('Enterprise')).length).toBeGreaterThan(0)
    expect(screen.queryByText('Upgrade to Enterprise')).not.toBeInTheDocument()
  })

  it('labels a trial and words the remaining time from expires_at', async () => {
    setupFetch({
      ...COMMUNITY,
      edition: 'enterprise',
      plan: 'enterprise',
      trial: true,
      days_left: 0,
      expires_at: future(3 * DAY + 60 * 60 * 1000),
      max_orgs: -1,
      max_teams: -1,
    })
    renderPage()
    expect((await screen.findAllByText('Enterprise (Trial)')).length).toBeGreaterThan(0)
    expect(screen.getByText('Enterprise trial expires in 3 days')).toBeInTheDocument()
  })
})

describe('LicensePage expiry clock', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    vi.useFakeTimers({ shouldAdvanceTime: true })
    localStorage.clear()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  const paid = (expiresAt: string) => ({
    ...COMMUNITY, edition: 'enterprise', plan: 'pro', expires_at: expiresAt, max_orgs: -1, max_teams: -1,
    feature_catalog: licenseCatalog('pro'),
  })
  const ended = (expiresAt: string) => ({
    ...COMMUNITY, plan: 'community', expires_at: expiresAt, expired: true, expired_trial: false,
    feature_catalog: licenseCatalog('community'),
  })

  /** Serves whatever answer() returns and counts the license requests. */
  function serveLicense(answer: () => unknown) {
    const calls = { license: 0 }
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      let body: unknown = {}
      if (url.endsWith('/api/v1/me')) body = ME_ADMIN
      else if (url.endsWith('/api/v1/license')) {
        calls.license += 1
        body = answer()
      }
      return { ok: true, status: 200, statusText: 'OK', json: () => Promise.resolve(body) }
    }))
    return calls
  }

  const advance = (ms: number) => act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })

  it('changes to the expired response of the server when the expiry passes', async () => {
    const expiresAt = new Date(Date.now() + 50_000).toISOString()
    const end = Date.parse(expiresAt)
    serveLicense(() => (Date.now() < end ? paid(expiresAt) : ended(expiresAt)))
    renderPage()
    expect(await screen.findByText(/License expires in 1 minute/)).toBeInTheDocument()

    await advance(55_000)

    expect(await screen.findByText('Your license has expired. Paid features are off.')).toBeInTheDocument()
    expect(screen.getByText(/^License expired \(/)).toBeInTheDocument()
    expect(screen.getAllByText('Expired').length).toBeGreaterThan(0)
    expect(screen.getByRole('button', { name: 'Activate License' })).toBeInTheDocument()
    expect(screen.getAllByText('Not included').length).toBeGreaterThan(0)
  })

  it('does not call a license expired while a fast client clock is ahead, and asks again', async () => {
    const expiresAt = new Date(Date.now() - 10 * 60_000).toISOString()
    let serverEnded = false
    const calls = serveLicense(() => (serverEnded ? ended(expiresAt) : paid(expiresAt)))
    renderPage()
    expect(await screen.findByText(/License expiry time reached/)).toBeInTheDocument()
    expect(screen.queryByText('Expired')).not.toBeInTheDocument()

    await advance(61_000)
    await advance(61_000)
    expect(calls.license).toBeGreaterThanOrEqual(3)

    serverEnded = true
    await advance(61_000)
    expect(await screen.findByText('Your license has expired. Paid features are off.')).toBeInTheDocument()

    const after = calls.license
    await advance(3 * 61_000)
    expect(calls.license).toBe(after)
  })

  it('shows expired when the server says so although a slow client clock does not', async () => {
    serveLicense(() => ({ ...paid(new Date(Date.now() + 3_600_000).toISOString()), valid: false, plan: 'community' }))
    renderPage()
    expect(await screen.findByText(/^License expired \(/)).toBeInTheDocument()
    expect(screen.getByRole('group', { name: 'Status' })).toHaveTextContent('Expired')
  })

  it('sends one request for a license the server already reports as expired', async () => {
    const calls = serveLicense(() => ended(new Date(Date.now() - 3_600_000).toISOString()))
    renderPage()
    await screen.findByText('Your license has expired. Paid features are off.')
    await advance(3 * 61_000)
    expect(calls.license).toBe(1)
  })
})

describe('LicensePage restart notice', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  it('names the features that wait for a restart', async () => {
    setupFetch({ ...COMMUNITY, restart_required_for: ['audit_logs', 'multi_instance'], feature_catalog: licenseCatalog('community') })
    renderPage()
    expect(await screen.findByText('Restart VoidLLM to start: Audit logs, Multiple instances with Redis.')).toBeInTheDocument()
  })

  it('shows no notice when nothing waits', async () => {
    setupFetch({ ...COMMUNITY, restart_required_for: [] })
    renderPage()
    await screen.findByText('Try Enterprise free for 30 days')
    expect(screen.queryByText('Restart required.')).not.toBeInTheDocument()
  })
})

describe('LicensePage name detection', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  it.each([
    ['license_required', /in its own container needs an Enterprise license/],
    ['helper_license_required', /has no valid license of its own/],
    ['unavailable', /is not reachable or not ready/],
  ])('shows a notice for %s', async (state, title) => {
    setupFetch({ ...COMMUNITY, pii_ner: { mode: 'sidecar', state } })
    renderPage()
    expect(await screen.findByText(title)).toBeInTheDocument()
    expect(screen.getByText(/requests that need PII protection are refused/i)).toBeInTheDocument()
  })

  it.each([
    ['remote', 'ready'],
    ['managed', 'unavailable'],
  ])('shows no notice for %s and %s', async (mode, state) => {
    setupFetch({ ...COMMUNITY, pii_ner: { mode, state } })
    renderPage()
    await screen.findByText('Try Enterprise free for 30 days')
    expect(screen.queryByText(/detection container|in its own container/)).not.toBeInTheDocument()
  })

  it('drops the notice after a key is entered', async () => {
    let activated = false
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input.toString()
      let body: unknown = {}
      if (url.endsWith('/api/v1/me')) body = ME_ADMIN
      else if (url.endsWith('/api/v1/settings/license') && init?.method === 'PUT') activated = true
      else if (url.endsWith('/api/v1/license')) {
        body = { ...COMMUNITY, pii_ner: { mode: 'remote', state: activated ? 'ready' : 'license_required' } }
      }
      return { ok: true, status: 200, statusText: 'OK', json: () => Promise.resolve(body) }
    }))
    renderPage()
    await screen.findByText(/in its own container needs an Enterprise license/)
    await userEvent.type(screen.getByLabelText('License Key'), 'key')
    await userEvent.click(screen.getByRole('button', { name: 'Activate License' }))
    await waitFor(() =>
      expect(screen.queryByText(/in its own container needs an Enterprise license/)).not.toBeInTheDocument(),
    )
  })
})

describe('LicensePage features per plan', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  const licensed = (plan: 'pro' | 'enterprise', extra: object = {}) => ({
    ...COMMUNITY, edition: 'enterprise', plan, max_orgs: -1, max_teams: -1,
    feature_catalog: licenseCatalog(plan), ...extra,
  })

  async function group(title: string) {
    return within(await screen.findByRole('region', { name: title }))
  }

  const row = (name: string) => screen.getByText(name, { exact: false, selector: 'li > span' }).closest('li') as HTMLElement

  it('groups the catalog and marks what community does not have', async () => {
    setupFetch({ ...COMMUNITY, feature_catalog: licenseCatalog('community') })
    renderPage()
    expect((await group('Community')).getByText('PII masking')).toBeInTheDocument()
    expect((await group('Community')).getByText('Usage export (CSV and JSON)')).toBeInTheDocument()
    expect((await group('Pro')).getAllByText('Not included')).toHaveLength(3)
    expect((await group('Enterprise')).getAllByText('Not included')).toHaveLength(3)
    expect((await group('Community')).queryByText('Not included')).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Upgrade to Pro' })).toBeInTheDocument()
    expect(screen.getByText('Try Enterprise free for 30 days')).toBeInTheDocument()
  })

  it('words the state of each included feature and says nothing when it is unknown', async () => {
    setupFetch(licensed('enterprise', {
      feature_catalog: licenseCatalog('enterprise', {
        sso_oidc: 'not_configured', audit_logs: 'restart_required', multi_instance: undefined,
      }),
    }))
    renderPage()
    await group('Enterprise')
    expect(row('SSO / OIDC')).toHaveTextContent('Not configured')
    expect(row('Audit logs')).toHaveTextContent('Restart needed')
    expect(row('PII masking')).toHaveTextContent('Active')
    expect(row('Multiple instances with Redis').textContent).toBe('Multiple instances with Redis, included')
    expect(screen.queryByText('Not included')).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /Upgrade to/ })).not.toBeInTheDocument()
    expect(screen.queryByText('Enterprise Plus')).not.toBeInTheDocument()
  })

  it('tells a feature that stops at the next restart from one that needs a restart', async () => {
    setupFetch({
      ...COMMUNITY,
      feature_catalog: licenseCatalog('community', { audit_logs: 'stops_on_restart' }),
    })
    renderPage()
    await group('Enterprise')
    expect(row('Audit logs').textContent).toBe('Audit logs, not includedStops at the next restart')
    expect(row('Audit logs')).not.toHaveTextContent('Restart needed')
    expect(row('SSO / OIDC')).toHaveTextContent('Not included')
  })

  it('shows no state text for a state it does not know', async () => {
    setupFetch(licensed('enterprise', { feature_catalog: licenseCatalog('enterprise', { audit_logs: 'something_new' }) }))
    renderPage()
    await group('Enterprise')
    expect(row('Audit logs').textContent).toBe('Audit logs, included')
  })

  it('offers only Enterprise to Pro', async () => {
    setupFetch(licensed('pro'))
    renderPage()
    expect((await group('Pro')).queryByText('Not included')).not.toBeInTheDocument()
    expect((await group('Enterprise')).getAllByText('Not included')).toHaveLength(3)
    expect(screen.getByRole('link', { name: 'Upgrade to Enterprise' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Upgrade to Pro' })).not.toBeInTheDocument()
    expect(screen.queryByText('Try Enterprise free for 30 days')).not.toBeInTheDocument()
  })

  it('shows a trial with everything included', async () => {
    setupFetch(licensed('enterprise', { trial: true, expires_at: new Date(Date.now() + 3 * 86_400_000 + 3_600_000).toISOString() }))
    renderPage()
    expect(await screen.findByText('Enterprise trial expires in 3 days')).toBeInTheDocument()
    expect((await group('Enterprise')).queryByText('Not included')).not.toBeInTheDocument()
  })

  it('shows an ended trial as expired with the paid features off', async () => {
    setupFetch({
      ...COMMUNITY, expired: true, expired_trial: true, expires_at: new Date(Date.now() - 86_400_000).toISOString(),
      feature_catalog: licenseCatalog('community'),
    })
    renderPage()
    expect(await screen.findByText('Your trial has ended. Enterprise features are off.')).toBeInTheDocument()
    expect((await group('Enterprise')).getAllByText('Not included')).toHaveLength(3)
  })

  it('lists support apart from the features', async () => {
    setupFetch(licensed('pro'))
    renderPage()
    expect(await screen.findByRole('heading', { name: 'Support' })).toBeInTheDocument()
    expect(screen.getByText('Priority email support, 48h response')).toBeInTheDocument()
    expect(screen.getByText('Dedicated Slack support, 24h response')).toBeInTheDocument()
    expect((await group('Pro')).queryByText(/support/i)).not.toBeInTheDocument()
  })

  it('does not advertise features that do not exist', async () => {
    setupFetch({ ...COMMUNITY, feature_catalog: licenseCatalog('community') })
    renderPage()
    await group('Community')
    expect(document.body.textContent).not.toMatch(/custom roles|retention|cross-org/i)
  })

  it.each([
    ['missing', undefined],
    ['empty', []],
    ['not a list', null],
  ])('does not crash when the catalog is %s', async (_, feature_catalog) => {
    setupFetch({ ...COMMUNITY, feature_catalog, restart_required_for: ['audit_logs'] })
    renderPage()
    expect(await screen.findAllByText('The feature list is not available.')).toHaveLength(3)
    expect(screen.getByText('Restart VoidLLM to start: audit_logs.')).toBeInTheDocument()
  })

  it('falls back to the id for a feature the catalog does not name', async () => {
    setupFetch({ ...COMMUNITY, feature_catalog: licenseCatalog('community'), restart_required_for: ['audit_logs', 'brand_new'] })
    renderPage()
    expect(await screen.findByText('Restart VoidLLM to start: Audit logs, brand_new.')).toBeInTheDocument()
  })

  it('says why the Activate button is disabled until a key is entered', async () => {
    setupFetch(COMMUNITY)
    renderPage()
    const button = await screen.findByRole('button', { name: 'Activate License' })
    expect(button).toBeDisabled()
    expect(button).toHaveAccessibleDescription('Enter a license key to enable this button.')
    await userEvent.type(screen.getByLabelText('License Key'), 'k')
    expect(button).toBeEnabled()
    expect(button).not.toHaveAttribute('aria-describedby')
    expect(screen.queryByText('Enter a license key to enable this button.')).not.toBeInTheDocument()
  })

  it('shows nothing of the license to a non-admin', async () => {
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      let body: unknown = {}
      if (url.endsWith('/api/v1/me')) body = { ...ME_ADMIN, role: 'org_admin', is_system_admin: false }
      else if (url.endsWith('/api/v1/license')) body = { ...COMMUNITY, feature_catalog: licenseCatalog('community') }
      return { ok: true, status: 200, statusText: 'OK', json: () => Promise.resolve(body) }
    }))
    renderPage()
    await waitFor(() => expect(screen.queryByRole('heading', { name: 'License' })).not.toBeInTheDocument())
    expect(screen.queryByRole('button', { name: 'Activate License' })).not.toBeInTheDocument()
  })
})
