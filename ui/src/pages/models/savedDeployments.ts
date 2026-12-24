import type { DeploymentResponse } from '../../hooks/useModels'
import {
  emptyDeployment,
  sameDeployment,
  valuesFromDeployment,
  type DeploymentErrors,
  type DeploymentValues,
} from './deploymentForm'

/**
 * An open card of a stored model. stored is the deployment as it was when the
 * card was opened, so that a refetch cannot change what counts as changed, and
 * null for a new one.
 */
export interface OpenCard {
  stored: DeploymentResponse | null
  values: DeploymentValues
  errors: DeploymentErrors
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
