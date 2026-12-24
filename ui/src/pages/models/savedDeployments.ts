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
  /** A typed key was dropped because the endpoint changed on the server. */
  keyCleared?: boolean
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

/**
 * Takes fresh server values into an open card. Untouched fields follow them. A
 * typed key is dropped when the endpoint changed, so that it is not saved for
 * an address the user has not seen.
 */
export function refreshCard(card: OpenCard, fresh: DeploymentResponse): OpenCard {
  if (!card.stored) return card
  const before = valuesFromDeployment(card.stored)
  const after = valuesFromDeployment(fresh)
  if (sameDeployment(before, after)) return card
  const values = { ...card.values }
  const take = <K extends keyof DeploymentValues>(key: K) => {
    if (values[key] === before[key]) values[key] = after[key]
  }
  for (const key of Object.keys(values) as (keyof DeploymentValues)[]) take(key)
  const moved = (['provider', 'baseUrl', 'region', 'bedrockAuth'] as const).some((key) => before[key] !== after[key])
  const dropKey = moved && card.values.apiKey !== ''
  if (dropKey) values.apiKey = ''
  return { ...card, stored: fresh, values, keyCleared: card.keyCleared || dropKey }
}
