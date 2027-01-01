import type { MCPServerHealth } from '../../hooks/useMCPServerHealth'
import { useChartColors } from '../../lib/chartColors'

function formatRelativeTime(isoString: string): string {
  const diffMs = Date.now() - new Date(isoString).getTime()
  const diffS = Math.floor(diffMs / 1000)
  if (diffS < 60) return `${diffS}s ago`
  const diffM = Math.floor(diffS / 60)
  if (diffM < 60) return `${diffM}m ago`
  const diffH = Math.floor(diffM / 60)
  return `${diffH}h ago`
}

interface HealthIndicatorProps {
  health: MCPServerHealth | undefined
  /** The health list is still being read. */
  loading?: boolean
}

export function HealthIndicator({ health, loading }: HealthIndicatorProps) {
  const colors = useChartColors()

  if (health === undefined && loading) {
    return <div aria-label="Loading health" className="h-4 w-16 animate-pulse rounded bg-bg-tertiary" />
  }
  // The API leaves out servers it does not probe or does not report to the caller.
  if (health === undefined) {
    return (
      <div className="flex items-center gap-1.5">
        <span
          className="w-2 h-2 rounded-full shrink-0"
          style={{ backgroundColor: colors.muted }}
          aria-hidden="true"
        />
        <span className="text-text-tertiary text-sm">Not checked</span>
      </div>
    )
  }

  const dotColor =
    health.status === 'healthy'
      ? colors.success
      : health.status === 'unhealthy'
        ? colors.error
        : colors.muted

  const label =
    health.status === 'healthy'
      ? 'Healthy'
      : health.status === 'unhealthy'
        ? 'Unhealthy'
        : 'Not checked'

  const labelColor =
    health.status === 'healthy' ? '' : health.status === 'unhealthy' ? 'text-error' : 'text-text-tertiary'

  const tooltipParts: string[] = []
  if (health.last_check) tooltipParts.push(`Last check: ${formatRelativeTime(health.last_check)}`)
  if (health.latency_ms > 0) tooltipParts.push(`Latency: ${health.latency_ms}ms`)
  if (health.tool_count > 0) tooltipParts.push(`Tools: ${health.tool_count}`)
  if (health.last_error) tooltipParts.push(`Error: ${health.last_error}`)
  const tooltip = tooltipParts.join('\n')

  return (
    <div
      className="flex flex-wrap items-center gap-x-1.5"
      title={tooltip || undefined}
    >
      <span className="inline-flex items-center gap-1.5">
        <span
          className="w-2 h-2 rounded-full shrink-0"
          style={{ backgroundColor: dotColor }}
          aria-hidden="true"
        />
        <span className={`text-sm ${labelColor}`}>{label}</span>
      </span>
      {health.status === 'healthy' && health.latency_ms > 0 && (
        <span className="text-text-tertiary text-xs tabular-nums">{health.latency_ms}ms</span>
      )}
    </div>
  )
}
