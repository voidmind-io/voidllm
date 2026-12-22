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

export interface PrivacyManagerProps {
  scope: PIIScope
  id: string
  isOrgAdmin: boolean
}

/** Policy form and statistics, for org admins (org) and team admins (team). */
export function PrivacyManager({ scope, id, isOrgAdmin }: PrivacyManagerProps) {
  const { data, isError, refetch } = usePIIPolicy(scope, id)

  if (!data) {
    return isError ? (
      <LoadError message="Failed to load the privacy policy." onRetry={() => void refetch()} />
    ) : (
      <PrivacySkeleton />
    )
  }

  return (
    <div className="max-w-3xl space-y-6">
      {data.active ? (
        <>
          <PrivacyPolicyForm
            key={`${scope}:${id}`}
            scope={scope}
            id={id}
            data={data}
            isOrgAdmin={isOrgAdmin}
            reload={async () => {
              const result = await refetch()
              return result.isError ? undefined : result.data
            }}
          />
          <PIIStatsSection key={`stats:${scope}:${id}`} scope={scope} id={id} />
        </>
      ) : (
        <>
          <Upgrade />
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
