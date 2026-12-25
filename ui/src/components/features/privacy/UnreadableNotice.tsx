// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { Banner } from '../../ui/Banner'

/**
 * Which stored policy cannot be read: the one of the organization shown, the one
 * of the team shown, the organization policy a team builds on, or one of the two
 * while that is not known.
 */
export type UnreadableSource = 'org' | 'team' | 'parent' | 'unknown'

const TITLES: Record<UnreadableSource, string> = {
  org: 'The stored organization policy cannot be read',
  team: 'The stored team policy cannot be read',
  parent: 'The stored organization policy cannot be read',
  unknown: 'A stored policy cannot be read',
}

export interface UnreadableNoticeProps {
  source: UnreadableSource
  /** The instance has not loaded the stored settings yet. */
  pending: boolean
  /** What to do about it, for this reader. */
  remedy?: string
}

export function UnreadableNotice({ source, pending, remedy }: UnreadableNoticeProps) {
  const who = source === 'org' ? 'organization' : 'team'
  return (
    <Banner
      variant="error"
      title={TITLES[source]}
      description={`Requests of this ${who} that need protection by the PII filter are ${
        pending ? 'refused once this instance has loaded the stored settings' : 'being refused'
      }.${remedy ? ` ${remedy}` : ''}`}
    />
  )
}
