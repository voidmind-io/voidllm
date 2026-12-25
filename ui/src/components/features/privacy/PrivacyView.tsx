import { useCallback, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { cn } from '../../../lib/utils'
import { useEffectivePIIPolicy, usePIIGovernance, usePIIPolicy } from '../../../hooks/usePIIPolicy'
import type { PIIScope } from '../../../hooks/usePIIPolicy'
import { Banner } from '../../ui/Banner'
import { Button } from '../../ui/Button'
import { EffectivePolicy } from './EffectivePolicy'
import { LoadError } from './LoadError'
import { PIIStatsSection } from './PIIStatsSection'
import { PrivacyPolicyForm } from './PrivacyPolicyForm'
import { RemovePolicy } from './RemovePolicy'
import { StoredPolicy } from './StoredPolicy'
import { UnreadableNotice } from './UnreadableNotice'
import type { UnreadableSource } from './UnreadableNotice'
import { Upgrade } from './Upgrade'

export function PrivacySkeleton() {
  return (
    <div aria-label="Loading privacy settings" className="space-y-6">
      <div className="h-24 animate-pulse rounded-xl bg-bg-tertiary" />
      <div className="h-64 animate-pulse rounded-xl bg-bg-tertiary" />
    </div>
  )
}

function NotInForceNotice({ onDismiss }: { onDismiss?: () => void }) {
  return (
    <Banner
      variant="warning"
      title="Change saved, but not in force yet"
      description="This instance could not load the change, so the previous settings may still apply. It is picked up with the next periodic reload."
      onDismiss={onDismiss}
    />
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

/** What an org admin or team admin can do about an unreadable policy. */
function unreadableRemedy(source: UnreadableSource, isOrgAdmin: boolean, licensed: boolean) {
  if (source === 'unknown') return undefined
  if (source === 'parent') {
    return `${isOrgAdmin ? 'Replace or remove it' : 'Ask an organization admin to replace or remove it'} in the Privacy tab of the organization.`
  }
  if (!isOrgAdmin) return 'Ask an organization admin to replace or remove it.'
  return licensed
    ? 'Replace it with a new policy, or remove it.'
    : 'Remove it to lift this. Writing a new policy needs a Pro license.'
}

/** Policy form and statistics, for org admins (org) and team admins (team). */
export function PrivacyManager({ scope, id, isOrgAdmin }: PrivacyManagerProps) {
  const { data, isError, refetch } = usePIIPolicy(scope, id)
  const license = usePIIGovernance()
  const { licensed } = license
  const unreadable = data?.unreadable === true
  // A team response does not say whether the team or the organization policy is unreadable.
  const org = useEffectivePIIPolicy('org', scope === 'team' && unreadable ? data.org_id : '')
  const [searchParams] = useSearchParams()
  const view: View = searchParams.get('view') === 'statistics' ? 'statistics' : 'settings'
  // Once shown, the form stays mounted so that a license lapse does not drop edits.
  const [formShown, setFormShown] = useState(false)
  // Raised to start the form over after its policy was removed from outside it.
  const [generation, setGeneration] = useState(0)
  const [replacing, setReplacing] = useState(false)
  const [editsHeld, setEditsHeld] = useState(false)
  // The server reads the policy from the database, so only the write tells
  // whether it is in force: kept here, across refetches.
  const [notApplied, setNotApplied] = useState(false)
  const onDirtyChange = useCallback((dirty: boolean) => setEditsHeld(dirty), [])

  if (replacing && data && !unreadable) setReplacing(false)
  const editable = licensed === true && data !== undefined && (!unreadable || replacing)
  if (editable && !formShown) setFormShown(true)

  if (!data || licensed === undefined) {
    if (!data && isError) {
      return <LoadError message="Failed to load the privacy policy." onRetry={() => void refetch()} />
    }
    if (licensed === undefined && license.isError) {
      return <LoadError message="Failed to load the license." onRetry={() => void license.refetch()} />
    }
    return <PrivacySkeleton />
  }

  const source: UnreadableSource =
    scope === 'org' ? 'org' : !org.data ? 'unknown' : org.data.unreadable ? 'parent' : 'team'
  const ownUnreadable = source === 'org' || source === 'team'
  const settings = view === 'settings'
  const storedReadOnly = !licensed && data.configured && !unreadable
  const formHidden = !editable || !settings
  const reload = async () => {
    const result = await refetch()
    return result.isError ? undefined : result.data
  }
  const removePolicy = (
    <RemovePolicy
      scope={scope}
      id={id}
      revision={data.revision}
      unreadable={unreadable}
      licensed={licensed}
      editsHeld={editsHeld}
      reload={reload}
      onRemoved={(applied) => {
        setNotApplied(!applied)
        setReplacing(false)
        setFormShown(false)
        setGeneration((n) => n + 1)
      }}
    />
  )

  return (
    <div className="max-w-3xl space-y-6">
      <ViewSwitcher view={view} />
      {(notApplied || !data.active) && (
        <NotInForceNotice onDismiss={data.active ? () => setNotApplied(false) : undefined} />
      )}
      {unreadable && (
        <div className="space-y-3">
          <UnreadableNotice source={source} remedy={unreadableRemedy(source, isOrgAdmin, licensed)} />
          {source === 'unknown' && org.isError && (
            <Button variant="secondary" size="sm" onClick={() => void org.refetch()}>
              Retry
            </Button>
          )}
          {settings && isOrgAdmin && ownUnreadable && data.configured && (
            <div className="flex flex-wrap gap-3">
              {licensed && !replacing && (
                <Button onClick={() => setReplacing(true)}>Write a new policy</Button>
              )}
              {removePolicy}
            </div>
          )}
        </div>
      )}
      {settings && unreadable && replacing && licensed && (
        <Banner
          variant="info"
          title="New policy"
          description="The form starts empty and does not show the stored settings. Saving replaces the stored policy."
        />
      )}
      {(editable || formShown) && (
        <div hidden={formHidden}>
          <PrivacyPolicyForm
            key={`${scope}:${id}:${generation}`}
            scope={scope}
            id={id}
            data={data}
            hidden={formHidden}
            isOrgAdmin={isOrgAdmin}
            reload={reload}
            onApplied={(applied) => setNotApplied(!applied)}
            onUnlicensed={() => void license.refetch()}
            onDirtyChange={onDirtyChange}
          />
        </div>
      )}
      {licensed && !settings && (
        <PIIStatsSection
          key={`${scope}:${id}`}
          scope={scope}
          id={id}
          onUnavailable={() => void license.refetch()}
        />
      )}
      {storedReadOnly && settings && (
        <>
          <Banner
            variant="warning"
            title="This policy stays in force"
            description={
              isOrgAdmin
                ? 'It can be removed. Changing it needs a Pro license.'
                : 'Only an organization admin can remove it. Changing it needs a Pro license.'
            }
          />
          <StoredPolicy data={data} />
          {isOrgAdmin && removePolicy}
        </>
      )}
      {!licensed && !settings && <Upgrade />}
      {!licensed && settings && !data.configured && !unreadable && (
        <>
          <Upgrade />
          <EffectivePolicy view={data.effective} modelDetection={data.model_detection} />
        </>
      )}
    </div>
  )
}

/** Read-only effective policy, for members who may not manage it. */
export function PrivacyReadOnly({ scope, id }: { scope: PIIScope; id: string }) {
  const { data, isError, refetch } = useEffectivePIIPolicy(scope, id)
  const { licensed } = usePIIGovernance()

  if (!data) {
    return isError ? (
      <LoadError message="Failed to load the privacy settings." onRetry={() => void refetch()} />
    ) : (
      <PrivacySkeleton />
    )
  }

  return (
    <div className="max-w-3xl space-y-6">
      {!data.active && <NotInForceNotice />}
      {data.unreadable ? (
        <UnreadableNotice source="unknown" remedy="Ask an organization admin to replace or remove it." />
      ) : (
        <>
          {licensed === false && <Upgrade />}
          <EffectivePolicy view={data.effective} modelDetection={data.model_detection} />
        </>
      )}
    </div>
  )
}
