import { useParams, Outlet, Navigate } from 'react-router-dom'
import { PageHeader } from '../components/ui/PageHeader'
import { Tabs } from '../components/ui/Tabs'
import { useOrg } from '../hooks/useOrg'
import { useMe } from '../hooks/useMe'
import { LoadError } from '../components/features/privacy/LoadError'
import type { Tab } from '../components/ui/Tabs'

export default function OrgDetailPage() {
  const { orgId = '' } = useParams<{ orgId: string }>()

  const { data: me, isError: meFailed, refetch: refetchMe } = useMe()
  const { data: org } = useOrg(orgId)

  if (!orgId) {
    return <Navigate to="/orgs" replace />
  }

  // The tabs below call system-admin endpoints, so wait for the role.
  if (!me) {
    return meFailed ? (
      <LoadError message="Failed to load your account." onRetry={() => void refetchMe()} />
    ) : (
      <div aria-label="Loading organization" className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
    )
  }

  if (!me.is_system_admin) {
    return <Navigate to="/" replace />
  }

  const tabs: Tab[] = [
    { label: 'Members', path: `/orgs/${orgId}/members` },
    { label: 'Teams', path: `/orgs/${orgId}/teams` },
    { label: 'Settings', path: `/orgs/${orgId}/settings` },
    { label: 'SSO', path: `/orgs/${orgId}/sso` },
    { label: 'Alerts', path: `/orgs/${orgId}/alerts` },
    { label: 'Privacy', path: `/orgs/${orgId}/privacy` },
  ]

  return (
    <>
      <PageHeader
        title={org?.name ?? 'Organization'}
        description={org?.slug ? `/${org.slug}` : 'Manage organization settings, members, and teams'}
      />
      <Tabs tabs={tabs} />
      <Outlet />
    </>
  )
}
