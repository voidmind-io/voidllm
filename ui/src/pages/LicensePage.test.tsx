import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { ToastProvider } from '../hooks/useToast'
import LicensePage from './LicensePage'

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

  it('lists multi-instance as enabled from entitled_features', async () => {
    setupFetch({ ...COMMUNITY, edition: 'enterprise', features: ['sso_oidc'], entitled_features: ['sso_oidc', 'multi_instance'] })
    renderPage()
    expect(await screen.findByText('Multi-instance (Redis)')).toBeInTheDocument()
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
    expect(screen.getByText('Restart VoidLLM to finish switching off SSO, audit logs, tracing and Redis.')).toBeInTheDocument()
  })

  it('shows the license-expired banner for a paid expiry', async () => {
    setupFetch({ ...COMMUNITY, trial: false, expired: true, expired_trial: false, restart_required: true })
    renderPage()
    expect(await screen.findByText('Your license has expired. Enterprise features are off.')).toBeInTheDocument()
    expect(screen.queryByText('Your trial has ended. Enterprise features are off.')).not.toBeInTheDocument()
    expect(screen.getByText('Restart VoidLLM to finish switching off SSO, audit logs, tracing and Redis.')).toBeInTheDocument()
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
    vi.useRealTimers()
    localStorage.clear()
  })

  it('flips to Expired and refetches when the expiry passes', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    let licenseCalls = 0
    const expiresAt = new Date(Date.now() + 50 * 1000).toISOString()
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      let body: unknown = {}
      if (url.endsWith('/api/v1/me')) body = ME_ADMIN
      else if (url.endsWith('/api/v1/license')) {
        licenseCalls += 1
        body = { ...COMMUNITY, edition: 'enterprise', plan: 'pro', expires_at: expiresAt, max_orgs: -1, max_teams: -1 }
      }
      return { ok: true, status: 200, statusText: 'OK', json: () => Promise.resolve(body) }
    }))
    renderPage()
    expect(await screen.findByText(/License expires in 1 minute/)).toBeInTheDocument()
    expect(screen.getAllByText('Active').length).toBeGreaterThan(0)
    const before = licenseCalls

    await act(async () => {
      await vi.advanceTimersByTimeAsync(55 * 1000)
    })

    expect(await screen.findByText(/License expired/)).toBeInTheDocument()
    expect(screen.queryByText('Active')).not.toBeInTheDocument()
    expect(screen.getAllByText('Expired').length).toBeGreaterThan(0)
    expect(licenseCalls).toBeGreaterThan(before)
    vi.useRealTimers()
  })
})

describe('LicensePage restart notice', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  it('names the features that wait for a restart', async () => {
    setupFetch({ ...COMMUNITY, restart_required_for: ['audit_logs', 'multi_instance'] })
    renderPage()
    expect(await screen.findByText('Restart VoidLLM to start: Audit logs, Multi-instance (Redis).')).toBeInTheDocument()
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

  it('names the pii_ner_service feature', async () => {
    setupFetch({ ...COMMUNITY, edition: 'enterprise', entitled_features: ['pii_ner_service'] })
    renderPage()
    expect(await screen.findByText('PII detection as own service')).toBeInTheDocument()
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
