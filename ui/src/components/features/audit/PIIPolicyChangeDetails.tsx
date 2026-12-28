// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { shortenId } from '../../../lib/utils'
import { Badge, type BadgeProps } from '../../ui/Badge'
import { parsePIIPolicyChange, type PIIDirection, type SettingChange } from './piiPolicyChange'

const DIRECTION_BADGE: Record<
  PIIDirection,
  { text: string; variant: NonNullable<BadgeProps['variant']>; warn?: boolean }
> = {
  loosened: { text: 'Protection loosened', variant: 'error', warn: true },
  both: { text: 'Protection loosened and tightened', variant: 'warning', warn: true },
  tightened: { text: 'Protection tightened', variant: 'success' },
  none: { text: 'Protection unchanged', variant: 'muted' },
  unknown: { text: 'Effect on protection unknown', variant: 'warning' },
}

function WarningIcon() {
  return (
    <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0z" />
      <line x1="12" y1="9" x2="12" y2="13" />
      <line x1="12" y1="17" x2="12.01" y2="17" />
    </svg>
  )
}

const valueText = (value: SettingChange['from']) => {
  if (value === null) return 'Inherited'
  if (typeof value === 'boolean') return value ? 'On' : 'Off'
  return String(value)
}

/** Readable form of a pii_policy audit description, raw text if it cannot be read. */
export function PIIPolicyChangeDetails({ description }: { description: string }) {
  const change = parsePIIPolicyChange(description)
  if (!change) {
    return (
      <code className="text-xs font-mono bg-bg-tertiary px-1.5 py-0.5 rounded text-text-secondary break-all">
        {description}
      </code>
    )
  }

  const { text, variant, warn } = DIRECTION_BADGE[change.direction]
  // Without the previous policy the server records no field changes.
  const nothingListed =
    change.direction !== 'unknown' && change.settings.length === 0 && change.terms.length === 0

  return (
    <div className="min-w-64 space-y-1.5">
      <div className="flex flex-wrap items-center gap-2">
        <Badge
          variant={variant}
          icon={warn ? <WarningIcon /> : undefined}
          className={warn ? 'border border-current font-semibold font-sans' : 'font-sans'}
        >
          {text}
        </Badge>
        <span className="text-xs text-text-tertiary" title={change.teamId}>
          {change.scope === 'org' ? 'Organization policy' : 'Team policy'}
          {change.teamId ? ` ${shortenId(change.teamId)}` : ''}
        </span>
      </div>
      {nothingListed && <p className="text-xs text-text-tertiary">No stored settings changed</p>}
      <ul className="space-y-0.5 text-xs">
        {change.settings.map((s) => (
          <li key={s.label}>
            <span className="text-text-tertiary">{s.label}: </span>
            <span className="text-text-secondary">{valueText(s.from)}</span>
            <span className="text-text-tertiary" aria-hidden="true"> → </span>
            <span className="sr-only"> changed to </span>
            <span className="text-text-primary">{valueText(s.to)}</span>
          </li>
        ))}
        {change.terms.map((t) => (
          <li key={t.label}>
            <span className="text-text-tertiary">{t.label}: </span>
            <span className="text-text-primary">{t.added} added, {t.removed} removed</span>
          </li>
        ))}
      </ul>
    </div>
  )
}
