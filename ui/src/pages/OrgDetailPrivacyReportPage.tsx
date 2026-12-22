import { Navigate, useParams } from 'react-router-dom'
import { LoadError } from '../components/features/privacy/LoadError'
import { PrivacyReport } from '../components/features/privacy/report/PrivacyReport'
import { t } from '../components/features/privacy/report/locale'
import { useMe } from '../hooks/useMe'

/** Data protection report of any organization, for system admins. */
export default function OrgDetailPrivacyReportPage() {
  const { orgId = '' } = useParams<{ orgId: string }>()
  const { data: me, isError, refetch } = useMe()
  if (!me) {
    return isError ? (
      <LoadError message={t.page.accountFailed} onRetry={() => void refetch()} />
    ) : (
      <div aria-label={t.page.loading} className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
    )
  }
  if (!me.is_system_admin) return <Navigate to="/" replace />
  return <PrivacyReport orgId={orgId} backTo={`/orgs/${orgId}/privacy?view=statistics`} />
}
