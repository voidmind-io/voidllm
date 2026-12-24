import type { ModelHealthInfo } from '../../hooks/useModelHealth'
import { cn } from '../../lib/utils'

const healthConfig: Record<
  ModelHealthInfo['status'],
  { dotClass: string; label: string }
> = {
  healthy:   { dotClass: 'bg-success',         label: 'Healthy' },
  degraded:  { dotClass: 'bg-warning',          label: 'Degraded' },
  unhealthy: { dotClass: 'bg-error',            label: 'Unhealthy' },
  unknown:   { dotClass: 'bg-text-tertiary',    label: 'Unknown' },
}

interface HealthBadgeProps {
  info: ModelHealthInfo | undefined
}

export function HealthBadge({ info }: HealthBadgeProps) {
  if (info === undefined) {
    return (
      <div className="flex items-center gap-1.5">
        <span className="w-2 h-2 rounded-full bg-text-tertiary opacity-40 shrink-0" aria-hidden="true" />
        <span className="text-text-tertiary text-sm">Unknown</span>
      </div>
    )
  }

  const { dotClass, label } = healthConfig[info.status]

  return (
    <div className="flex items-center gap-2">
      <div className="flex items-center gap-1.5">
        <span className={cn('w-2 h-2 rounded-full shrink-0', dotClass)} aria-hidden="true" />
        <span className="text-text-secondary text-sm">{label}</span>
      </div>
      {info.latency_ms > 0 && (
        <span className="text-text-tertiary text-xs tabular-nums">{info.latency_ms}ms</span>
      )}
    </div>
  )
}
