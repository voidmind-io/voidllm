// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { Navigate } from 'react-router-dom'
import { BudgetAlertsView } from '../components/features/BudgetAlertsView'
import { useMe } from '../hooks/useMe'
import { isOrgAdmin } from '../lib/roles'

/** Alerts tab of the own-organization area, for org admins and above. */
export default function OrgAlertsTab() {
  const { data: me } = useMe()
  if (!me) return null
  if (!isOrgAdmin(me)) return <Navigate to="/org/settings" replace />
  return <BudgetAlertsView orgId={me.org_id ?? ''} />
}
