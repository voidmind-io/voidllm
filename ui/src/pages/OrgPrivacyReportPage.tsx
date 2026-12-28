// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { Navigate } from 'react-router-dom'
import { LoadError } from '../components/features/privacy/LoadError'
import { PrivacyReport } from '../components/features/privacy/report/PrivacyReport'
import { useReportLanguage } from '../components/features/privacy/report/locale'
import { useMe } from '../hooks/useMe'
import { isOrgAdmin } from '../lib/roles'

/** Data protection report of the own organization, for org admins and above. */
export default function OrgPrivacyReportPage() {
  const { data: me, isError, refetch } = useMe()
  const t = useReportLanguage()
  if (!me) {
    return isError ? (
      <LoadError message={t.page.accountFailed} retryLabel={t.page.retry} onRetry={() => void refetch()} />
    ) : (
      <div lang={t.lang} aria-label={t.page.loading} className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
    )
  }
  if (!isOrgAdmin(me)) return <Navigate to="/org/settings" replace />
  return <PrivacyReport orgId={me.org_id ?? ''} backTo="/org/privacy?view=statistics" />
}
