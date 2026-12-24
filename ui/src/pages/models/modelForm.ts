import type { CreateModelParams, ModelResponse, UpdateModelParams } from '../../hooks/useModels'
import { PATTERN_PROVIDERS_BLOCKED, isPatternName, validatePatternName } from '../../lib/modelPattern'
import {
  BEDROCK_API_KEY_ERROR,
  BEDROCK_CHAT_ONLY_ERROR,
  normalizeBedrockRegion,
  toBedrockAuth,
  validateBedrockEndpoint,
  validateBedrockRegion,
  validateRoleArn,
  type BedrockAuth,
} from './bedrock'
import { endpointFields, type DeploymentValues } from './deploymentForm'
import { keepKeyWithDestination, keyState } from './keyDestination'
import {
  PATTERN_PROVIDER_HINT,
  nullableFlagPatch,
  piiFilterFromResponse,
  piiFilterToParam,
  sameSet,
} from './options'

export type ModelMode = 'single' | 'loadbalanced'

/** The fields of the model form, as typed. */
export interface ModelFormValues {
  mode: ModelMode
  name: string
  type: string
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
  /** No field of their own: carried from a copied model into the create request. */
  gcpProject: string
  gcpLocation: string
  strategy: string
  maxRetries: string
  fallbackModelName: string
  aliases: string
  probeModel: string
  maxContextTokens: string
  inputPrice: string
  outputPrice: string
  cachedInputPrice: string
  cacheWritePrice: string
  timeout: string
  dropParams: string[]
  piiFilter: string
  functionalProbe: string
}

export type SetModelValue = <K extends keyof ModelFormValues>(field: K, value: ModelFormValues[K]) => void

export interface ModelErrors {
  name?: string
  type?: string
  provider?: string
  base_url?: string
  region?: string
  bedrock_model_id?: string
  bedrock_role_arn?: string
  api_key?: string
  deployments?: string
}

export type SectionId = 'general' | 'upstream' | 'deployments' | 'limits' | 'privacy' | 'health'

const ERROR_SECTION: Record<keyof ModelErrors, SectionId> = {
  name: 'general',
  type: 'general',
  provider: 'upstream',
  base_url: 'upstream',
  region: 'upstream',
  bedrock_model_id: 'upstream',
  bedrock_role_arn: 'upstream',
  api_key: 'upstream',
  deployments: 'deployments',
}

export function errorCounts(errors: ModelErrors): Partial<Record<SectionId, number>> {
  const counts: Partial<Record<SectionId, number>> = {}
  for (const key of Object.keys(errors) as (keyof ModelErrors)[]) {
    if (!errors[key]) continue
    const section = ERROR_SECTION[key]
    counts[section] = (counts[section] ?? 0) + 1
  }
  return counts
}

export function emptyModel(mode: ModelMode): ModelFormValues {
  return {
    mode,
    name: '',
    type: 'chat',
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
    strategy: 'round-robin',
    maxRetries: '',
    fallbackModelName: '',
    aliases: '',
    probeModel: '',
    maxContextTokens: '',
    inputPrice: '',
    outputPrice: '',
    cachedInputPrice: '',
    cacheWritePrice: '',
    timeout: '',
    dropParams: [],
    piiFilter: 'default',
    functionalProbe: 'default',
  }
}

/** A model routes over deployments when it has a strategy or deployments. */
export function isLoadBalanced(model: ModelResponse): boolean {
  return Boolean(model.strategy) || (model.deployments?.length ?? 0) > 0
}

const positive = (value: number | undefined): string => ((value ?? 0) > 0 ? String(value) : '')

/** Prefills the form from a stored model. The stored API key is never known. */
export function valuesFromModel(model: ModelResponse): ModelFormValues {
  return {
    mode: isLoadBalanced(model) ? 'loadbalanced' : 'single',
    name: model.name,
    type: model.type || 'chat',
    provider: model.provider,
    baseUrl: model.base_url,
    apiKey: '',
    removeKeyFor: '',
    refusedFor: '',
    changedUnder: '',
    azureDeployment: model.azure_deployment ?? '',
    azureApiVersion: model.azure_api_version ?? '',
    region: model.region ?? '',
    bedrockModelId: model.bedrock_model_id ?? '',
    bedrockAuth: toBedrockAuth(model.bedrock_auth),
    bedrockRoleArn: model.bedrock_role_arn ?? '',
    gcpProject: model.gcp_project ?? '',
    gcpLocation: model.gcp_location ?? '',
    strategy: model.strategy ?? '',
    maxRetries: positive(model.max_retries),
    fallbackModelName: model.fallback_model_name ?? '',
    aliases: (model.aliases ?? []).join(', '),
    probeModel: model.probe_model ?? '',
    maxContextTokens: positive(model.max_context_tokens),
    inputPrice: positive(model.input_price_per_1m),
    outputPrice: positive(model.output_price_per_1m),
    cachedInputPrice: positive(model.cached_input_price_per_1m),
    cacheWritePrice: positive(model.cache_write_price_per_1m),
    timeout: model.timeout ?? '',
    dropParams: model.drop_params ?? [],
    piiFilter: piiFilterFromResponse(model.pii_filter),
    functionalProbe: piiFilterFromResponse(model.functional_probe),
  }
}

/** Removes a user name and password written into a URL. */
function withoutCredentials(url: string): string {
  try {
    const parsed = new URL(url)
    if (!parsed.username && !parsed.password) return url
    // Cut from the text itself, so that nothing else of the address changes.
    return url.replace(/\/\/[^/?#]*@/, '//')
  } catch {
    return url
  }
}

/**
 * The create form for a copy of a model. Name and aliases must be unique and
 * stay empty, and no secret is carried over.
 */
export function duplicateValues(model: ModelResponse): ModelFormValues {
  const values = valuesFromModel(model)
  return {
    ...values,
    name: '',
    aliases: '',
    apiKey: '',
    baseUrl: withoutCredentials(values.baseUrl),
    strategy: values.strategy || 'round-robin',
    provider: values.provider || 'openai',
  }
}

export function duplicateDeployment(values: DeploymentValues): DeploymentValues {
  return { ...values, apiKey: '', baseUrl: withoutCredentials(values.baseUrl) }
}

function sameValue(a: unknown, b: unknown): boolean {
  return Array.isArray(a) && Array.isArray(b) ? sameSet(a, b) : a === b
}

export function sameModelValues(a: ModelFormValues, b: ModelFormValues): boolean {
  return (Object.keys(a) as (keyof ModelFormValues)[]).every((key) => sameValue(a[key], b[key]))
}

/** Takes over fresh server values for every field the user has not changed. */
export function mergeValues<T extends object>(draft: T, before: T, after: T): T {
  const merged: T = { ...draft }
  const take = <K extends keyof T>(key: K) => {
    if (sameValue(draft[key], before[key])) merged[key] = after[key]
  }
  for (const key of Object.keys(draft) as (keyof T)[]) take(key)
  return merged
}

/** The fields of a single endpoint, which a load-balanced model does not show. */
const UPSTREAM_FIELDS = [
  'provider',
  'baseUrl',
  'apiKey',
  'removeKeyFor',
  'refusedFor',
  'changedUnder',
  'azureDeployment',
  'azureApiVersion',
  'region',
  'bedrockModelId',
  'bedrockAuth',
  'bedrockRoleArn',
  'gcpProject',
  'gcpLocation',
] as const

/** The draft of a stored model after fresh server data has arrived. */
export function refreshValues(
  draft: ModelFormValues,
  before: ModelResponse,
  after: ModelResponse,
): ModelFormValues {
  const fresh = valuesFromModel(after)
  const merged = mergeValues(draft, valuesFromModel(before), fresh)
  if (isLoadBalanced(before) === isLoadBalanced(after)) return keepKeyWithDestination(draft, merged)
  // What was typed for an endpoint that the form no longer has must not be sent.
  const upstream = Object.fromEntries(UPSTREAM_FIELDS.map((field) => [field, fresh[field]]))
  return { ...merged, ...upstream }
}

/** An existing exact name that merely contains '*' stays exact until it is renamed. */
export function isPatternEntry(name: string, stored?: ModelResponse): boolean {
  const trimmed = name.trim()
  if (!isPatternName(trimmed)) return false
  return stored === undefined || !!stored.is_pattern || trimmed !== stored.name
}

/** An unchanged existing exact name that contains '*' is never rejected. */
function keepsLegacyName(name: string, stored?: ModelResponse): boolean {
  return stored !== undefined && !stored.is_pattern && name.trim() === stored.name
}

/** The name error shown while typing, before any save attempt. */
export function liveNameError(name: string, stored?: ModelResponse): string | undefined {
  if (!name.includes('*') || keepsLegacyName(name, stored)) return undefined
  return validatePatternName(name.trim()) ?? undefined
}

export function validateCreate(v: ModelFormValues, deployments: DeploymentValues[]): ModelErrors {
  const next: ModelErrors = {}
  const isPattern = isPatternName(v.name.trim())

  if (!v.name.trim()) {
    next.name = 'Name is required'
  } else {
    const patternError = validatePatternName(v.name.trim())
    if (patternError) next.name = patternError
  }

  if (v.mode === 'single') {
    if (!v.provider) next.provider = 'Provider is required'
    if (isPattern && PATTERN_PROVIDERS_BLOCKED.includes(v.provider)) next.provider = PATTERN_PROVIDER_HINT
    if (v.provider !== 'bedrock') {
      if (!v.baseUrl.trim()) next.base_url = 'Base URL is required'
      return next
    }
    if (v.type !== 'chat') next.type = BEDROCK_CHAT_ONLY_ERROR
    const regionError = validateBedrockRegion(v.region)
    if (regionError) next.region = regionError
    if (!v.bedrockModelId.trim()) next.bedrock_model_id = 'Bedrock model ID is required'
    const arnError = validateRoleArn(v.bedrockAuth, v.bedrockRoleArn)
    if (arnError) next.bedrock_role_arn = arnError
    if (v.bedrockAuth === 'api_key' && !v.apiKey.trim()) next.api_key = BEDROCK_API_KEY_ERROR
    const endpointError = validateBedrockEndpoint(v.bedrockAuth, v.region, v.baseUrl)
    if (endpointError) next.base_url = endpointError
    return next
  }

  if (deployments.length === 0) next.deployments = 'At least one deployment is required'
  if (deployments.some((d) => d.provider === 'bedrock' && d.bedrockAuth === 'api_key' && !d.apiKey.trim())) {
    next.deployments = 'Every Bedrock deployment using API key authentication needs an API key'
  }
  // Re-check at submit time: guards against future code paths that change the list without validating it.
  const badEndpoint = deployments.find(
    (d) => d.provider === 'bedrock' && validateBedrockEndpoint(d.bedrockAuth, d.region, d.baseUrl),
  )
  if (badEndpoint) {
    next.deployments = `Deployment "${badEndpoint.name}": ${validateBedrockEndpoint(badEndpoint.bedrockAuth, badEndpoint.region, badEndpoint.baseUrl)}`
  }
  if (v.type !== 'chat' && deployments.some((d) => d.provider === 'bedrock')) {
    next.type = BEDROCK_CHAT_ONLY_ERROR
  }
  // The server rejects these after the model exists, which would mean a rollback.
  if (isPattern) {
    if (deployments.some((d) => PATTERN_PROVIDERS_BLOCKED.includes(d.provider))) {
      next.deployments = PATTERN_PROVIDER_HINT
    } else if (deployments.some((d) => d.provider !== deployments[0].provider)) {
      next.deployments = 'All deployments of a pattern entry must use the same provider'
    }
  }
  return next
}

export function validateEdit(v: ModelFormValues, stored: ModelResponse): ModelErrors {
  const single = !isLoadBalanced(stored)
  const isPattern = isPatternEntry(v.name, stored)

  if (!v.name.trim()) return { name: 'Name is required' }
  const patternNameError = keepsLegacyName(v.name, stored) ? null : validatePatternName(v.name.trim())
  if (patternNameError) return { name: patternNameError }
  if (single && isPattern && PATTERN_PROVIDERS_BLOCKED.includes(v.provider)) {
    return { provider: PATTERN_PROVIDER_HINT }
  }

  const next: ModelErrors = {}
  if (!single || v.provider !== 'bedrock') return next
  if (v.type !== 'chat') next.type = BEDROCK_CHAT_ONLY_ERROR
  const regionError = validateBedrockRegion(v.region)
  if (regionError) next.region = regionError
  if (!v.bedrockModelId.trim()) next.bedrock_model_id = 'Bedrock model ID is required'
  const arnError = validateRoleArn(v.bedrockAuth, v.bedrockRoleArn)
  if (arnError) next.bedrock_role_arn = arnError
  // A key of another provider or auth mode is no Bedrock key.
  const hasBedrockKey =
    stored.has_api_key && stored.provider === 'bedrock' && toBedrockAuth(stored.bedrock_auth) === 'api_key'
  if (v.bedrockAuth === 'api_key' && !hasBedrockKey && !v.apiKey.trim()) {
    next.api_key = BEDROCK_API_KEY_ERROR
  }
  const endpointError = validateBedrockEndpoint(v.bedrockAuth, v.region, v.baseUrl)
  if (endpointError) next.base_url = endpointError
  return next
}

type NumberParam =
  | 'max_context_tokens'
  | 'input_price_per_1m'
  | 'output_price_per_1m'
  | 'cached_input_price_per_1m'
  | 'cache_write_price_per_1m'
  | 'max_retries'

export function buildCreateParams(v: ModelFormValues, allowFallback: boolean): CreateModelParams {
  const single = v.mode === 'single'
  const isPattern = isPatternName(v.name.trim())
  const isBedrock = v.provider === 'bedrock'
  const isIam = isBedrock && v.bedrockAuth === 'iam'
  const aliases = isPattern ? [] : v.aliases.split(',').map((a) => a.trim()).filter(Boolean)

  const params: CreateModelParams = { name: v.name.trim(), type: v.type }
  const setNumber = (key: NumberParam, text: string, parse: (s: string) => number) => {
    if (!text.trim()) return
    const parsed = parse(text)
    if (!isNaN(parsed)) params[key] = parsed
  }
  const integer = (s: string) => parseInt(s, 10)

  if (single) {
    params.provider = v.provider
    if (v.baseUrl.trim()) params.base_url = v.baseUrl.trim()
    if (!isIam && v.apiKey.trim()) params.api_key = v.apiKey.trim()
  } else {
    params.strategy = v.strategy
    setNumber('max_retries', v.maxRetries, integer)
  }
  if (allowFallback && v.fallbackModelName) params.fallback_model_name = v.fallbackModelName
  setNumber('max_context_tokens', v.maxContextTokens, integer)
  setNumber('input_price_per_1m', v.inputPrice, parseFloat)
  setNumber('output_price_per_1m', v.outputPrice, parseFloat)
  setNumber('cached_input_price_per_1m', v.cachedInputPrice, parseFloat)
  setNumber('cache_write_price_per_1m', v.cacheWritePrice, parseFloat)
  if (single && v.provider === 'azure') {
    if (v.azureDeployment.trim()) params.azure_deployment = v.azureDeployment.trim()
    if (v.azureApiVersion.trim()) params.azure_api_version = v.azureApiVersion.trim()
  }
  if (single && v.provider === 'vertex') {
    if (v.gcpProject) params.gcp_project = v.gcpProject
    if (v.gcpLocation) params.gcp_location = v.gcpLocation
  }
  if (single && isBedrock) {
    params.region = normalizeBedrockRegion(v.region)
    params.bedrock_model_id = v.bedrockModelId.trim()
    params.bedrock_auth = v.bedrockAuth
    if (isIam && v.bedrockRoleArn.trim()) params.bedrock_role_arn = v.bedrockRoleArn.trim()
  }
  if (v.timeout.trim()) params.timeout = v.timeout.trim()
  if (v.dropParams.length > 0) params.drop_params = v.dropParams
  if (aliases.length > 0) params.aliases = aliases
  if (isPattern) params.match_prefix = true
  if (isPattern && v.probeModel.trim()) params.probe_model = v.probeModel.trim()
  const piiFilter = piiFilterToParam(v.piiFilter)
  if (piiFilter !== undefined) params.pii_filter = piiFilter
  const functionalProbe = piiFilterToParam(v.functionalProbe)
  if (functionalProbe !== undefined) params.functional_probe = functionalProbe
  return params
}

/** The changed fields of a stored model. */
export function buildPatch(v: ModelFormValues, model: ModelResponse): UpdateModelParams {
  const isAzure = v.provider === 'azure'
  const isBedrock = v.provider === 'bedrock'
  const isIam = isBedrock && v.bedrockAuth === 'iam'
  const isPattern = isPatternEntry(v.name, model)
  const params: UpdateModelParams = {}

  if (v.name.trim() !== model.name) params.name = v.name.trim()
  if (v.provider !== model.provider) params.provider = v.provider
  if (v.type !== (model.type || 'chat')) params.type = v.type
  if (v.baseUrl.trim() !== (model.base_url ?? '').trim()) params.base_url = v.baseUrl.trim()
  if (isIam) {
    if (toBedrockAuth(model.bedrock_auth) !== 'iam') params.api_key = ''
  } else if (v.apiKey.trim()) {
    params.api_key = v.apiKey.trim()
  } else if (!isLoadBalanced(model) && keyState(v, model).remove) {
    params.api_key = ''
  }

  // An emptied number clears the stored value with 0.
  const setNumber = (key: NumberParam, text: string, stored: number, parse: (s: string) => number) => {
    if (text.trim()) {
      const parsed = parse(text)
      if (!isNaN(parsed) && parsed !== stored) params[key] = parsed
    } else if (stored > 0) {
      params[key] = 0
    }
  }
  const integer = (s: string) => parseInt(s, 10)
  setNumber('max_context_tokens', v.maxContextTokens, model.max_context_tokens, integer)
  setNumber('input_price_per_1m', v.inputPrice, model.input_price_per_1m, parseFloat)
  setNumber('output_price_per_1m', v.outputPrice, model.output_price_per_1m, parseFloat)
  setNumber('cached_input_price_per_1m', v.cachedInputPrice, model.cached_input_price_per_1m ?? 0, parseFloat)
  setNumber('cache_write_price_per_1m', v.cacheWritePrice, model.cache_write_price_per_1m ?? 0, parseFloat)

  if (isBedrock) {
    if (normalizeBedrockRegion(v.region) !== (model.region ?? '')) params.region = normalizeBedrockRegion(v.region)
    if (v.bedrockModelId.trim() !== (model.bedrock_model_id ?? '')) {
      params.bedrock_model_id = v.bedrockModelId.trim()
    }
    if (v.bedrockAuth !== toBedrockAuth(model.bedrock_auth)) params.bedrock_auth = v.bedrockAuth
    if ((isIam ? v.bedrockRoleArn.trim() : '') !== (model.bedrock_role_arn ?? '')) {
      params.bedrock_role_arn = isIam ? v.bedrockRoleArn.trim() : ''
    }
  }

  if (isAzure) {
    if (v.azureDeployment.trim() !== (model.azure_deployment ?? '')) {
      params.azure_deployment = v.azureDeployment.trim()
    }
    if (v.azureApiVersion.trim() !== (model.azure_api_version ?? '')) {
      params.azure_api_version = v.azureApiVersion.trim()
    }
  }

  const timeout = v.timeout.trim()
  // The empty string clears the timeout.
  if (timeout !== (model.timeout ?? '')) params.timeout = timeout

  if (!sameSet(v.dropParams, model.drop_params ?? [])) params.drop_params = v.dropParams

  if (!isPattern) {
    const aliases = v.aliases.split(',').map((a) => a.trim()).filter(Boolean)
    if (JSON.stringify([...aliases].sort()) !== JSON.stringify([...(model.aliases ?? [])].sort())) {
      params.aliases = aliases
    }
  }
  if (isPattern && (model.aliases ?? []).length > 0) params.aliases = []
  if (isPattern !== !!model.is_pattern) params.match_prefix = isPattern
  if (isPattern && v.probeModel.trim() !== (model.probe_model ?? '')) params.probe_model = v.probeModel.trim()
  if (!isPattern && (model.probe_model ?? '') !== '') params.probe_model = ''

  // The empty string clears the fallback.
  if (v.fallbackModelName !== (model.fallback_model_name ?? '')) {
    params.fallback_model_name = v.fallbackModelName || ''
  }

  if (isLoadBalanced(model)) {
    if (v.strategy !== (model.strategy ?? '')) params.strategy = v.strategy
    setNumber('max_retries', v.maxRetries, model.max_retries ?? 0, integer)
  }

  const piiFilter = nullableFlagPatch(v.piiFilter, model.pii_filter)
  if (piiFilter !== undefined) params.pii_filter = piiFilter
  const functionalProbe = nullableFlagPatch(v.functionalProbe, model.functional_probe)
  if (functionalProbe !== undefined) params.functional_probe = functionalProbe
  return params
}

/** What a save sends: the changes, and with a new or removed key the endpoint the form shows. */
export function buildSave(v: ModelFormValues, model: ModelResponse): UpdateModelParams {
  const params = buildPatch(v, model)
  return params.api_key !== undefined ? { ...params, ...endpointFields(v) } : params
}
