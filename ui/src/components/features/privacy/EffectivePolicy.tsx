// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import type { PIIPolicyView } from '../../../hooks/usePIIPolicy'
import { Badge } from '../../ui/Badge'
import { Section } from './Section'
import { NoModelNotice } from './NoModelNotice'
import { RULES } from './policyForm'

const onOff = (value: boolean) => (
  <Badge variant={value ? 'success' : 'muted'}>{value ? 'On' : 'Off'}</Badge>
)

/** Read-only view of the policy that applies to requests. Term lists show as counts. */
export function EffectivePolicy({
  view,
  modelDetection,
  inForce,
}: {
  view: PIIPolicyView
  modelDetection: boolean
  /** False while the instance does not enforce the stored settings yet. */
  inForce: boolean
}) {
  const rows: [string, React.ReactNode][] = [
    ['PII filter', onOff(view.enabled)],
    ...RULES.map(({ key, label }): [string, React.ReactNode] => [label, onOff(view.rules[key])]),
    ['Always-mask terms', view.always_mask_count],
    ['Never-mask words', view.never_mask_count],
    ['Name recognition: minimum confidence', view.ner.min_score],
    ['Name recognition: confidence for everyday words', view.ner.common_word_min_score],
    ['Name recognition: context rule', onOff(view.ner.context_rule)],
  ]
  return (
    <Section
      title="Effective settings"
      description={
        inForce
          ? 'What applies to requests right now.'
          : 'What applies to requests once the stored settings are in force.'
      }
    >
      {!modelDetection && <NoModelNotice />}
      <dl className="divide-y divide-border">
        {rows.map(([term, value]) => (
          <div key={term} className="flex items-center justify-between gap-4 py-2">
            <dt className="text-sm text-text-secondary">{term}</dt>
            <dd className="text-sm text-text-primary">{value}</dd>
          </div>
        ))}
      </dl>
    </Section>
  )
}
