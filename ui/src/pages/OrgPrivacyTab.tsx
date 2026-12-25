// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { Navigate } from 'react-router-dom'
import { PrivacyManager } from '../components/features/privacy/PrivacyView'
import { useMe } from '../hooks/useMe'
import { isOrgAdmin } from '../lib/roles'

/** Privacy tab of the own-organization area, for org admins and above. */
export default function OrgPrivacyTab() {
  const { data: me } = useMe()
  if (!me) return null
  if (!isOrgAdmin(me)) return <Navigate to="/org/settings" replace />
  return <PrivacyManager scope="org" id={me.org_id ?? ''} isOrgAdmin />
}
