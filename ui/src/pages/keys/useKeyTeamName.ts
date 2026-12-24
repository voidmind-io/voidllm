import { useTeamNames } from '../../hooks/usePIIPolicy'
import { shortenId } from '../../lib/utils'

export interface KeyTeamName {
  label: string
  /** The full name, or the full id where the label shows a shortened one. */
  title: string
}

/**
 * Names the team of a key. Where there is no name, the label says whether the
 * list failed to load or does not hold the team, such as one the caller has
 * left. Teams are read only when needed.
 */
export function useKeyTeamName(orgId: string, needed: boolean): (teamId: string) => KeyTeamName {
  const { data, isLoading, isError } = useTeamNames(orgId, needed)
  return (teamId) => {
    const name = data?.[teamId]
    if (name !== undefined) return { label: name, title: name }
    if (isLoading) return { label: '...', title: teamId }
    const reason = isError ? 'name not loaded' : 'not available to you'
    return { label: `${shortenId(teamId)} (${reason})`, title: teamId }
  }
}
