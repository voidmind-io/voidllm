// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import type { PIIPolicyResponse } from '../../../hooks/usePIIPolicy'
import { EffectivePolicy } from './EffectivePolicy'
import { Section } from './Section'
import { TermList } from './TermList'

/** Read-only view of a stored policy that cannot be changed without a license. */
export function StoredPolicy({ data }: { data: PIIPolicyResponse }) {
  const always = data.policy.always_mask ?? []
  const never = data.policy.never_mask ?? []
  return (
    <>
      {data.effective && (
        <EffectivePolicy
          view={data.effective}
          modelDetection={data.model_detection}
          inForce={data.active}
        />
      )}
      {always.length > 0 && (
        <Section title="Always mask" description="The terms set in this policy.">
          <TermList
            label="Always-mask terms"
            empty=""
            items={always.map((t) => ({
              key: `${t.type}:${t.term}`,
              term: t.term,
              type: t.type,
              removable: false,
            }))}
          />
        </Section>
      )}
      {never.length > 0 && (
        <Section title="Never mask" description="The words set in this policy.">
          <TermList
            label="Never-mask words"
            empty=""
            items={never.map((term) => ({ key: term, term, removable: false }))}
          />
        </Section>
      )}
    </>
  )
}
