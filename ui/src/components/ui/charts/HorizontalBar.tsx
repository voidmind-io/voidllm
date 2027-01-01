import { useChartColors } from '../../../lib/chartColors'

export interface HorizontalBarItem {
  /** Stable unique key; falls back to label when omitted. */
  id?: string
  label: string
  value: number
  detail?: string
}

export type HorizontalBarColor = 'accent' | 'info' | 'success' | 'error' | 'warning'

export interface HorizontalBarProps {
  items: HorizontalBarItem[]
  maxValue?: number
  /** Theme token key for the bar color; defaults to the brand gradient. */
  color?: HorizontalBarColor
}

export function HorizontalBar({ items, maxValue, color }: HorizontalBarProps) {
  const colors = useChartColors()
  const max = maxValue ?? Math.max(...items.map((i) => i.value), 1)
  const solid = color && color !== 'accent' ? colors[color] : undefined

  return (
    <div className="space-y-5">
      {items.map((item, idx) => {
        const pct = max > 0 ? (item.value / max) * 100 : 0
        const opacity = Math.max(1 - idx * 0.2, 0.2)

        const barStyle: React.CSSProperties = solid
          ? { width: `${pct}%`, background: solid, opacity }
          : {
              width: `${pct}%`,
              background: `linear-gradient(90deg, ${colors.info}, ${colors.accent})`,
              opacity,
            }

        return (
          <div key={item.id ?? item.label}>
            <div className="flex items-center justify-between mb-1.5">
              <span className="text-sm text-text-secondary truncate mr-2">{item.label}</span>
              {item.detail != null && (
                <span className="text-xs text-text-tertiary shrink-0 tabular-nums">{item.detail}</span>
              )}
            </div>
            <div className="h-2.5 rounded-full bg-bg-tertiary overflow-hidden">
              <div className="h-full rounded-full transition-all duration-500" style={barStyle} />
            </div>
          </div>
        )
      })}
    </div>
  )
}
