import type React from 'react'
import type { LicenseFeature } from '../../../hooks/useLicense'
import { cn } from '../../../lib/utils'

export type FeaturePlan = 'community' | 'pro' | 'enterprise'

const PLANS: { plan: FeaturePlan; title: string; intro: string }[] = [
  { plan: 'community', title: 'Community', intro: 'Part of every installation.' },
  { plan: 'pro', title: 'Pro', intro: 'Everything in Community, plus:' },
  { plan: 'enterprise', title: 'Enterprise', intro: 'Everything in Pro, plus:' },
]

/** The states that have a text. A state the list does not know shows none. */
const STATE_LABELS = new Map<string, { label: string; className: string }>([
  ['active', { label: 'Active', className: 'text-success' }],
  ['not_configured', { label: 'Not configured', className: 'text-text-tertiary' }],
  ['restart_required', { label: 'Restart needed', className: 'text-warning' }],
  // Not included any more, but running until a restart.
  ['stops_on_restart', { label: 'Stops at the next restart', className: 'text-warning' }],
  ['not_included', { label: 'Not included', className: 'text-text-tertiary' }],
])

function Mark({ included }: { included: boolean }) {
  return (
    <svg
      className={cn('mt-0.5 h-3.5 w-3.5 shrink-0', included ? 'text-success' : 'text-text-tertiary')}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={2.5}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d={included ? 'M20 6 9 17l-5-5' : 'M18 6 6 18M6 6l12 12'} />
    </svg>
  )
}

function FeatureRow({ feature }: { feature: LicenseFeature }) {
  const included = feature.included === true
  const state = STATE_LABELS.get(feature.state ?? '')
  return (
    <li className="flex items-start gap-2 text-sm">
      <Mark included={included} />
      <span className={cn('min-w-0 flex-1', included ? 'text-text-secondary' : 'text-text-tertiary')}>
        {feature.name}
        {/* The visible text of not_included already says it. */}
        {(included || feature.state !== 'not_included') && (
          <span className="sr-only">{included ? ', included' : ', not included'}</span>
        )}
      </span>
      {state !== undefined && <span className={cn('shrink-0 text-xs', state.className)}>{state.label}</span>}
    </li>
  )
}

export interface FeatureGroupsProps {
  features: LicenseFeature[]
  /** Price and upgrade link of a plan that can still be bought. */
  offers: Partial<Record<FeaturePlan, { price: string; action: React.ReactNode }>>
}

/** The feature catalog of the server, one card per plan. */
export function FeatureGroups({ features, offers }: FeatureGroupsProps) {
  return (
    <div className="grid gap-4 lg:grid-cols-3">
      {PLANS.map(({ plan, title, intro }) => {
        const rows = features.filter((f) => f.plan === plan)
        const offer = offers[plan]
        const headingId = `features-${plan}`
        return (
          <section
            key={plan}
            aria-labelledby={headingId}
            className="flex flex-col rounded-xl border border-border bg-bg-secondary p-6"
          >
            <div className="mb-1 flex flex-wrap items-center justify-between gap-2">
              <h2 id={headingId} className="text-lg font-semibold text-text-primary">{title}</h2>
              {offer && <span className="text-sm font-semibold text-accent">{offer.price}</span>}
            </div>
            <p className="mb-4 text-xs text-text-tertiary">{intro}</p>
            {rows.length > 0 ? (
              <ul className="space-y-2">
                {rows.map((f) => <FeatureRow key={f.id} feature={f} />)}
              </ul>
            ) : (
              <p className="text-sm text-text-tertiary">The feature list is not available.</p>
            )}
            {offer && <div className="mt-auto pt-4">{offer.action}</div>}
          </section>
        )
      })}
    </div>
  )
}
