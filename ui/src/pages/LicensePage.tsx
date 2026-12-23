import { useState } from 'react'
import type React from 'react'
import { Navigate } from 'react-router-dom'
import { PageHeader } from '../components/ui/PageHeader'
import { Banner } from '../components/ui/Banner'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Input } from '../components/ui/Input'
import { StatCard } from '../components/ui/StatCard'
import { useMe } from '../hooks/useMe'
import { useLicense, useActivateLicense } from '../hooks/useLicense'
import type { LicenseInfo } from '../hooks/useLicense'
import { useLicenseClock } from '../hooks/useLicenseClock'
import { useUpdateCheck } from '../hooks/useUpdateCheck'
import { useToast } from '../hooks/useToast'
import { formatDate } from '../lib/utils'
import { formatTimeLeft, licensePlan, planLabel } from '../lib/licensePlan'
import type { LicensePlan } from '../lib/licensePlan'

// Human-readable labels for feature flag keys returned by the API.
const FEATURE_LABELS: Record<string, string> = {
  multi_org:        'Multi-org management',
  cost_reports:     'Cost reports + budget alerts',
  audit_logs:       'Audit logs',
  sso_oidc:         'SSO / OIDC integration',
  custom_roles:     'Custom roles',
  otel_tracing:     'OpenTelemetry tracing',
  fallback_chains:  'Model fallback chains',
  multi_instance:   'Multi-instance (Redis)',
  pii_ner_service:  'PII detection as own service',
}

function restartNotice(features: string[]): string {
  const names = features.map(f => FEATURE_LABELS[f] ?? f).join(', ')
  return `Restart VoidLLM to start: ${names}.`
}

const proFeatures = [
  'Multi-org management',
  'Cost reports + budget alerts',
  'Usage export (CSV/JSON)',
  'Cross-org analytics',
  'Unlimited data retention',
  'Priority email support (48h)',
]

const enterpriseFeatures = [
  'SSO / OIDC integration',
  'Audit logs',
  'Custom roles',
  'OpenTelemetry tracing',
  'Model fallback chains',
  'Distributed rate limiting (Redis)',
  'PII detection as own service',
  'Unlimited data retention',
  'Dedicated Slack support (24h)',
]

// Community plan always-on capabilities shown regardless of feature flags.
const communityCapabilities = [
  'Unlimited users',
  'Full proxy with all providers',
  'Usage tracking + analytics',
  'Model access control',
  'RBAC (4 built-in roles)',
  'Invite system',
  'Playground',
  'API documentation',
]

// ---------------------------------------------------------------------------
// Icons
// ---------------------------------------------------------------------------

function IconTag() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M20.59 13.41l-7.17 7.17a2 2 0 0 1-2.83 0L2 12V2h10l8.59 8.59a2 2 0 0 1 0 2.82z" />
      <line x1="7" y1="7" x2="7.01" y2="7" />
    </svg>
  )
}

function IconPackage() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z" />
      <polyline points="3.27 6.96 12 12.01 20.73 6.96" />
      <line x1="12" y1="22.08" x2="12" y2="12" />
    </svg>
  )
}

function IconCheckCircle() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M22 11.08V12a10 10 0 1 1-5.93-9.14" />
      <polyline points="22 4 12 14.01 9 11.01" />
    </svg>
  )
}

function IconCalendar() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <rect x="3" y="4" width="18" height="18" rx="2" ry="2" />
      <line x1="16" y1="2" x2="16" y2="6" />
      <line x1="8" y1="2" x2="8" y2="6" />
      <line x1="3" y1="10" x2="21" y2="10" />
    </svg>
  )
}

function IconCheck() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <polyline points="20 6 9 17 4 12" />
    </svg>
  )
}

function IconX() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <line x1="18" y1="6" x2="6" y2="18" />
      <line x1="6" y1="6" x2="18" y2="18" />
    </svg>
  )
}

// ---------------------------------------------------------------------------
// Helper functions
// ---------------------------------------------------------------------------

function planBadgeVariant(plan: LicensePlan): 'muted' | 'default' | 'success' {
  if (plan === 'enterprise' || plan === 'dev') return 'success'
  if (plan === 'pro') return 'default'
  return 'muted'
}

function statusBadgeVariant(status: string): 'success' | 'error' | 'muted' {
  if (status === 'active') return 'success'
  if (status === 'expired') return 'error'
  return 'muted'
}

function statusLabel(status: string): string {
  if (status === 'active') return 'Active'
  if (status === 'expired') return 'Expired'
  return 'Community'
}

function limitLabel(n: number): string {
  return n < 0 ? 'Unlimited' : String(n)
}

function FeatureRow({ label, enabled }: { label: string; enabled: boolean }) {
  return (
    <div className={['flex items-center gap-2 text-sm', enabled ? 'text-text-secondary' : 'text-text-tertiary'].join(' ')}>
      <span className={enabled ? 'text-success' : 'text-text-tertiary'} aria-hidden="true">
        {enabled ? <IconCheck /> : <IconX />}
      </span>
      {label}
    </div>
  )
}

// ---------------------------------------------------------------------------
// CurrentPlanPanel
// ---------------------------------------------------------------------------

interface CurrentPlanPanelProps {
  license: LicenseInfo
  now: Date
  licenseKey: string
  onLicenseKeyChange: (v: string) => void
  onActivate: () => void
  activating: boolean
  activateError: string | null
}

function CurrentPlanPanel({
  license,
  now,
  licenseKey,
  onLicenseKeyChange,
  onActivate,
  activating,
  activateError,
}: CurrentPlanPanelProps) {
  const plan = licensePlan(license)
  const label = planLabel(plan, license.trial === true)
  const isCommunity = plan === 'community'
  const timeLeft = license.expires_at != null ? formatTimeLeft(license.expires_at, now) : null
  const active = license.valid && timeLeft !== 'expired'

  return (
    <div className="rounded-lg border border-border bg-bg-secondary p-6">
      {/* Plan heading */}
      <div className="flex items-center gap-3 mb-1">
        <h2 className="text-lg font-semibold text-text-primary">Current Plan</h2>
        <Badge variant={planBadgeVariant(plan)}>{label}</Badge>
        <Badge variant={statusBadgeVariant(active ? 'active' : 'expired')}>{statusLabel(active ? 'active' : 'expired')}</Badge>
      </div>

      {/* Expiry */}
      {license.expires_at != null && (
        <p className="text-xs text-text-tertiary mb-4">
          License {timeLeft} ({formatDate(license.expires_at)})
        </p>
      )}

      {/* Limits */}
      <div className="flex gap-4 mb-6 mt-4">
        <div className="flex-1 rounded-md bg-bg-tertiary px-3 py-2">
          <div className="text-xs text-text-tertiary mb-0.5">Max Orgs</div>
          <div className="text-sm font-semibold text-text-primary">{limitLabel(license.max_orgs)}</div>
        </div>
        <div className="flex-1 rounded-md bg-bg-tertiary px-3 py-2">
          <div className="text-xs text-text-tertiary mb-0.5">Max Teams</div>
          <div className="text-sm font-semibold text-text-primary">{limitLabel(license.max_teams)}</div>
        </div>
      </div>

      {/* Community capabilities (always enabled) */}
      <div className="space-y-2 mb-4">
        {communityCapabilities.map(f => (
          <div key={f} className="flex items-center gap-2 text-sm text-text-secondary">
            <span className="text-success" aria-hidden="true"><IconCheck /></span>
            {f}
          </div>
        ))}
      </div>

      {/* Licensed feature flags */}
      {Object.keys(FEATURE_LABELS).length > 0 && (
        <div className="space-y-2 mb-6 border-t border-border pt-4">
          {Object.entries(FEATURE_LABELS).map(([key, label]) => (
            <FeatureRow
              key={key}
              label={label}
              enabled={(license.entitled_features ?? license.features).includes(key)}
            />
          ))}
        </div>
      )}

      {/* Customer ID (admin-visible) */}
      {license.customer_id != null && (
        <p className="text-xs text-text-tertiary mb-4">
          Customer ID: <span className="font-mono text-text-secondary">{license.customer_id}</span>
        </p>
      )}

      {/* License key input */}
      <div className="border-t border-border pt-4">
        {!isCommunity && (
          <p className="text-xs text-text-tertiary mb-3">
            Active license: <span className="font-mono text-success">{label}</span>
          </p>
        )}
        <Input
          label={isCommunity ? 'License Key' : 'Replace License Key'}
          type="password"
          value={licenseKey}
          onChange={(e) => onLicenseKeyChange(e.target.value)}
          placeholder="eyJhbGciOiJFZERTQSJ9..."
          description={isCommunity
            ? 'Paste your license key to activate Pro or Enterprise features.'
            : 'Paste a new license key to change your plan.'}
          disabled={activating}
          error={activateError ?? undefined}
          autoComplete="off"
        />
        <Button
          variant="primary"
          size="sm"
          className="mt-2"
          disabled={!licenseKey.trim()}
          loading={activating}
          onClick={onActivate}
        >
          Activate License
        </Button>
      </div>
    </div>
  )
}

const PRICING_URL = 'https://voidllm.ai/#pricing'
const CONTACT_URL = 'mailto:hello@voidmind.io'

interface LinkButtonProps {
  href: string
  variant: 'primary' | 'secondary'
  children: React.ReactNode
}

function LinkButton({ href, variant, children }: LinkButtonProps) {
  const external = href.startsWith('http')
  return (
    <a
      href={href}
      {...(external ? { target: '_blank', rel: 'noopener noreferrer' } : {})}
      className={[
        'inline-flex items-center justify-center rounded-md px-4 py-2 text-sm font-medium transition-colors',
        'focus:outline-none focus:ring-2 focus:ring-accent/40',
        variant === 'primary'
          ? 'bg-accent text-white hover:bg-accent/90'
          : 'border border-border bg-bg-tertiary text-text-primary hover:border-accent/50',
      ].join(' ')}
    >
      {children}
    </a>
  )
}

// ---------------------------------------------------------------------------
// LicenseStatusBanners
// ---------------------------------------------------------------------------

function LicenseStatusBanners({ license, now }: { license: LicenseInfo; now: Date }) {
  return (
    <>
      <LicenseLifecycleBanner license={license} now={now} />
      <RestartBanner license={license} />
      <RedisBanner license={license} />
      <PIINERBanner license={license} />
    </>
  )
}

function RestartBanner({ license }: { license: LicenseInfo }) {
  const pending = license.restart_required_for ?? []
  if (pending.length === 0) return null
  return (
    <div className="mb-6">
      <Banner variant="warning" title="Restart required." description={restartNotice(pending)} />
    </div>
  )
}

function RedisBanner({ license }: { license: LicenseInfo }) {
  const status = license.redis_status
  if (license.redis_configured !== true) return null
  if (status === 'active') {
    if (license.redis_restart_required !== true) return null
    return (
      <div className="mb-6">
        <Banner
          variant="warning"
          title="Restart required: Redis is no longer licensed."
          description="The license no longer includes multi-instance support. Redis stays in use until VoidLLM is restarted, then it runs single-instance."
        />
      </div>
    )
  }
  let title = 'Redis is configured but inactive. Running single-instance.'
  let description =
    'Multi-instance operation with Redis requires an Enterprise license. Rate limits, budgets and caches are per instance until then.'
  if (status === 'unlicensed' && license.redis_restart_required === true) {
    description = 'Your license now includes multi-instance support. Restart VoidLLM to start using Redis.'
  } else if (status === 'unreachable') {
    title = 'Redis did not answer at startup.'
    description =
      'Rate limits and cache invalidation run per instance until VoidLLM is restarted with Redis reachable. Check the Redis URL and network.'
  } else if (status === 'config_error') {
    title = 'The Redis configuration is invalid.'
    description = 'Redis is not used. Check redis.url in the server configuration and restart VoidLLM.'
  }
  return (
    <div className="mb-6">
      <Banner variant="warning" title={title} description={description} />
    </div>
  )
}

const PII_NER_NOTICES: Record<string, { title: string; description: string }> = {
  license_required: {
    title: 'PII detection in its own container needs an Enterprise license.',
    description: 'Until one is entered, requests that need PII protection are refused, never forwarded unprotected.',
  },
  helper_license_required: {
    title: 'The detection container has no valid license of its own.',
    description:
      'This installation is licensed. The container gets the key through its own configuration (VOIDLLM_LICENSE or a license file), not through this page. Until then, requests that need PII protection are refused, never forwarded unprotected.',
  },
  unavailable: {
    title: 'The detection container is not reachable or not ready.',
    description: 'Requests that need PII protection are refused. See the VoidLLM log and /readyz for the reason.',
  },
}

function PIINERBanner({ license }: { license: LicenseInfo }) {
  const ner = license.pii_ner
  if (ner === undefined || ner.mode === 'managed') return null
  const notice = PII_NER_NOTICES[ner.state]
  if (notice === undefined) return null
  return (
    <div className="mb-6">
      <Banner variant="warning" title={notice.title} description={notice.description} />
    </div>
  )
}

function LicenseLifecycleBanner({ license, now }: { license: LicenseInfo; now: Date }) {
  if (license.expired === true) {
    return (
      <div className="mb-6">
        <Banner
          variant="warning"
          title={
            license.expired_trial === true
              ? 'Your trial has ended. Enterprise features are off.'
              : 'Your license has expired. Enterprise features are off.'
          }
          description={
            license.restart_required === true
              ? 'Restart VoidLLM to finish switching off SSO, audit logs, tracing and Redis.'
              : undefined
          }
        />
      </div>
    )
  }
  if (license.trial === true && license.valid && license.expires_at != null && formatTimeLeft(license.expires_at, now) !== 'expired') {
    return (
      <div className="mb-6 flex items-center gap-3">
        <div className="flex-1">
          <Banner
            variant="info"
            title={`${planLabel(licensePlan(license))} trial ${formatTimeLeft(license.expires_at, now)}`}
          />
        </div>
        <a
          href={PRICING_URL}
          target="_blank"
          rel="noopener noreferrer"
          className="text-sm text-accent hover:underline shrink-0"
        >
          View pricing
        </a>
      </div>
    )
  }
  return null
}

// ---------------------------------------------------------------------------
// TrialCard
// ---------------------------------------------------------------------------

const TRIAL_URL = 'https://voidllm.ai/trial'

function TrialCard({ instanceId }: { instanceId?: string }) {
  const href = instanceId ? `${TRIAL_URL}?instance_id=${encodeURIComponent(instanceId)}` : TRIAL_URL

  return (
    <div className="rounded-lg border border-accent/30 bg-bg-secondary p-6">
      <h3 className="text-lg font-semibold text-text-primary mb-1">Try Enterprise free for 30 days</h3>
      <p className="text-sm text-text-secondary mb-4">
        Unlocks SSO / OIDC, audit logs, custom roles, OpenTelemetry tracing and model fallback chains.
      </p>
      <p className="text-sm text-text-secondary mb-4">
        Request your trial key on voidllm.ai. Confirm the email, copy the key and paste it into the license field below.
      </p>
      <LinkButton href={href} variant="primary">Request trial on voidllm.ai</LinkButton>
    </div>
  )
}

// ---------------------------------------------------------------------------
// LoadingSkeleton
// ---------------------------------------------------------------------------

function LoadingSkeleton() {
  return (
    <div className="rounded-lg border border-border bg-bg-secondary p-6 space-y-4 animate-pulse">
      <div className="flex items-center gap-3">
        <div className="h-5 w-28 rounded bg-bg-tertiary" />
        <div className="h-5 w-20 rounded bg-bg-tertiary" />
      </div>
      <div className="flex gap-4">
        <div className="flex-1 h-12 rounded bg-bg-tertiary" />
        <div className="flex-1 h-12 rounded bg-bg-tertiary" />
      </div>
      {[...Array(6)].map((_, i) => (
        <div key={i} className="h-4 rounded bg-bg-tertiary" style={{ width: `${70 + (i % 3) * 10}%` }} />
      ))}
    </div>
  )
}

// ---------------------------------------------------------------------------
// LicensePage
// ---------------------------------------------------------------------------

export default function LicensePage() {
  const { data: me } = useMe()
  const { data: license, isLoading } = useLicense({ pollPiiNer: true })
  const { data: updateInfo } = useUpdateCheck()
  const [licenseKey, setLicenseKey] = useState('')
  const [activateError, setActivateError] = useState<string | null>(null)
  const activateLicense = useActivateLicense()
  const { toast } = useToast()
  const now = useLicenseClock(license?.expires_at)

  if (me && !me.is_system_admin) {
    return <Navigate to="/" replace />
  }

  const plan = license != null ? licensePlan(license) : 'community'
  const active = license != null && license.valid && !(license.expires_at != null && formatTimeLeft(license.expires_at, now) === 'expired')
  const isCommunity = plan === 'community'
  const isPro = plan === 'pro'

  function handleActivate() {
    setActivateError(null)
    activateLicense.mutate(licenseKey.trim(), {
      onSuccess: (result) => {
        setLicenseKey('')
        const pending = result.restart_required_for ?? []
        toast({
          variant: 'success',
          message: pending.length > 0 ? `License activated. ${restartNotice(pending)}` : 'License activated.',
        })
      },
      onError: (err) => {
        const msg = err instanceof Error ? err.message : 'Failed to activate license'
        setActivateError(msg)
        toast({ variant: 'error', message: msg })
      },
    })
  }

  return (
    <>
      <PageHeader
        title="License"
        description="Manage your VoidLLM license"
      />

      {license != null && <LicenseStatusBanners license={license} now={now} />}

      {/* Stat row */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-4 mb-6">
        {license != null && (
          <>
          <StatCard
            label="Plan"
            value={planLabel(plan, license.trial === true)}
            icon={<IconTag />}
            iconColor="purple"
          />
          <StatCard
            label="Status"
            value={statusLabel(active ? 'active' : 'expired')}
            icon={<IconCheckCircle />}
            iconColor={active ? 'green' : 'red'}
          />
          <StatCard
            label="Expires"
            value={license.expires_at != null ? formatDate(license.expires_at) : 'Never'}
            icon={<IconCalendar />}
            iconColor="blue"
          />
          </>
        )}
          <StatCard
            label="Version"
            value={updateInfo?.current_version ?? '-'}
            icon={<IconPackage />}
            iconColor="yellow"
          />
      </div>

      <div className="flex gap-6 items-start max-lg:flex-col max-lg:items-stretch">
        {/* Left panel — Current Plan (40%) */}
        <div className="w-full lg:w-[40%] shrink-0">
          {isLoading || license == null ? (
            <LoadingSkeleton />
          ) : (
            <CurrentPlanPanel
              license={license}
              now={now}
              licenseKey={licenseKey}
              onLicenseKeyChange={setLicenseKey}
              onActivate={handleActivate}
              activating={activateLicense.isPending}
              activateError={activateError}
            />
          )}
        </div>

        {/* Right panel — Upgrade CTAs (60%) — shown only for non-enterprise plans */}
        {!isLoading && license != null && !(!isCommunity && !isPro) && (
          <div className="flex-1 space-y-4">
            {isCommunity && <TrialCard instanceId={license.instance_id} />}

            {/* Pro card — shown for community users */}
            {isCommunity && (
              <div className="rounded-lg border border-accent/30 bg-bg-secondary p-6">
                <div className="flex items-center justify-between mb-2">
                  <h3 className="text-lg font-semibold text-text-primary">Pro</h3>
                  <span className="text-sm text-accent font-semibold">99 EUR/month</span>
                </div>
                <p className="text-xs text-text-tertiary mb-4">Everything in Community, plus:</p>

                <div className="space-y-2 mb-4">
                  {proFeatures.map(f => (
                    <div key={f} className="flex items-center gap-2 text-sm text-text-secondary">
                      <span className="text-success" aria-hidden="true"><IconCheck /></span>
                      {f}
                    </div>
                  ))}
                </div>

                <LinkButton href={PRICING_URL} variant="primary">Upgrade to Pro</LinkButton>
              </div>
            )}

            {/* Enterprise card — shown for community and pro users */}
            <div className="rounded-lg border border-border bg-bg-secondary p-6">
              <div className="flex items-center justify-between mb-2">
                <h3 className="text-lg font-semibold text-text-primary">Enterprise</h3>
                <span className="text-sm text-text-secondary font-semibold">399 EUR/month</span>
              </div>
              <p className="text-xs text-text-tertiary mb-4">
                {isCommunity
                  ? 'Everything in Pro, plus:'
                  : 'Everything in your current plan, plus:'}
              </p>

              <div className="space-y-2 mb-4">
                {enterpriseFeatures.map(f => (
                  <div key={f} className="flex items-center gap-2 text-sm text-text-secondary">
                    <span className="text-success" aria-hidden="true"><IconCheck /></span>
                    {f}
                  </div>
                ))}
              </div>

              <LinkButton href={PRICING_URL} variant="secondary">Upgrade to Enterprise</LinkButton>
            </div>

            {/* Enterprise Plus card */}
            <div className="rounded-lg border border-border bg-bg-secondary p-6">
              <div className="flex items-center justify-between mb-2">
                <h3 className="text-lg font-semibold text-text-primary">Enterprise Plus</h3>
              </div>
              <p className="text-sm text-text-secondary mb-4">
                from about 1,000 EUR/month, billed annually
              </p>
              <LinkButton href={CONTACT_URL} variant="secondary">Contact us</LinkButton>
            </div>
          </div>
        )}
      </div>
    </>
  )
}
