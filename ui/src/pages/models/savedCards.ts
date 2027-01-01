import type { DeploymentResponse } from '../../hooks/useModels'
import {
  emptyDeployment,
  sameDeployment,
  valuesFromDeployment,
  type DeploymentErrors,
  type DeploymentValues,
} from './deploymentForm'
import { keepKeyWithDestination } from './keyDestination'
import { mergeValues } from './modelForm'

/**
 * An open card of a stored model. stored is the deployment as it was when the
 * card was opened, so that a refetch cannot change what counts as changed, and
 * null for a new one.
 */
export interface OpenCard {
  stored: DeploymentResponse | null
  values: DeploymentValues
  errors: DeploymentErrors
  /** Raised to move the focus to the API key field. */
  focusKey?: number
  /** The server refused the save because the deployment had changed. */
  conflict?: boolean
}

/** Open cards by deployment id, or NEW_CARD. */
export type OpenCards = Record<string, OpenCard>

export const NEW_CARD = 'new'

export function openCard(stored: DeploymentResponse | null): OpenCard {
  return { stored, values: stored ? valuesFromDeployment(stored) : emptyDeployment(), errors: {} }
}

export function isCardEdited(card: OpenCard): boolean {
  const initial = card.stored ? valuesFromDeployment(card.stored) : emptyDeployment()
  return !sameDeployment(card.values, initial)
}

/** The card on a freshly loaded deployment, with the changes made in it. */
export function rebaseCard(card: OpenCard, fresh: DeploymentResponse | undefined): OpenCard {
  if (!card.stored || !fresh) return { ...card, conflict: false }
  const merged = mergeValues(card.values, valuesFromDeployment(card.stored), valuesFromDeployment(fresh))
  // What an empty URL field stands for, as in deploymentKeyState.
  const kept = (v: DeploymentValues, d: DeploymentResponse) => (v.provider === 'bedrock' ? '' : d.base_url)
  const values = keepKeyWithDestination(card.values, merged, kept(card.values, card.stored), kept(merged, fresh))
  return { ...card, stored: fresh, values, conflict: false }
}
