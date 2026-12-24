import { useTeamNames } from '../../hooks/usePIIPolicy'
import { shortenId } from '../../lib/utils'

/**
 * Names the team of a key. A team the caller cannot list, such as one they have
 * left, is shown by its shortened id. Teams are read only when needed.
 */
export function useKeyTeamName(orgId: string, needed: boolean): (teamId: string) => string {
  const { data, isLoading } = useTeamNames(orgId, needed)
  return (teamId) => data?.[teamId] ?? (isLoading ? '...' : shortenId(teamId))
}
