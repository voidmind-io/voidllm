// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { Navigate, useParams } from 'react-router-dom'
import { LoadError } from '../components/features/privacy/LoadError'
import { PrivacyReport } from '../components/features/privacy/report/PrivacyReport'
import { useReportLanguage } from '../components/features/privacy/report/locale'
import { useMe } from '../hooks/useMe'

/** Data protection report of any organization, for system admins. */
export default function OrgDetailPrivacyReportPage() {
  const { orgId = '' } = useParams<{ orgId: string }>()
  const { data: me, isError, refetch } = useMe()
  const t = useReportLanguage()
  if (!me) {
    return isError ? (
      <LoadError message={t.page.accountFailed} retryLabel={t.page.retry} onRetry={() => void refetch()} />
    ) : (
      <div lang={t.lang} aria-label={t.page.loading} className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
    )
  }
  if (!me.is_system_admin) return <Navigate to="/" replace />
  return <PrivacyReport orgId={orgId} backTo={`/orgs/${orgId}/privacy?view=statistics`} />
}
