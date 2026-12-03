import { Badge } from './Badge'

export const PATTERN_ACCESS_HINT = 'grants all matching models, including future ones'

interface PatternBadgeProps {
  /** When true the badge carries the access-grant tooltip. */
  withAccessHint?: boolean
}

export function PatternBadge({ withAccessHint = false }: PatternBadgeProps) {
  return (
    <Badge variant="info" title={withAccessHint ? PATTERN_ACCESS_HINT : 'Matches any model id with this prefix'}>
      pattern
    </Badge>
  )
}
