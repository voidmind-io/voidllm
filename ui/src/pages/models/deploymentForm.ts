import type {
  CreateDeploymentParams,
  DeploymentResponse,
  UpdateDeploymentParams,
} from '../../hooks/useModels'
import {
  BEDROCK_API_KEY_ERROR,
  normalizeBedrockRegion,
  toBedrockAuth,
  validateBedrockEndpoint,
  validateBedrockRegion,
  validateRoleArn,
  type BedrockAuth,
} from './bedrock'
import { keyState, type KeyState } from './keyDestination'
import { nullableFlagPatch, piiFilterFromResponse, piiFilterToParam } from './options'

/** The editable fields of one deployment card. */
export interface DeploymentValues {
  name: string
  provider: string
  baseUrl: string
  apiKey: string
  removeKeyFor: string
  refusedFor: string
  changedUnder: string
  azureDeployment: string
  azureApiVersion: string
  region: string
  bedrockModelId: string
  bedrockAuth: BedrockAuth
  bedrockRoleArn: string
  /** No fields of their own: carried from a copied deployment into the create request. */
  gcpProject: string
  gcpLocation: string
  piiFilter: string
  weight: string
  priority: string
  functionalProbe: string
}

export interface DeploymentErrors {
  name?: string
  provider?: string
  base_url?: string
  region?: string
  bedrock_model_id?: string
  bedrock_role_arn?: string
  api_key?: string
}

export function emptyDeployment(): DeploymentValues {
  return {
    name: '',
    provider: 'openai',
    baseUrl: '',
    apiKey: '',
    removeKeyFor: '',
    refusedFor: '',
    changedUnder: '',
    azureDeployment: '',
    azureApiVersion: '',
    region: '',
    bedrockModelId: '',
    bedrockAuth: 'api_key',
    bedrockRoleArn: '',
    gcpProject: '',
    gcpLocation: '',
    piiFilter: 'default',
    weight: '1',
    priority: '0',
    functionalProbe: 'default',
  }
}

/** Prefills a card from a stored deployment. The stored API key is never known. */
export function valuesFromDeployment(d: DeploymentResponse): DeploymentValues {
  return {
    name: d.name,
    provider: d.provider,
    baseUrl: d.base_url ?? '',
    apiKey: '',
    removeKeyFor: '',
    refusedFor: '',
    changedUnder: '',
    azureDeployment: d.azure_deployment ?? '',
    azureApiVersion: d.azure_api_version ?? '',
    region: d.region ?? '',
    bedrockModelId: d.bedrock_model_id ?? '',
    bedrockAuth: toBedrockAuth(d.bedrock_auth),
    bedrockRoleArn: d.bedrock_role_arn ?? '',
    gcpProject: d.gcp_project ?? '',
    gcpLocation: d.gcp_location ?? '',
    piiFilter: piiFilterFromResponse(d.pii_filter),
    weight: String(d.weight ?? 1),
    priority: String(d.priority ?? 0),
    functionalProbe: piiFilterFromResponse(d.functional_probe),
  }
}

export function sameDeployment(a: DeploymentValues, b: DeploymentValues): boolean {
  return (Object.keys(a) as (keyof DeploymentValues)[]).every((key) => a[key] === b[key])
}

/** The key state of a stored deployment. An empty URL field keeps the stored one, except for Bedrock. */
export function deploymentKeyState(v: DeploymentValues, stored: DeploymentResponse): KeyState {
  return keyState(v, stored, v.provider === 'bedrock' ? '' : stored.base_url)
}

/** Validates a card. `stored` is set when an existing deployment is edited. */
export function validateDeployment(v: DeploymentValues, stored?: DeploymentResponse): DeploymentErrors {
  const next: DeploymentErrors = {}
  const isBedrock = v.provider === 'bedrock'
  if (!v.name.trim()) next.name = 'Name is required'
  if (!v.provider) next.provider = 'Provider is required'
  if (!stored && !isBedrock && !v.baseUrl.trim()) next.base_url = 'Base URL is required'
  if (!isBedrock) return next

  const regionError = validateBedrockRegion(v.region)
  if (regionError) next.region = regionError
  if (!v.bedrockModelId.trim()) next.bedrock_model_id = 'Bedrock model ID is required'
  const arnError = validateRoleArn(v.bedrockAuth, v.bedrockRoleArn)
  if (arnError) next.bedrock_role_arn = arnError
  // A key of another provider or auth mode is no Bedrock key.
  const hasBedrockKey =
    stored?.has_api_key && stored.provider === 'bedrock' && toBedrockAuth(stored.bedrock_auth) === 'api_key'
  const keyRequired = v.bedrockAuth === 'api_key' && !hasBedrockKey
  if (keyRequired && !v.apiKey.trim()) next.api_key = BEDROCK_API_KEY_ERROR
  const endpointError = validateBedrockEndpoint(v.bedrockAuth, v.region, v.baseUrl)
  if (endpointError) next.base_url = endpointError
  return next
}

/** The settings without a field, for a create request. */
function carried(v: DeploymentValues): Partial<CreateDeploymentParams> {
  const params: Partial<CreateDeploymentParams> = {}
  if (v.provider === 'vertex' && v.gcpProject) params.gcp_project = v.gcpProject
  if (v.provider === 'vertex' && v.gcpLocation) params.gcp_location = v.gcpLocation
  const piiFilter = piiFilterToParam(v.piiFilter)
  if (piiFilter !== undefined) params.pii_filter = piiFilter
  return params
}

/**
 * The endpoint as the form shows it. It goes into every update that sets or
 * removes the key, so that the server stores exactly the pair that was on screen.
 */
export function endpointFields(
  v: Pick<
    DeploymentValues,
    | 'provider'
    | 'baseUrl'
    | 'region'
    | 'bedrockModelId'
    | 'bedrockAuth'
    | 'bedrockRoleArn'
    | 'azureDeployment'
    | 'azureApiVersion'
  >,
): UpdateDeploymentParams {
  const params: UpdateDeploymentParams = { provider: v.provider, base_url: v.baseUrl.trim() }
  if (v.provider === 'bedrock') {
    params.region = normalizeBedrockRegion(v.region)
    params.bedrock_model_id = v.bedrockModelId.trim()
    params.bedrock_auth = v.bedrockAuth
    params.bedrock_role_arn = v.bedrockAuth === 'iam' ? v.bedrockRoleArn.trim() : ''
  }
  if (v.provider === 'azure') {
    params.azure_deployment = v.azureDeployment.trim()
    params.azure_api_version = v.azureApiVersion.trim()
  }
  return params
}

/** Payload for a deployment that is created together with its new model. */
export function draftPayload(v: DeploymentValues): CreateDeploymentParams {
  const isBedrock = v.provider === 'bedrock'
  const isIam = isBedrock && v.bedrockAuth === 'iam'
  return {
    name: v.name,
    provider: v.provider,
    base_url: v.baseUrl.trim() || undefined,
    api_key: isIam ? undefined : v.apiKey || undefined,
    azure_deployment: v.azureDeployment || undefined,
    azure_api_version: v.azureApiVersion || undefined,
    region: isBedrock ? normalizeBedrockRegion(v.region) : undefined,
    bedrock_model_id: isBedrock ? v.bedrockModelId.trim() : undefined,
    bedrock_auth: isBedrock ? v.bedrockAuth : undefined,
    bedrock_role_arn: isIam && v.bedrockRoleArn.trim() ? v.bedrockRoleArn.trim() : undefined,
    weight: parseInt(v.weight, 10) || 1,
    priority: parseInt(v.priority, 10) || 0,
    functional_probe: piiFilterToParam(v.functionalProbe),
    ...carried(v),
  }
}

/** Payload for a deployment added to an existing model. */
export function addPayload(v: DeploymentValues): CreateDeploymentParams {
  const isAzure = v.provider === 'azure'
  const isBedrock = v.provider === 'bedrock'
  const isIam = isBedrock && v.bedrockAuth === 'iam'
  const weight = parseInt(v.weight, 10)
  const priority = parseInt(v.priority, 10)
  return {
    name: v.name.trim(),
    provider: v.provider,
    base_url: v.baseUrl.trim() || undefined,
    api_key: isIam ? undefined : v.apiKey.trim() || undefined,
    azure_deployment: isAzure && v.azureDeployment.trim() ? v.azureDeployment.trim() : undefined,
    azure_api_version: isAzure && v.azureApiVersion.trim() ? v.azureApiVersion.trim() : undefined,
    region: isBedrock ? normalizeBedrockRegion(v.region) : undefined,
    bedrock_model_id: isBedrock ? v.bedrockModelId.trim() : undefined,
    bedrock_auth: isBedrock ? v.bedrockAuth : undefined,
    bedrock_role_arn: isIam && v.bedrockRoleArn.trim() ? v.bedrockRoleArn.trim() : undefined,
    weight: !isNaN(weight) ? weight : 1,
    priority: !isNaN(priority) ? priority : 0,
    functional_probe: piiFilterToParam(v.functionalProbe),
    ...carried(v),
  }
}

/** The changed fields of an existing deployment. */
export function deploymentPatch(v: DeploymentValues, stored: DeploymentResponse): UpdateDeploymentParams {
  const isAzure = v.provider === 'azure'
  const isBedrock = v.provider === 'bedrock'
  const isIam = isBedrock && v.bedrockAuth === 'iam'
  // An emptied field means the default.
  const weight = v.weight.trim() ? parseInt(v.weight, 10) : 1
  const priority = v.priority.trim() ? parseInt(v.priority, 10) : 0
  const params: UpdateDeploymentParams = {}

  if (v.name.trim() !== stored.name) params.name = v.name.trim()
  if (v.provider !== stored.provider) params.provider = v.provider
  // Spaces around a stored URL are no change: sending it without them would be one.
  const storedUrl = (stored.base_url ?? '').trim()
  if (isBedrock) {
    if (v.baseUrl.trim() !== storedUrl) params.base_url = v.baseUrl.trim()
  } else if (v.baseUrl.trim() && v.baseUrl.trim() !== storedUrl) {
    params.base_url = v.baseUrl.trim()
  }
  if (isIam) {
    if (toBedrockAuth(stored.bedrock_auth) !== 'iam') params.api_key = ''
  } else if (v.apiKey.trim()) {
    params.api_key = v.apiKey.trim()
  } else if (deploymentKeyState(v, stored).remove) {
    params.api_key = ''
  }
  if (isBedrock && v.bedrockAuth !== toBedrockAuth(stored.bedrock_auth)) params.bedrock_auth = v.bedrockAuth
  if (isBedrock && (isIam ? v.bedrockRoleArn.trim() : '') !== (stored.bedrock_role_arn ?? '')) {
    params.bedrock_role_arn = isIam ? v.bedrockRoleArn.trim() : ''
  }
  if (isBedrock && normalizeBedrockRegion(v.region) !== (stored.region ?? '')) {
    params.region = normalizeBedrockRegion(v.region)
  }
  if (isBedrock && v.bedrockModelId.trim() !== (stored.bedrock_model_id ?? '')) {
    params.bedrock_model_id = v.bedrockModelId.trim()
  }
  if (isAzure && v.azureDeployment.trim() !== (stored.azure_deployment ?? '')) {
    params.azure_deployment = v.azureDeployment.trim()
  }
  if (isAzure && v.azureApiVersion.trim() !== (stored.azure_api_version ?? '')) {
    params.azure_api_version = v.azureApiVersion.trim()
  }
  if (!isNaN(weight) && weight !== stored.weight) params.weight = weight
  if (!isNaN(priority) && priority !== stored.priority) params.priority = priority
  const probe = nullableFlagPatch(v.functionalProbe, stored.functional_probe)
  if (probe !== undefined) params.functional_probe = probe
  if (params.api_key !== undefined) {
    Object.assign(params, endpointFields(v))
    // An emptied URL field keeps the stored one. For Bedrock it means the regional endpoint.
    if (!isBedrock && !params.base_url) params.base_url = stored.base_url
  }
  return params
}
