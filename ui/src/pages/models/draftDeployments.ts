import { emptyDeployment, sameDeployment, type DeploymentErrors, type DeploymentValues } from './deploymentForm'

/** The one open card of the create page. index is null for a new deployment. */
export interface OpenDraft {
  index: number | null
  values: DeploymentValues
  initial: DeploymentValues
  errors: DeploymentErrors
}

/** Deployments of a model that does not exist yet. They are saved with it. */
export interface Drafts {
  list: DeploymentValues[]
  open: OpenDraft | null
}

export function newDraft(): OpenDraft {
  return { index: null, values: emptyDeployment(), initial: emptyDeployment(), errors: {} }
}

export function isDraftEdited(open: OpenDraft | null): boolean {
  return open !== null && !sameDeployment(open.values, open.initial)
}
