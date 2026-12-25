import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider, onlineManager } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { ToastProvider } from '../hooks/useToast'
import LicensePage from './LicensePage'
import { formatDate } from '../lib/utils'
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

/** The expiry fields of a license that has `ms` left by the server clock. */
const expiring = (ms: number) => ({
  expires_at: new Date(Date.now() + ms).toISOString(),
  expires_in_seconds: Math.round(ms / 1000),
})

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

  it('hides the trial card after an ended trial but keeps the ways to buy and to enter a key', async () => {
    setupFetch({ ...COMMUNITY, expired: true, expired_trial: true, feature_catalog: licenseCatalog('community') })
    renderPage()
    expect(await screen.findByText('Your trial has ended. Enterprise features are off.')).toBeInTheDocument()
    expect(screen.queryByText('Try Enterprise free for 30 days')).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Request trial on voidllm.ai' })).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Upgrade to Pro' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Upgrade to Enterprise' })).toBeInTheDocument()
    expect(screen.getByLabelText('License Key')).toBeInTheDocument()
  })

  it('shows neither the trial card nor a banner when a trial ended before the restart', async () => {
    setupFetch({ ...COMMUNITY, expired: false, expired_trial: false, trial_used: true, feature_catalog: licenseCatalog('community') })
    renderPage()
    expect(await screen.findByRole('link', { name: 'Upgrade to Pro' })).toBeInTheDocument()
    expect(screen.queryByText('Try Enterprise free for 30 days')).not.toBeInTheDocument()
    expect(screen.queryByText(/Your trial has ended|Your license has expired/)).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Upgrade to Enterprise' })).toBeInTheDocument()
    expect(screen.getByLabelText('License Key')).toBeInTheDocument()
  })

  it('keeps the trial card after an ended paid license', async () => {
    setupFetch({ ...COMMUNITY, expired: true, expired_trial: false, trial_used: false })
    renderPage()
    expect(await screen.findByText(/Your license has expired/)).toBeInTheDocument()
    expect(screen.getByText('Try Enterprise free for 30 days')).toBeInTheDocument()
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
      ...expiring(12 * 24 * 60 * 60 * 1000 + 60 * 60 * 1000),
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
      ...expiring(3 * DAY + 60 * 60 * 1000),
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
    vi.restoreAllMocks()
    window.dispatchEvent(new Event('visibilitychange'))
    onlineManager.setOnline(true)
  })

  const HOUR = 3_600_000

  /**
   * A server with its own clock, `ahead` of which the client runs. The license
   * ends `lasts` from now; `swapped` marks it as expired, as the server does
   * some time later.
   */
  function server(lasts: number, ahead = 0) {
    const start = performance.now()
    const expiresAt = new Date(Date.now() + lasts).toISOString()
    vi.setSystemTime(Date.now() + ahead)
    const state = { calls: 0, swapped: false, extra: {} as object }
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      let body: unknown = {}
      if (url.endsWith('/api/v1/me')) body = ME_ADMIN
      else if (url.endsWith('/api/v1/license')) {
        state.calls += 1
        const left = lasts - (performance.now() - start)
        const over = left <= 0
        body = {
          ...COMMUNITY,
          edition: over ? 'community' : 'enterprise',
          plan: over ? 'community' : 'pro',
          valid: state.swapped || !over,
          expired: state.swapped,
          expires_at: expiresAt,
          expires_in_seconds: Math.ceil(left / 1000),
          feature_catalog: licenseCatalog(over ? 'community' : 'pro'),
          ...state.extra,
        }
      }
      return { ok: true, status: 200, statusText: 'OK', json: () => Promise.resolve(body) }
    }))
    return state
  }

  const advance = (ms: number) => act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })

  it.each([
    ['right', 0],
    ['fast', 5 * HOUR],
    ['slow', -5 * HOUR],
  ])('follows the server duration with a %s client clock', async (_, ahead) => {
    const srv = server(50_000, ahead)
    renderPage()
    expect(await screen.findByText(/License expires in 1 minute/)).toBeInTheDocument()

    await advance(40_000)
    expect(srv.calls).toBe(1)
    expect(screen.queryByText(/checking|expired/i)).not.toBeInTheDocument()

    await advance(15_000)
    expect(await screen.findByText(/^License expired \(/)).toBeInTheDocument()
    expect(screen.getByRole('group', { name: 'Status' })).toHaveTextContent('Expired')
    expect(srv.calls).toBe(2)
  })

  it('says it is checking only once the duration has passed and the server still says valid', async () => {
    const srv = server(50_000, -5 * HOUR)
    srv.extra = { valid: true }
    renderPage()
    await screen.findByText(/License expires in 1 minute/)

    await advance(55_000)

    expect(await screen.findByText(/License expiry time reached .* Checking with the server/)).toBeInTheDocument()
    expect(screen.queryByText('Expired')).not.toBeInTheDocument()
    const reached = srv.calls
    await advance(20_000)
    expect(srv.calls).toBeGreaterThan(reached)
  })

  function setHidden(hidden: boolean) {
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue(hidden ? 'hidden' : 'visible')
    window.dispatchEvent(new Event('visibilitychange'))
  }

  it.each([
    ['the tab becomes visible', () => {}, () => setHidden(false)],
    // Stays hidden, so only the reconnect can be what asks.
    ['the network returns', () => onlineManager.setOnline(false), () => onlineManager.setOnline(true)],
  ])('asks once when %s after the time is up', async (_, goOffline, comeBack) => {
    const srv = server(50_000)
    renderPage()
    await screen.findByText(/License expires in 1 minute/)

    await act(async () => {
      setHidden(true)
      goOffline()
    })
    await advance(55_000)
    expect(srv.calls).toBe(1)

    await act(async () => comeBack())

    expect(await screen.findByText(/^License expired \(/)).toBeInTheDocument()
    expect(srv.calls).toBe(2)
  })

  it('does not ask on return while there is time left', async () => {
    const srv = server(HOUR)
    renderPage()
    await screen.findByText(/License expires/)

    await act(async () => {
      setHidden(true)
      onlineManager.setOnline(false)
    })
    await advance(10_000)
    await act(async () => {
      setHidden(false)
      onlineManager.setOnline(true)
    })
    await advance(1000)

    expect(srv.calls).toBe(1)
  })

  it('asks a bounded number of times for the expired mark', async () => {
    const srv = server(-1000)
    renderPage()
    await screen.findByText(/^License expired \(/)

    for (let i = 0; i < 8; i++) await advance(61_000)

    expect(srv.calls).toBe(6)
  })

  it('shows the expired response once the server marks it and then stops asking', async () => {
    const srv = server(-1000)
    renderPage()
    await screen.findByText(/^License expired \(/)

    srv.swapped = true
    srv.extra = { expired_trial: true, restart_required: true }
    await advance(61_000)

    expect(await screen.findByText('Your trial has ended. Enterprise features are off.')).toBeInTheDocument()
    expect(screen.getByText(/Restart VoidLLM to finish switching off/)).toBeInTheDocument()
    const after = srv.calls
    await advance(3 * 61_000)
    expect(srv.calls).toBe(after)
  })
})

describe('LicensePage load failure', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  it('offers another try instead of an endless skeleton', async () => {
    let fail = true
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      if (url.endsWith('/api/v1/license') && fail) {
        return { ok: false, status: 500, statusText: 'err', json: () => Promise.resolve({}) }
      }
      const body = url.endsWith('/api/v1/me') ? ME_ADMIN : url.endsWith('/api/v1/license') ? COMMUNITY : {}
      return { ok: true, status: 200, statusText: 'OK', json: () => Promise.resolve(body) }
    }))
    renderPage()
    expect(await screen.findByRole('alert')).toHaveTextContent('The license could not be loaded.')
    fail = false
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByRole('button', { name: 'Activate License' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Try again' })).not.toBeInTheDocument()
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

  it.each(['something_new', 'toString', '__proto__'])('shows no state text for the unknown state %s', async (state) => {
    setupFetch(licensed('enterprise', { feature_catalog: licenseCatalog('enterprise', { audit_logs: state }) }))
    renderPage()
    await group('Enterprise')
    expect(row('Audit logs').textContent).toBe('Audit logs, included')
  })

  it.each([undefined, 'something_new'])('shows only the cross for a missing feature with state %s', async (state) => {
    setupFetch({ ...COMMUNITY, feature_catalog: licenseCatalog('community', { audit_logs: state }) })
    renderPage()
    await group('Enterprise')
    expect(row('Audit logs').textContent).toBe('Audit logs, not included')
    expect(row('SSO / OIDC').textContent).toBe('SSO / OIDCNot included')
  })

  it.each([
    [false, 'Your license has expired. Some features keep running until the restart.'],
    [true, 'Your trial has ended. Some features keep running until the restart.'],
  ])('does not say all is off while a feature still runs (trial %s)', async (trial, title) => {
    setupFetch({
      ...COMMUNITY, expired: true, expired_trial: trial,
      feature_catalog: licenseCatalog('community', { audit_logs: 'stops_on_restart' }),
    })
    renderPage()
    expect(await screen.findByText(title)).toBeInTheDocument()
    expect(screen.queryByText(/features are off/)).not.toBeInTheDocument()
    expect(screen.getByText(/Restart VoidLLM to finish switching off/)).toBeInTheDocument()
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
    setupFetch(licensed('enterprise', { trial: true, ...expiring(3 * 86_400_000 + 3_600_000) }))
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

describe('LicensePage notice before a paid license ends', () => {
  const HOUR = 60 * 60 * 1000
  const DAY = 24 * HOUR
  const NOTICE = /Your license expires .*\(.+\)\./

  const paid = (ms: number, extra: Record<string, unknown> = {}) => ({
    ...COMMUNITY,
    edition: 'enterprise',
    plan: 'pro',
    max_orgs: -1,
    max_teams: -1,
    features: ['cost_reports'],
    entitled_features: ['cost_reports'],
    days_left: Math.floor(ms / DAY),
    ...expiring(ms),
    ...extra,
  })

  /** What an Enterprise license adds: it includes the detection service. */
  const ENTERPRISE = {
    plan: 'enterprise',
    features: ['cost_reports', 'multi_instance'],
    entitled_features: ['cost_reports', 'multi_instance', 'pii_ner_service'],
  }

  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  async function show(license: unknown) {
    setupFetch(license)
    const view = renderPage()
    await screen.findByRole('heading', { name: 'Current Plan' })
    return view
  }

  /** Shows that the notice is found for a paid key near its end, so that its absence afterwards means something. */
  async function expectNoNoticeFor(license: unknown) {
    const control = await show(paid(3 * DAY))
    expect(await screen.findByText(NOTICE)).toBeInTheDocument()
    control.unmount()
    await show(license)
    // The banner clock ticks after the first paint.
    await act(() => new Promise<void>((resolve) => setTimeout(resolve, 20)))
    expect(screen.queryByText(NOTICE)).not.toBeInTheDocument()
  }

  it.each([
    ['pro', {}],
    ['enterprise', ENTERPRISE],
  ])('names the end date and what to do for %s', async (_, extra) => {
    const license = paid(3 * DAY + HOUR, extra)
    await show(license)
    expect(await screen.findByText(NOTICE)).toHaveTextContent(
      `Your license expires in 3 days (${formatDate(license.expires_at as string)}).`,
    )
    expect(screen.getByText(
      'If your license renews automatically, check that VoidLLM can reach license.voidllm.ai. Otherwise enter a new key on this page before the end.',
    )).toBeInTheDocument()
  })

  it('says to replace a separate key of the detection container with Enterprise', async () => {
    await show(paid(2 * DAY, { ...ENTERPRISE, pii_ner: { mode: 'sidecar', state: 'ready' } }))
    expect(await screen.findByText(/A key entered for the voidllm-ner container separately must be replaced there too/)).toBeInTheDocument()
  })

  it('does not mention the detection container when Pro runs a sidecar', async () => {
    await show(paid(2 * DAY, { pii_ner: { mode: 'sidecar', state: 'license_required' } }))
    expect(await screen.findByText(NOTICE)).toBeInTheDocument()
    expect(screen.queryByText(/voidllm-ner/)).not.toBeInTheDocument()
  })

  it('stays silent while a normal renewal can still be on its way', async () => {
    await expectNoNoticeFor(paid(4 * DAY + HOUR))
  })

  it('stays silent for a paid key far from its end', async () => {
    await expectNoNoticeFor(paid(200 * DAY))
  })

  it('leaves a trial to its own notice', async () => {
    await expectNoNoticeFor(paid(2 * DAY + HOUR, { plan: 'enterprise', trial: true }))
    expect(screen.getByText('Enterprise trial expires in 2 days')).toBeInTheDocument()
  })

  it('stays silent for community', async () => {
    await expectNoNoticeFor(COMMUNITY)
  })

  it('leaves an expired license to the expired notice', async () => {
    await expectNoNoticeFor({ ...COMMUNITY, expired: true, days_left: 0, ...expiring(-DAY) })
    expect(screen.getByText(/Your license has expired/)).toBeInTheDocument()
  })
})

describe('LicensePage notice on a page left open', () => {
  const DAY = 24 * 60 * 60 * 1000
  const NOTICE = /Your license expires/

  beforeEach(() => {
    vi.unstubAllGlobals()
    vi.useFakeTimers({ shouldAdvanceTime: true })
    localStorage.clear()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
    window.dispatchEvent(new Event('visibilitychange'))
  })

  /** A server whose key ends 4 days and 10 seconds from now until `renew` or `failing` changes that. */
  function server() {
    let end = performance.now() + 4 * DAY + 10_000
    const state = {
      calls: 0,
      failing: false,
      renew: () => { end += 30 * DAY },
    }
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      if (!url.endsWith('/api/v1/license')) {
        const body = url.endsWith('/api/v1/me') ? ME_ADMIN : {}
        return { ok: true, status: 200, statusText: 'OK', json: () => Promise.resolve(body) }
      }
      state.calls += 1
      if (state.failing) {
        const body = { error: { code: 'internal_error', message: 'unavailable' } }
        return { ok: false, status: 500, statusText: 'Internal Server Error', json: () => Promise.resolve(body) }
      }
      const left = end - performance.now()
      const body = {
        ...COMMUNITY,
        edition: 'enterprise',
        plan: 'pro',
        ...expiring(left),
        expires_in_seconds: Math.ceil(left / 1000),
      }
      return { ok: true, status: 200, statusText: 'OK', json: () => Promise.resolve(body) }
    }))
    return state
  }

  const advance = (ms: number) => act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })

  async function open() {
    const srv = server()
    renderPage()
    await screen.findByRole('heading', { name: 'Current Plan' })
    expect(screen.queryByText(NOTICE)).not.toBeInTheDocument()
    return srv
  }

  it('shows no notice when the key was renewed meanwhile', async () => {
    const srv = await open()
    srv.renew()
    await advance(15_000)
    expect(srv.calls).toBe(2)
    expect(screen.queryByText(NOTICE)).not.toBeInTheDocument()
    await advance(5 * 60_000)
    expect(srv.calls).toBe(2)
  })

  it('shows the notice after one more answer when nothing changed', async () => {
    const srv = await open()
    await advance(15_000)
    expect(await screen.findByText(NOTICE)).toBeInTheDocument()
    expect(srv.calls).toBe(2)
    await advance(5 * 60_000)
    expect(srv.calls).toBe(2)
  })

  it('asks once when that request fails and shows the notice after a later answer', async () => {
    const srv = await open()
    srv.failing = true
    await advance(15_000)
    await advance(6 * 60_000)
    expect(srv.calls).toBe(2)
    expect(screen.queryByText(NOTICE)).not.toBeInTheDocument()

    srv.failing = false
    await act(async () => {
      window.dispatchEvent(new Event('visibilitychange'))
    })
    expect(await screen.findByText(NOTICE)).toBeInTheDocument()
    expect(srv.calls).toBe(3)
  })
})
