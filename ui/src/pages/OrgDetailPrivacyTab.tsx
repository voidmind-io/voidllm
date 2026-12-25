// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useParams } from 'react-router-dom'
import { PrivacyManager } from '../components/features/privacy/PrivacyView'

/** Privacy tab of the system-admin organization detail page. */
export default function OrgDetailPrivacyTab() {
  const { orgId = '' } = useParams<{ orgId: string }>()
  return <PrivacyManager scope="org" id={orgId} isOrgAdmin />
}
