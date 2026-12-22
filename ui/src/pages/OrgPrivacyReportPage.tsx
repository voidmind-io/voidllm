import { Navigate } from 'react-router-dom'
import { LoadError } from '../components/features/privacy/LoadError'
import { PrivacyReport } from '../components/features/privacy/report/PrivacyReport'
import { useMe } from '../hooks/useMe'
import { isOrgAdmin } from '../lib/roles'

/** Data protection report of the own organization, for org admins and above. */
export default function OrgPrivacyReportPage() {
  const { data: me, isError, refetch } = useMe()
  if (!me) {
    return isError ? (
      <LoadError message="Failed to load your account." onRetry={() => void refetch()} />
    ) : (
      <div aria-label="Loading report" className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
    )
  }
  if (!isOrgAdmin(me)) return <Navigate to="/org/settings" replace />
  return <PrivacyReport orgId={me.org_id ?? ''} backTo="/org/privacy?view=statistics" />
}
