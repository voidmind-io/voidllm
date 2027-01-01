import type { ModelOption } from '../../hooks/useModelOptions'
import { isPatternName } from '../../lib/modelPattern'
import { providerBadgeVariant, isKnownProvider } from '../../lib/providers'
import { cn } from '../../lib/utils'
import { Badge } from '../ui/Badge'
import { PatternBadge } from '../ui/PatternBadge'

export interface ModelAllowlistRowsProps {
  /** The models that can be chosen. */
  options: ModelOption[]
  /** Names on the saved allowlist. */
  stored: ReadonlySet<string>
  /** Names that are checked now. */
  selected: ReadonlySet<string>
  onToggle: (name: string) => void
  disabled?: boolean
  /** Rounds the first and last row like the list around them. */
  className?: string
}

/**
 * One checkbox row per model. A chosen name that can no longer be chosen gets a
 * row too: the server refuses a list that holds it, so it must be removable.
 */
export function ModelAllowlistRows({
  options,
  stored,
  selected,
  onToggle,
  disabled,
  className,
}: ModelAllowlistRowsProps) {
  const offered = new Set(options.map((option) => option.name))
  // The saved names stay listed after being unchecked, until that is saved.
  const unavailable = [...new Set([...stored, ...selected])].filter((name) => !offered.has(name)).sort()
  const rows: { name: string; option?: ModelOption }[] = [
    ...unavailable.map((name) => ({ name })),
    ...options.map((option) => ({ name: option.name, option })),
  ]

  return rows.map(({ name, option }) => {
    const isSelected = selected.has(name)
    return (
      <label
        key={name}
        className={cn(
          'flex items-center gap-3 py-3 px-4 cursor-pointer transition-colors duration-150',
          'hover:bg-bg-tertiary',
          className,
          isSelected && 'bg-accent/5',
          disabled && 'cursor-not-allowed',
        )}
      >
        <input
          type="checkbox"
          checked={isSelected}
          onChange={() => onToggle(name)}
          disabled={disabled}
          className="accent-accent h-4 w-4 shrink-0 cursor-pointer disabled:cursor-not-allowed"
        />
        <span className="font-mono text-sm text-text-primary flex-1">{name}</span>
        {(option?.is_pattern || isPatternName(name)) && <PatternBadge withAccessHint />}
        {option ? (
          <Badge variant={providerBadgeVariant[isKnownProvider(option.provider) ? option.provider : 'custom']}>
            {option.provider}
          </Badge>
        ) : (
          <Badge variant="warning">Not available</Badge>
        )}
      </label>
    )
  })
}
