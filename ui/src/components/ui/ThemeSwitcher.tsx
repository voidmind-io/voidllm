import { useId, useRef } from 'react'
import type { KeyboardEvent, ReactNode } from 'react'
import { cn } from '../../lib/utils'
import { useTheme } from '../../lib/theme'
import type { ThemePreference } from '../../lib/theme'

export interface ThemeSwitcherProps {
  /** Renders only the compact segmented control, for the sidebar. */
  compact?: boolean
  className?: string
}

const iconProps = {
  className: 'h-3.5 w-3.5',
  viewBox: '0 0 24 24',
  fill: 'none',
  stroke: 'currentColor',
  strokeWidth: 1.75,
  strokeLinecap: 'round' as const,
  strokeLinejoin: 'round' as const,
  'aria-hidden': true as const,
}

function DarkIcon() {
  return (
    <svg {...iconProps}>
      <path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z" />
    </svg>
  )
}

function LightIcon() {
  return (
    <svg {...iconProps}>
      <circle cx="12" cy="12" r="4" />
      <path d="M12 2v2m0 16v2M4.93 4.93l1.41 1.41m11.32 11.32l1.41 1.41M2 12h2m16 0h2M4.93 19.07l1.41-1.41m11.32-11.32l1.41-1.41" />
    </svg>
  )
}

function SystemIcon() {
  return (
    <svg {...iconProps}>
      <rect x="3" y="4" width="18" height="12" rx="2" />
      <path d="M8 20h8m-4-4v4" />
    </svg>
  )
}

const OPTIONS: { value: ThemePreference; label: string; icon: ReactNode }[] = [
  { value: 'dark', label: 'Dark', icon: <DarkIcon /> },
  { value: 'light', label: 'Light', icon: <LightIcon /> },
  { value: 'system', label: 'System', icon: <SystemIcon /> },
]

const ORDER: ThemePreference[] = ['dark', 'light', 'system']

/**
 * Three-option segmented theme control. Native radio inputs provide the
 * semantics; the group implements roving tabindex and arrow/Home/End movement
 * explicitly so the behaviour is the same in every browser and test runner.
 * The active state comes from ThemeProvider; nothing is stored locally here.
 */
export function ThemeSwitcher({ compact = false, className }: ThemeSwitcherProps) {
  const { preference, setPreference } = useTheme()
  const id = useId()
  const legendId = `${id}-legend`
  const groupName = `theme-${id}`
  const inputs = useRef<Record<ThemePreference, HTMLInputElement | null>>({
    dark: null,
    light: null,
    system: null,
  })

  function select(value: ThemePreference) {
    if (value !== preference) setPreference(value)
    inputs.current[value]?.focus()
  }

  function handleKeyDown(event: KeyboardEvent<HTMLDivElement>) {
    const current = ORDER.indexOf(preference)
    switch (event.key) {
      case 'ArrowRight':
      case 'ArrowDown':
        event.preventDefault()
        select(ORDER[(current + 1) % ORDER.length]!)
        break
      case 'ArrowLeft':
      case 'ArrowUp':
        event.preventDefault()
        select(ORDER[(current - 1 + ORDER.length) % ORDER.length]!)
        break
      case 'Home':
        event.preventDefault()
        select(ORDER[0]!)
        break
      case 'End':
        event.preventDefault()
        select(ORDER[ORDER.length - 1]!)
        break
      default:
        break
    }
  }

  return (
    <fieldset className={cn('m-0 min-w-0 border-0 p-0', className)}>
      <legend
        id={legendId}
        className={
          compact
            ? 'sr-only'
            : 'mb-2 text-xs font-semibold uppercase tracking-wider text-text-tertiary'
        }
      >
        Theme
      </legend>
      <div
        role="radiogroup"
        aria-labelledby={legendId}
        onKeyDown={handleKeyDown}
        className="flex gap-1 rounded-lg border border-border bg-bg-tertiary p-1"
      >
        {OPTIONS.map((option) => {
          const checked = preference === option.value
          return (
            <label
              key={option.value}
              className={cn(
                'flex flex-1 cursor-pointer items-center justify-center gap-1.5 rounded-md px-2 py-1.5 text-xs font-medium transition-colors',
                'focus-within:ring-2 focus-within:ring-accent focus-within:ring-offset-1 focus-within:ring-offset-bg-tertiary',
                checked
                  ? 'bg-bg-primary text-accent shadow-sm'
                  : 'text-text-secondary hover:text-text-primary',
              )}
            >
              <input
                ref={(element) => {
                  inputs.current[option.value] = element
                }}
                type="radio"
                name={groupName}
                value={option.value}
                checked={checked}
                tabIndex={checked ? 0 : -1}
                onChange={() => setPreference(option.value)}
                className="sr-only"
              />
              <span className="inline-flex h-3.5 w-3.5 shrink-0 items-center justify-center" aria-hidden="true">
                {option.icon}
              </span>
              <span>{option.label}</span>
            </label>
          )
        })}
      </div>
    </fieldset>
  )
}
