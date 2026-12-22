import { useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { cn } from '../../../lib/utils'
import { useEffectivePIIPolicy, usePIIPolicy } from '../../../hooks/usePIIPolicy'
import type { PIIScope } from '../../../hooks/usePIIPolicy'
import { UpgradePrompt } from '../../ui/UpgradePrompt'
import { Banner } from '../../ui/Banner'
import { EffectivePolicy } from './EffectivePolicy'
import { LoadError } from './LoadError'
import { PIIStatsSection } from './PIIStatsSection'
import { PrivacyPolicyForm } from './PrivacyPolicyForm'

function Upgrade() {
  return (
    <UpgradePrompt
      title="Privacy"
      description="Per-organization and per-team PII policies and statistics require a Pro or Enterprise license."
    />
  )
}

export function PrivacySkeleton() {
  return (
    <div aria-label="Loading privacy settings" className="space-y-6">
      <div className="h-24 animate-pulse rounded-xl bg-bg-tertiary" />
      <div className="h-64 animate-pulse rounded-xl bg-bg-tertiary" />
    </div>
  )
}

type View = 'settings' | 'statistics'

/**
 * Sub-view links. The view lives in the query string: the shell remounts a page
 * when its path changes, which would drop unsaved edits.
 */
function ViewSwitcher({ view }: { view: View }) {
  const tabs: { value: View; label: string; search: string }[] = [
    { value: 'settings', label: 'Settings', search: '' },
    { value: 'statistics', label: 'Statistics', search: '?view=statistics' },
  ]
  return (
    <nav aria-label="Privacy views" className="flex items-center gap-1 border-b border-border">
      {tabs.map((tab) => (
        <Link
          key={tab.value}
          to={{ search: tab.search }}
          aria-current={view === tab.value ? 'page' : undefined}
          className={cn(
            '-mb-px px-4 py-2.5 text-sm font-medium transition-colors',
            view === tab.value
              ? 'border-b-2 border-accent text-accent'
              : 'text-text-secondary hover:text-text-primary',
          )}
        >
          {tab.label}
        </Link>
      ))}
    </nav>
  )
}

export interface PrivacyManagerProps {
  scope: PIIScope
  id: string
  isOrgAdmin: boolean
}

/** Policy form and statistics, for org admins (org) and team admins (team). */
export function PrivacyManager({ scope, id, isOrgAdmin }: PrivacyManagerProps) {
  const { data, isError, refetch } = usePIIPolicy(scope, id)
  const [searchParams] = useSearchParams()
  const view: View = searchParams.get('view') === 'statistics' ? 'statistics' : 'settings'
  // Once shown, the form stays mounted so that a license lapse does not drop edits.
  const [formShown, setFormShown] = useState(false)
  if (data?.active && !formShown) setFormShown(true)

  if (!data) {
    return isError ? (
      <LoadError message="Failed to load the privacy policy." onRetry={() => void refetch()} />
    ) : (
      <PrivacySkeleton />
    )
  }

  return (
    <div className="max-w-3xl space-y-6">
      <ViewSwitcher view={view} />
      {(data.active || formShown) && (
        <div hidden={!data.active || view !== 'settings'}>
          <PrivacyPolicyForm
            key={`${scope}:${id}`}
            scope={scope}
            id={id}
            data={data}
            hidden={!data.active || view !== 'settings'}
            isOrgAdmin={isOrgAdmin}
            reload={async () => {
              const result = await refetch()
              return result.isError ? undefined : result.data
            }}
          />
        </div>
      )}
      {data.active && view === 'statistics' && (
        <PIIStatsSection
          key={`${scope}:${id}`}
          scope={scope}
          id={id}
          onUnavailable={() => void refetch()}
        />
      )}
      {!data.active && (
        <>
          <Upgrade />
          {view === 'settings' && (
            <>
              {data.configured && (
                <Banner
                  variant="warning"
                  title="A stored policy is not applied"
                  description="This policy is kept but ignored without a license. The global configuration applies."
                />
              )}
              <EffectivePolicy view={data.effective} modelDetection={data.model_detection} />
            </>
          )}
        </>
      )}
    </div>
  )
}

/** Read-only effective policy, for members who may not manage it. */
export function PrivacyReadOnly({ scope, id }: { scope: PIIScope; id: string }) {
  const { data, isError, refetch } = useEffectivePIIPolicy(scope, id)

  if (!data) {
    return isError ? (
      <LoadError message="Failed to load the privacy settings." onRetry={() => void refetch()} />
    ) : (
      <PrivacySkeleton />
    )
  }

  return (
    <div className="max-w-3xl space-y-6">
      {!data.active && <Upgrade />}
      <EffectivePolicy view={data.effective} modelDetection={data.model_detection} />
    </div>
  )
}
