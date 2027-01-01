import {
  ResponsiveContainer,
  AreaChart as RechartsAreaChart,
  Area,
  XAxis,
  YAxis,
  Tooltip,
  CartesianGrid,
} from 'recharts'
import type { TooltipContentProps } from 'recharts'
import type { ValueType, NameType } from 'recharts/types/component/DefaultTooltipContent'
import { useChartColors } from '../../../lib/chartColors'
import type { ChartColors } from '../../../lib/chartColors'

export type AreaChartColor = 'accent' | 'success' | 'error' | 'warning' | 'info'

export interface AreaChartProps {
  /** `tooltipLabel` replaces `label` in the tooltip when the axis label alone is ambiguous. */
  data: { label: string; value: number; tooltipLabel?: string }[]
  height?: number
  /** Theme token key for the series color. Defaults to the accent token. */
  color?: AreaChartColor
  showGrid?: boolean
  formatValue?: (n: number) => string
}

function resolveColor(color: AreaChartColor | undefined, colors: ChartColors): string {
  switch (color) {
    case 'success':
      return colors.success
    case 'error':
      return colors.error
    case 'warning':
      return colors.warning
    case 'info':
      return colors.info
    case 'accent':
    case undefined:
      return colors.accent
  }
}

function renderTooltip(
  props: TooltipContentProps<ValueType, NameType>,
  colors: ChartColors,
  formatValue?: (n: number) => string,
) {
  const { active, payload, label } = props
  if (!active || !payload || payload.length === 0) return null
  const raw = payload[0]?.value
  const numVal = typeof raw === 'number' ? raw : 0
  const display = formatValue ? formatValue(numVal) : numVal.toLocaleString()
  const point = payload[0]?.payload as AreaChartProps['data'][number] | undefined
  return (
    <div
      style={{
        background: colors.tooltipBg,
        border: `1px solid ${colors.grid}`,
        borderRadius: 8,
        padding: '8px 12px',
      }}
    >
      <p style={{ color: colors.tertiary, fontSize: 11, marginBottom: 2 }}>{point?.tooltipLabel ?? label}</p>
      <p style={{ color: colors.primary, fontSize: 14, fontWeight: 600 }}>{display}</p>
    </div>
  )
}

const GRADIENT_ID_PREFIX = 'area-chart-gradient-'

export function AreaChart({
  data,
  height = 300,
  color = 'accent',
  showGrid = false,
  formatValue,
}: AreaChartProps) {
  const colors = useChartColors()
  const stroke = resolveColor(color, colors)
  // Derive a stable ID from the semantic color key so multiple charts can coexist.
  const gradientId = `${GRADIENT_ID_PREFIX}${color}`

  return (
    <ResponsiveContainer width="100%" height={height}>
      <RechartsAreaChart data={data} margin={{ top: 4, right: 4, left: 0, bottom: 0 }}>
        <defs>
          <linearGradient id={gradientId} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor={stroke} stopOpacity={0.3} />
            <stop offset="100%" stopColor={stroke} stopOpacity={0} />
          </linearGradient>
        </defs>

        {showGrid && (
          <CartesianGrid
            strokeDasharray="3 3"
            stroke={colors.grid}
            vertical={false}
          />
        )}

        <XAxis
          dataKey="label"
          tick={{ fill: colors.tertiary, fontSize: 11 }}
          axisLine={false}
          tickLine={false}
        />

        <YAxis hide />

        <Tooltip
          content={(tooltipProps) => renderTooltip(tooltipProps, colors, formatValue)}
          cursor={{ stroke: colors.grid, strokeWidth: 1 }}
        />

        <Area
          type="monotone"
          dataKey="value"
          stroke={stroke}
          strokeWidth={2}
          fill={`url(#${gradientId})`}
          dot={false}
          activeDot={{ r: 4, fill: stroke, stroke: colors.track, strokeWidth: 2 }}
        />
      </RechartsAreaChart>
    </ResponsiveContainer>
  )
}
