// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useParams } from 'react-router-dom'
import { BudgetAlertsView } from '../components/features/BudgetAlertsView'

/** Alerts tab of the system-admin organization detail page. */
export default function OrgDetailAlertsTab() {
  const { orgId = '' } = useParams<{ orgId: string }>()
  return <BudgetAlertsView orgId={orgId} />
}
