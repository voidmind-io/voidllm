// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useParams } from 'react-router-dom'
import {
  PrivacyManager,
  PrivacyReadOnly,
  PrivacySkeleton,
} from '../components/features/privacy/PrivacyView'
import { useMe } from '../hooks/useMe'
import { isOrgAdmin, isTeamAdminOf } from '../lib/roles'

export default function TeamPrivacyTab() {
  const { teamId = '' } = useParams<{ teamId: string }>()
  const { data: me } = useMe()
  // The role decides which endpoint may be called, so wait for it.
  if (!me) return <PrivacySkeleton />
  if (!isTeamAdminOf(me, teamId)) return <PrivacyReadOnly scope="team" id={teamId} />
  return <PrivacyManager scope="team" id={teamId} isOrgAdmin={isOrgAdmin(me)} />
}
