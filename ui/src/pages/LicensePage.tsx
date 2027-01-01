import { useId, useState } from 'react'
import type React from 'react'
import { Navigate } from 'react-router-dom'
import { PageHeader } from '../components/ui/PageHeader'
import { Banner } from '../components/ui/Banner'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Input } from '../components/ui/Input'
import { StatCard } from '../components/ui/StatCard'
import { Card, Section } from '../components/ui/Card'
import { FeatureGroups } from '../components/features/license/FeatureGroups'
import { useMe } from '../hooks/useMe'
import { END_NOTICE_MS, useLicense, useActivateLicense } from '../hooks/useLicense'
import type { LicenseFeature, LicenseInfo } from '../hooks/useLicense'
import { useLicenseClock } from '../hooks/useLicenseClock'
import { useUpdateCheck } from '../hooks/useUpdateCheck'
import { useToast } from '../hooks/useToast'
import { formatDate } from '../lib/utils'
import { formatTimeLeft, licensePlan, planLabel } from '../lib/licensePlan'
import type { LicensePlan } from '../lib/licensePlan'

function restartNotice(ids: string[], catalog: LicenseFeature[]): string {
  const names = ids.map(id => catalog.find(f => f.id === id)?.name ?? id).join(', ')
  return `Restart VoidLLM to start: ${names}.`
}

function catalogOf(license: LicenseInfo | undefined): LicenseFeature[] {
  return Array.isArray(license?.feature_catalog) ? license.feature_catalog : []
}

/** Whether the server reports the license as ended. The client clock has no say in it. */
function hasEnded(license: LicenseInfo): boolean {
  return license.expired === true || license.valid === false
}

// ---------------------------------------------------------------------------
// Icons
// ---------------------------------------------------------------------------

function IconAward() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="12" cy="8" r="6" />
      <path d="M8.5 13.5 7 22l5-3 5 3-1.5-8.5" />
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
  return status === 'expired' ? 'Expired' : 'Active'
}

function limitLabel(n: number | undefined): string {
  if (n === undefined) return '-'
  return n < 0 ? 'Unlimited' : String(n)
}

/**
 * The time left in words, or null when the server sent no duration. "Now" is
 * derived from that duration, so a wrong client clock does not change the text.
 */
function timeLeftText(license: LicenseInfo, remainingMs: number | null): string | null {
  if (license.expires_at == null || remainingMs === null) return null
  return formatTimeLeft(license.expires_at, new Date(Date.parse(license.expires_at) - remainingMs))
}

function expiryText(license: LicenseInfo, expiresAt: string, remainingMs: number | null): string {
  const date = formatDate(expiresAt)
  if (hasEnded(license)) return `License expired (${date})`
  const timeLeft = timeLeftText(license, remainingMs)
  if (timeLeft === null) return `License expiry: ${date}`
  if (timeLeft === 'expired') return `License expiry time reached (${date}). Checking with the server.`
  return `License ${timeLeft} (${date})`
}

// ---------------------------------------------------------------------------
// CurrentPlanPanel
// ---------------------------------------------------------------------------

interface CurrentPlanPanelProps {
  license: LicenseInfo
  remainingMs: number | null
  licenseKey: string
  onLicenseKeyChange: (v: string) => void
  onActivate: () => void
  activating: boolean
  activateError: string | null
}

function CurrentPlanPanel({
  license,
  remainingMs,
  licenseKey,
  onLicenseKeyChange,
  onActivate,
  activating,
  activateError,
}: CurrentPlanPanelProps) {
  const plan = licensePlan(license)
  const label = planLabel(plan, license.trial === true)
  const isCommunity = plan === 'community'
  const status = hasEnded(license) ? 'expired' : 'active'
  const reasonId = useId()
  const missingKey = !licenseKey.trim()

  return (
    <div className="grid gap-6 rounded-xl border border-border bg-bg-secondary p-6 lg:grid-cols-2">
      <div className="min-w-0">
        {/* Plan heading */}
        <div className="mb-1 flex flex-wrap items-center gap-3">
          <h2 className="text-lg font-semibold text-text-primary">Current Plan</h2>
          <Badge variant={planBadgeVariant(plan)}>{label}</Badge>
          <Badge variant={statusBadgeVariant(status)}>{statusLabel(status)}</Badge>
        </div>

        {/* Expiry */}
        {license.expires_at != null && (
          <p className="text-xs text-text-tertiary">{expiryText(license, license.expires_at, remainingMs)}</p>
        )}

        {/* Limits */}
        <div className="mt-4 flex gap-4">
          <div className="flex-1 rounded-md bg-bg-tertiary px-3 py-2">
            <div className="text-xs text-text-tertiary mb-0.5">Max Orgs</div>
            <div className="text-sm font-semibold text-text-primary">{limitLabel(license.max_orgs)}</div>
          </div>
          <div className="flex-1 rounded-md bg-bg-tertiary px-3 py-2">
            <div className="text-xs text-text-tertiary mb-0.5">Max Teams</div>
            <div className="text-sm font-semibold text-text-primary">{limitLabel(license.max_teams)}</div>
          </div>
        </div>

        {/* Customer ID (admin-visible) */}
        {!!license.customer_id && (
          <p className="mt-4 text-xs text-text-tertiary break-all">
            Customer ID: <span className="font-mono text-text-secondary">{license.customer_id}</span>
          </p>
        )}
      </div>

      {/* License key input */}
      <div className="min-w-0 border-t border-border pt-4 lg:border-l lg:border-t-0 lg:pl-6 lg:pt-0">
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
        <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1">
          <Button
            variant="primary"
            size="sm"
            disabled={missingKey}
            loading={activating}
            onClick={onActivate}
            aria-describedby={missingKey ? reasonId : undefined}
          >
            Activate License
          </Button>
          {missingKey && (
            <p id={reasonId} className="text-xs text-text-tertiary">
              Enter a license key to enable this button.
            </p>
          )}
        </div>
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
          ? 'bg-accent text-white hover:bg-accent/90' // white on brand fill: WCAG AA in both themes; allow-listed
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

function LicenseStatusBanners({ license, remainingMs }: { license: LicenseInfo; remainingMs: number | null }) {
  return (
    <>
      <LicenseLifecycleBanner license={license} remainingMs={remainingMs} />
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
      <Banner variant="warning" title="Restart required." description={restartNotice(pending, catalogOf(license))} />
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

function LicenseLifecycleBanner({ license, remainingMs }: { license: LicenseInfo; remainingMs: number | null }) {
  if (hasEnded(license)) {
    const stillRunning = catalogOf(license).some(f => f.state === 'stops_on_restart')
    const trial = license.expired_trial === true || license.trial === true
    const ended = trial ? 'Your trial has ended.' : 'Your license has expired.'
    const effect = stillRunning
      ? 'Some features keep running until the restart.'
      : `${trial ? 'Enterprise' : 'Paid'} features are off.`
    return (
      <div className="mb-6">
        <Banner
          variant="warning"
          title={`${ended} ${effect}`}
          description={
            stillRunning || license.restart_required === true
              ? 'Restart VoidLLM to finish switching off the features that started with the license.'
              : undefined
          }
        />
      </div>
    )
  }
  const timeLeft = timeLeftText(license, remainingMs)
  if (timeLeft === null || timeLeft === 'expired') return null
  if (license.trial === true) {
    return (
      <div className="mb-6 flex items-center gap-3">
        <div className="flex-1">
          <Banner
            variant="info"
            title={`${planLabel(licensePlan(license))} trial ${timeLeft}`}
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
  // Only a paid license gets here: community and dev have no expiry. The answer
  // itself has to be that close to the end: an older one may predate a renewal.
  const answeredSeconds = license.expires_in_seconds
  if (license.expires_at != null && answeredSeconds !== undefined && answeredSeconds * 1000 < END_NOTICE_MS) {
    const helper =
      license.entitled_features?.includes('pii_ner_service') === true &&
      license.pii_ner !== undefined &&
      license.pii_ner.mode !== 'managed'
    return (
      <div className="mb-6">
        <Banner
          variant="warning"
          title={`Your license ${timeLeft} (${formatDate(license.expires_at)}).`}
          description={[
            'If your license renews automatically, check that VoidLLM can reach license.voidllm.ai. Otherwise enter a new key on this page before the end.',
            helper ? 'A key entered for the voidllm-ner container separately must be replaced there too.' : '',
          ].join(' ').trim()}
        />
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
    <div className="rounded-xl border border-accent/30 bg-bg-secondary p-6">
      <h2 className="text-lg font-semibold text-text-primary mb-1">Try Enterprise free for 30 days</h2>
      <p className="text-sm text-text-secondary mb-4">
        Includes the Pro and Enterprise features listed below.
      </p>
      <p className="text-sm text-text-secondary mb-4">
        Request your trial key on voidllm.ai. Confirm the email, copy the key and paste it into the license field above.
      </p>
      <LinkButton href={href} variant="primary">Request trial on voidllm.ai</LinkButton>
    </div>
  )
}

// ---------------------------------------------------------------------------
// Support
// ---------------------------------------------------------------------------

function SupportCard() {
  return (
    <Section title="Support">
      <dl className="grid gap-4 text-sm sm:grid-cols-2">
        <div>
          <dt className="font-medium text-text-primary">Pro</dt>
          <dd className="text-text-secondary">Priority email support, 48h response</dd>
        </div>
        <div>
          <dt className="font-medium text-text-primary">Enterprise</dt>
          <dd className="text-text-secondary">Dedicated Slack support, 24h response</dd>
        </div>
      </dl>
    </Section>
  )
}

// ---------------------------------------------------------------------------
// LoadingSkeleton
// ---------------------------------------------------------------------------

function LoadingSkeleton() {
  return (
    <div className="rounded-xl border border-border bg-bg-secondary p-6 space-y-4 animate-pulse">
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
  const { data: license, isLoading, isError, isFetching, refetch } = useLicense({ watchLive: true })
  const { data: updateInfo } = useUpdateCheck()
  const [licenseKey, setLicenseKey] = useState('')
  const [activateError, setActivateError] = useState<string | null>(null)
  const activateLicense = useActivateLicense()
  const { toast } = useToast()
  const remainingMs = useLicenseClock(license)

  if (me && !me.is_system_admin) {
    return <Navigate to="/" replace />
  }

  const plan = license != null ? licensePlan(license) : 'community'
  const status = license != null && hasEnded(license) ? 'expired' : 'active'
  const isCommunity = plan === 'community'
  const upgradable = isCommunity || plan === 'pro'

  function handleActivate() {
    setActivateError(null)
    activateLicense.mutate(licenseKey.trim(), {
      onSuccess: (result) => {
        setLicenseKey('')
        const pending = result.restart_required_for ?? []
        toast({
          variant: 'success',
          message: pending.length > 0 ? `License activated. ${restartNotice(pending, catalogOf(license))}` : 'License activated.',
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

      {license != null && <LicenseStatusBanners license={license} remainingMs={remainingMs} />}

      {/* Stat row */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-4 mb-6">
        {license != null && (
          <>
          <StatCard
            label="Plan"
            value={planLabel(plan, license.trial === true)}
            icon={<IconAward />}
            iconColor="purple"
          />
          <StatCard
            label="Status"
            value={statusLabel(status)}
            icon={<IconCheckCircle />}
            iconColor={status === 'active' ? 'green' : 'red'}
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

      {license == null && isError && !isLoading ? (
        <Card className="border-error/40">
          <p role="alert" className="text-sm text-error">The license could not be loaded.</p>
          <Button variant="secondary" size="sm" loading={isFetching} onClick={() => void refetch()}>
            Try again
          </Button>
        </Card>
      ) : license == null ? (
        <LoadingSkeleton />
      ) : (
        <div className="space-y-6">
          <CurrentPlanPanel
            license={license}
            remainingMs={remainingMs}
            licenseKey={licenseKey}
            onLicenseKeyChange={setLicenseKey}
            onActivate={handleActivate}
            activating={activateLicense.isPending}
            activateError={activateError}
          />

          {isCommunity && license.trial_used !== true && license.expired_trial !== true && <TrialCard instanceId={license.instance_id} />}

          <FeatureGroups
            features={catalogOf(license)}
            offers={{
              pro: isCommunity
                ? { price: '99 EUR/month', action: <LinkButton href={PRICING_URL} variant="primary">Upgrade to Pro</LinkButton> }
                : undefined,
              enterprise: upgradable
                ? { price: '399 EUR/month', action: <LinkButton href={PRICING_URL} variant="secondary">Upgrade to Enterprise</LinkButton> }
                : undefined,
            }}
          />

          <SupportCard />

          {upgradable && (
            <Card className="flex flex-wrap items-center justify-between gap-4 space-y-0">
              <div>
                <h2 className="text-lg font-semibold text-text-primary">Enterprise Plus</h2>
                <p className="text-sm text-text-secondary">from about 1,000 EUR/month, billed annually</p>
              </div>
              <LinkButton href={CONTACT_URL} variant="secondary">Contact us</LinkButton>
            </Card>
          )}
        </div>
      )}
    </>
  )
}
