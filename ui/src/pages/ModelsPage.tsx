import React, { useState, useMemo, useRef } from 'react'
import { PageHeader } from '../components/ui/PageHeader'
import { Table } from '../components/ui/Table'
import type { Column } from '../components/ui/Table'
import { Dialog, ConfirmDialog } from '../components/ui/Dialog'
import { Badge } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Input } from '../components/ui/Input'
import { Select } from '../components/ui/Select'
import type { SelectOption } from '../components/ui/Select'
import { Toggle } from '../components/ui/Toggle'
import { StatCard } from '../components/ui/StatCard'
import TabSwitcher from '../components/ui/TabSwitcher'
import {
  useModels,
  useCreateModel,
  useUpdateModel,
  useDeleteModel,
  useToggleModel,
  useCreateDeployment,
  useUpdateDeployment,
  useDeleteDeployment,
} from '../hooks/useModels'
import type { ModelResponse, DeploymentResponse, CreateModelParams, UpdateModelParams } from '../hooks/useModels'
import { useModelHealth } from '../hooks/useModelHealth'
import type { ModelHealthInfo } from '../hooks/useModelHealth'
import { useToast } from '../hooks/useToast'
import { useLicense } from '../hooks/useLicense'
import { providerBadgeVariant, isKnownProvider } from '../lib/providers'
import type { ProviderKey } from '../lib/providers'
import { ModelIdSearch } from '../components/features/ModelIdSearch'
import { PriceListHint } from '../components/features/PriceListHint'
import { PriceReviewDialog } from '../components/features/PriceReviewDialog'
import { Banner } from '../components/ui/Banner'
import { useMe } from '../hooks/useMe'
import { PatternBadge } from '../components/ui/PatternBadge'
import {
  PATTERN_PROVIDERS_BLOCKED,
  isPatternName,
  patternPrefix,
  validatePatternName,
} from '../lib/modelPattern'
import { usePriceSuggestions, usePricingCatalogInfo } from '../hooks/usePricing'
import apiClient from '../api/client'
import { cn } from '../lib/utils'

// ---------------------------------------------------------------------------
// Module-level constants
// ---------------------------------------------------------------------------

const providerLabels: Record<ProviderKey, string> = {
  openai: 'OpenAI',
  anthropic: 'Anthropic',
  azure: 'Azure',
  bedrock: 'AWS Bedrock',
  vllm: 'vLLM',
  ollama: 'Ollama',
  custom: 'Custom',
}

const PROVIDER_OPTIONS = [
  { value: 'openai', label: 'OpenAI' },
  { value: 'anthropic', label: 'Anthropic' },
  { value: 'azure', label: 'Azure' },
  { value: 'bedrock', label: 'AWS Bedrock' },
  { value: 'vllm', label: 'vLLM' },
  { value: 'ollama', label: 'Ollama' },
  { value: 'custom', label: 'Custom' },
]

function providerOptionsFor(pattern: boolean): SelectOption[] {
  return PROVIDER_OPTIONS.map((o) => ({
    ...o,
    disabled: pattern && PATTERN_PROVIDERS_BLOCKED.includes(o.value),
  }))
}

const PATTERN_PROVIDER_HINT =
  'Pattern entries are not available for Azure and AWS Bedrock, which map to a fixed deployment or model id.'

function patternHelp(name: string): string {
  return `Matches any model id starting with '${patternPrefix(name)}'. The requested id is sent to the provider.`
}

interface ProbeModelFieldProps {
  value: string
  onChange: (v: string) => void
  disabled?: boolean
}

function ProbeModelField({ value, onChange, disabled }: ProbeModelFieldProps) {
  return (
    <Input
      label="Probe model"
      value={value}
      onChange={(e) => onChange(e.target.value)}
      placeholder="e.g. claude-haiku-4-5"
      description="Optional. A concrete model id used for health probes of this pattern entry."
      disabled={disabled}
    />
  )
}

const MODEL_TYPE_OPTIONS = [
  { value: 'chat', label: 'Chat' },
  { value: 'embedding', label: 'Embedding' },
  { value: 'reranking', label: 'Reranking' },
  { value: 'completion', label: 'Completion' },
  { value: 'image', label: 'Image Generation' },
  { value: 'audio_transcription', label: 'Audio Transcription' },
  { value: 'tts', label: 'Text to Speech' },
]

const STRATEGY_OPTIONS = [
  { value: 'round-robin', label: 'Round Robin' },
  { value: 'least-latency', label: 'Least Latency' },
  { value: 'weighted', label: 'Weighted' },
  { value: 'priority', label: 'Priority' },
]

// Tri-state: 'default' maps to undefined (omit from request), 'true' / 'false' map to boolean.
const DROP_PARAM_OPTIONS = [
  'temperature',
  'top_p',
  'top_k',
  'frequency_penalty',
  'presence_penalty',
  'seed',
  'stop',
  'logit_bias',
  'logprobs',
  'top_logprobs',
  'n',
  'parallel_tool_calls',
] as const

interface DropParamsFieldProps {
  value: string[]
  onChange: (next: string[]) => void
  disabled?: boolean
}

/** Multi-select of request parameters to strip before forwarding upstream. */
function DropParamsField({ value, onChange, disabled }: DropParamsFieldProps) {
  const toggle = (param: string) => {
    onChange(value.includes(param) ? value.filter((p) => p !== param) : [...value, param])
  }
  return (
    <div>
      <span className="block text-sm font-medium text-text-secondary mb-1.5">Drop parameters</span>
      <div className="flex flex-wrap gap-2" role="group" aria-label="Drop parameters">
        {DROP_PARAM_OPTIONS.map((param) => {
          const selected = value.includes(param)
          return (
            <button
              key={param}
              type="button"
              aria-pressed={selected}
              disabled={disabled}
              onClick={() => toggle(param)}
              className={cn(
                'px-2.5 py-1 rounded-full text-xs font-mono border transition-colors disabled:opacity-50',
                selected
                  ? 'bg-accent/20 border-accent text-text-primary'
                  : 'bg-bg-tertiary border-border text-text-secondary hover:border-accent/50',
              )}
            >
              {param}
            </button>
          )
        })}
      </div>
      <p className="text-xs text-text-tertiary mt-1.5">
        Removed from requests before forwarding. Claude 5.5 models: temperature, top_p, top_k.
      </p>
    </div>
  )
}

function sameSet(a: string[], b: string[]): boolean {
  return a.length === b.length && [...a].sort().join(',') === [...b].sort().join(',')
}

const PII_FILTER_OPTIONS = [
  {
    value: 'default',
    label: 'Default (network-based)',
    description: 'Private endpoints pass through; for public endpoints, detected PII is replaced by pseudonyms.',
  },
  {
    value: 'true',
    label: 'Always filter',
    description: 'Detected PII is replaced by pseudonyms in every request to this model.',
  },
  {
    value: 'false',
    label: 'Never (trusted endpoint)',
    description: 'PII is sent unchanged. Use only for private, trusted endpoints.',
  },
]

/** Converts the PII filter Select string value back to the API boolean. */
function piiFilterToParam(value: string): boolean | undefined {
  if (value === 'true') return true
  if (value === 'false') return false
  return undefined
}

/** Converts an API boolean (or undefined/null) to the Select string value. */
function piiFilterFromResponse(value: boolean | undefined | null): string {
  if (value === true) return 'true'
  if (value === false) return 'false'
  return 'default'
}

const FUNCTIONAL_PROBE_ON_OFF = [
  {
    value: 'true',
    label: 'On',
    description: 'Probed with a real request whenever functional probes run globally.',
  },
  {
    value: 'false',
    label: 'Off',
    description: 'Never sent a functional probe; the functional status shows as not checked.',
  },
]

const FUNCTIONAL_PROBE_OPTIONS = [
  {
    value: 'default',
    label: 'Default (follow global setting)',
    description: 'Probed only when functional health probes are enabled globally.',
  },
  ...FUNCTIONAL_PROBE_ON_OFF,
]

const FUNCTIONAL_PROBE_DEPLOYMENT_OPTIONS = [
  {
    value: 'default',
    label: 'Default (follow model setting)',
    description: "Follows the model's setting, or the global setting if the model has none.",
  },
  ...FUNCTIONAL_PROBE_ON_OFF,
]

const FUNCTIONAL_PROBE_HELP =
  'Functional probes send real requests to the upstream, which are billed by paid providers. Turn them off for paid models. The global health check setting stays the master switch.'

/** Computes the functional_probe patch value for an update: undefined when unchanged, null to clear. */
function functionalProbePatch(
  selected: string,
  current: boolean | null | undefined,
): boolean | null | undefined {
  const next = piiFilterToParam(selected)
  if (next === (current ?? undefined)) return undefined
  return next ?? null
}

interface FunctionalProbeFieldProps {
  value: string
  onChange: (value: string) => void
  disabled?: boolean
  /** Deployment rows inherit from the model, so their Default label differs. */
  deployment?: boolean
}

/** Select for the tri-state functional health probe setting of a model or deployment. */
function FunctionalProbeField({ value, onChange, disabled, deployment }: FunctionalProbeFieldProps) {
  return (
    <div>
      <Select
        label="Functional health probe"
        options={deployment ? FUNCTIONAL_PROBE_DEPLOYMENT_OPTIONS : FUNCTIONAL_PROBE_OPTIONS}
        value={value}
        onChange={onChange}
        disabled={disabled}
      />
      <p className="text-xs text-text-tertiary mt-1">{FUNCTIONAL_PROBE_HELP}</p>
    </div>
  )
}

const typeLabels: Record<string, string> = {
  chat: 'Chat',
  embedding: 'Embedding',
  reranking: 'Reranking',
  completion: 'Completion',
  image: 'Image',
  audio_transcription: 'Audio',
  tts: 'TTS',
}

const typeBadgeVariant: Record<string, 'default' | 'info' | 'muted' | 'success' | 'warning'> = {
  chat: 'default',
  embedding: 'info',
  reranking: 'info',
  completion: 'muted',
  image: 'success',
  audio_transcription: 'warning',
  tts: 'warning',
}

const BASE_URL_PLACEHOLDERS: Record<string, string> = {
  openai: 'https://api.openai.com/v1',
  anthropic: 'https://api.anthropic.com',
  azure: 'https://<resource>.openai.azure.com',
  bedrock: 'Optional - defaults to https://bedrock-runtime.<region>.amazonaws.com',
  vllm: 'http://localhost:8000/v1',
  ollama: 'http://localhost:11434/v1',
  custom: 'https://your-endpoint/v1',
}

// ---------------------------------------------------------------------------
// Icons
// ---------------------------------------------------------------------------

function IconLayers() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M12 2 2 7l10 5 10-5-10-5z" />
      <path d="M2 17l10 5 10-5" />
      <path d="M2 12l10 5 10-5" />
    </svg>
  )
}

function IconActivity() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <polyline points="22 12 18 12 15 21 9 3 6 12 2 12" />
    </svg>
  )
}

function IconPauseCircle() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="12" cy="12" r="10" />
      <line x1="10" y1="15" x2="10" y2="9" />
      <line x1="14" y1="15" x2="14" y2="9" />
    </svg>
  )
}

function IconPencil() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M11 4H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7" />
      <path d="M18.5 2.5a2.121 2.121 0 0 1 3 3L12 15l-4 1 1-4 9.5-9.5z" />
    </svg>
  )
}

function IconTrash() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <polyline points="3 6 5 6 21 6" />
      <path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6" />
      <path d="M10 11v6" />
      <path d="M14 11v6" />
      <path d="M9 6V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2" />
    </svg>
  )
}

// ---------------------------------------------------------------------------
// HealthBadge
// ---------------------------------------------------------------------------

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

function HealthBadge({ info }: HealthBadgeProps) {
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

type BedrockAuth = 'api_key' | 'iam'

const BEDROCK_AUTH_OPTIONS: SelectOption[] = [
  { value: 'api_key', label: 'API key' },
  { value: 'iam', label: 'IAM role (AWS credential chain)' },
]

const BEDROCK_ROLE_ARN_PATTERN = /^arn:aws[a-z-]*:iam::\d{12}:role\/[\w+=,.@/-]+$/
const BEDROCK_ROLE_ARN_ERROR = 'Role ARN must look like arn:aws:iam::123456789012:role/name'

function toBedrockAuth(value: string | undefined): BedrockAuth {
  return value === 'iam' ? 'iam' : 'api_key'
}

function validateRoleArn(auth: BedrockAuth, roleArn: string): string | undefined {
  const trimmed = roleArn.trim()
  if (auth !== 'iam' || !trimmed) return undefined
  return BEDROCK_ROLE_ARN_PATTERN.test(trimmed) ? undefined : BEDROCK_ROLE_ARN_ERROR
}

const BEDROCK_IAM_ENDPOINT_ERROR =
  'In IAM mode the endpoint must be the Bedrock Runtime endpoint of the selected region (standard, FIPS, dual-stack or VPC endpoint)'
const BEDROCK_ENDPOINT_QUERY_ERROR = 'Endpoint must not contain a query or fragment'
const BEDROCK_ENDPOINT_SCHEME_ERROR = 'Endpoint must begin with https:// (or http:// with API key authentication)'
const BEDROCK_ENDPOINT_CHARS_ERROR = 'Endpoint must not contain whitespace, control characters or malformed percent-escapes'
const BEDROCK_REGION_REQUIRED_ERROR = 'AWS region is required'
const BEDROCK_REGION_INVALID_ERROR = 'AWS region is not valid (e.g. eu-central-1)'

// Mirrors bedrockRegionRe in internal/provider/bedrock.go.
const BEDROCK_REGION_PATTERN = /^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$/
// Mirrors bedrockVPCEndpointRe in internal/provider/bedrock.go.
const BEDROCK_VPC_ENDPOINT_PATTERN = /^vpce-[a-z0-9]+(-[a-z0-9]+)*$/

function normalizeBedrockRegion(region: string): string {
  return region.trim().toLowerCase()
}

function validateBedrockRegion(region: string): string | undefined {
  const normalized = normalizeBedrockRegion(region)
  if (!normalized) return BEDROCK_REGION_REQUIRED_ERROR
  return BEDROCK_REGION_PATTERN.test(normalized) ? undefined : BEDROCK_REGION_INVALID_ERROR
}

function isBedrockRuntimeHost(host: string, region: string): boolean {
  const direct = [
    `bedrock-runtime.${region}.amazonaws.com`,
    `bedrock-runtime-fips.${region}.amazonaws.com`,
    `bedrock-runtime.${region}.amazonaws.com.cn`,
    `bedrock-runtime.${region}.api.aws`,
    `bedrock-runtime-fips.${region}.api.aws`,
  ]
  if (direct.includes(host)) return true
  const suffixes = [
    `.bedrock-runtime.${region}.vpce.amazonaws.com`,
    `.bedrock-runtime-fips.${region}.vpce.amazonaws.com`,
    `.bedrock-runtime.${region}.vpce.amazonaws.com.cn`,
    `.bedrock-runtime-fips.${region}.vpce.amazonaws.com.cn`,
  ]
  return suffixes.some(
    (suffix) => host.endsWith(suffix) && BEDROCK_VPC_ENDPOINT_PATTERN.test(host.slice(0, host.length - suffix.length)),
  )
}

// eslint-disable-next-line no-control-regex
const BEDROCK_URL_FORBIDDEN_CHARS = /[\s\u0000-\u001f\u007f]/
const BEDROCK_URL_BAD_PERCENT = /%(?![0-9a-fA-F]{2})/

function validateBedrockEndpoint(auth: BedrockAuth, region: string, baseUrl: string): string | undefined {
  const url = baseUrl.trim()
  if (!url) return undefined
  if (BEDROCK_URL_FORBIDDEN_CHARS.test(url) || BEDROCK_URL_BAD_PERCENT.test(url)) return BEDROCK_ENDPOINT_CHARS_ERROR
  // The server parses the scheme case-insensitively; lower-case only the scheme for the checks below.
  const checked = url.replace(/^[A-Za-z][A-Za-z0-9+.-]*:\/\//, (scheme) => scheme.toLowerCase())
  if (!checked.startsWith('https://') && !(auth !== 'iam' && checked.startsWith('http://'))) {
    return auth === 'iam' ? BEDROCK_IAM_ENDPOINT_ERROR : BEDROCK_ENDPOINT_SCHEME_ERROR
  }
  if (checked.includes('?') || checked.includes('#')) return BEDROCK_ENDPOINT_QUERY_ERROR
  if (auth !== 'iam') return undefined
  const trimmedRegion = normalizeBedrockRegion(region)
  if (!trimmedRegion) return undefined
  const match = /^https:\/\/([^/]*)/.exec(checked)
  if (!match) return BEDROCK_IAM_ENDPOINT_ERROR
  const authority = match[1]
  if (authority.includes('@')) return BEDROCK_IAM_ENDPOINT_ERROR
  const colon = authority.lastIndexOf(':')
  let host = authority
  if (colon !== -1) {
    if (authority.slice(colon + 1) !== '443') return BEDROCK_IAM_ENDPOINT_ERROR
    host = authority.slice(0, colon)
  }
  host = host.toLowerCase()
  if (host.endsWith('.')) host = host.slice(0, -1)
  return isBedrockRuntimeHost(host, trimmedRegion) ? undefined : BEDROCK_IAM_ENDPOINT_ERROR
}

const BEDROCK_API_KEY_ERROR = 'API key is required when authentication is set to API key'

interface BedrockFieldsProps {
  region: string
  bedrockModelId: string
  auth: BedrockAuth
  roleArn: string
  onRegionChange: (value: string) => void
  onBedrockModelIdChange: (value: string) => void
  onAuthChange: (value: BedrockAuth) => void
  onRoleArnChange: (value: string) => void
  regionError?: string
  bedrockModelIdError?: string
  roleArnError?: string
  disabled?: boolean
}

function BedrockFields({
  region,
  bedrockModelId,
  auth,
  roleArn,
  onRegionChange,
  onBedrockModelIdChange,
  onAuthChange,
  onRoleArnChange,
  regionError,
  bedrockModelIdError,
  roleArnError,
  disabled,
}: BedrockFieldsProps) {
  return (
    <>
      <Input
        label="AWS Region"
        value={region}
        onChange={(e) => onRegionChange(e.target.value)}
        placeholder="eu-central-1"
        error={regionError}
        disabled={disabled}
      />
      <Input
        label="Bedrock Model ID"
        value={bedrockModelId}
        onChange={(e) => onBedrockModelIdChange(e.target.value)}
        placeholder="eu.anthropic.claude-sonnet-4-5-20250929-v1:0"
        error={bedrockModelIdError}
        disabled={disabled}
      />
      <Select
        label="Authentication"
        options={BEDROCK_AUTH_OPTIONS}
        value={auth}
        onChange={(v) => onAuthChange(toBedrockAuth(v))}
        disabled={disabled}
      />
      {auth === 'iam' && (
        <Input
          label="Role ARN (optional)"
          value={roleArn}
          onChange={(e) => onRoleArnChange(e.target.value)}
          placeholder="arn:aws:iam::123456789012:role/voidllm-bedrock"
          description="Leave empty to use the credentials of the VoidLLM process: environment, profile, IRSA or instance role."
          error={roleArnError}
          disabled={disabled}
        />
      )}
    </>
  )
}

const BEDROCK_CHAT_ONLY_ERROR = 'Bedrock supports chat models only'

// ---------------------------------------------------------------------------
// DeploymentDialog
// ---------------------------------------------------------------------------

interface DeploymentDialogProps {
  modelId: string
  deployment: DeploymentResponse | null
  onClose: () => void
}

interface DeploymentFormErrors {
  name?: string
  provider?: string
  base_url?: string
  region?: string
  bedrock_model_id?: string
  bedrock_role_arn?: string
  api_key?: string
}

function DeploymentDialog({ modelId, deployment, onClose }: DeploymentDialogProps) {
  const isEdit = deployment !== null

  const [name, setName] = useState(deployment?.name ?? '')
  const [provider, setProvider] = useState(deployment?.provider ?? 'openai')
  const [baseUrl, setBaseUrl] = useState(deployment?.base_url ?? '')
  const [apiKey, setApiKey] = useState('')
  const [azureDeployment, setAzureDeployment] = useState(deployment?.azure_deployment ?? '')
  const [azureApiVersion, setAzureApiVersion] = useState(deployment?.azure_api_version ?? '')
  const [region, setRegion] = useState(deployment?.region ?? '')
  const [bedrockModelId, setBedrockModelId] = useState(deployment?.bedrock_model_id ?? '')
  const [bedrockAuth, setBedrockAuth] = useState<BedrockAuth>(toBedrockAuth(deployment?.bedrock_auth))
  const [bedrockRoleArn, setBedrockRoleArn] = useState(deployment?.bedrock_role_arn ?? '')
  const [weight, setWeight] = useState(String(deployment?.weight ?? 1))
  const [priority, setPriority] = useState(String(deployment?.priority ?? 0))
  const [functionalProbe, setFunctionalProbe] = useState(() => piiFilterFromResponse(deployment?.functional_probe))
  const [errors, setErrors] = useState<DeploymentFormErrors>({})

  const createDeployment = useCreateDeployment()
  const updateDeployment = useUpdateDeployment()
  const { toast } = useToast()

  const isPending = createDeployment.isPending || updateDeployment.isPending
  const isAzure = provider === 'azure'
  const isBedrock = provider === 'bedrock'
  const isIam = isBedrock && bedrockAuth === 'iam'

  function handleClose() {
    setName('')
    setProvider('openai')
    setBaseUrl('')
    setApiKey('')
    setAzureDeployment('')
    setAzureApiVersion('')
    setRegion('')
    setBedrockModelId('')
    setBedrockAuth('api_key')
    setBedrockRoleArn('')
    setWeight('1')
    setPriority('0')
    setFunctionalProbe('default')
    setErrors({})
    onClose()
  }

  function validate(): boolean {
    const next: DeploymentFormErrors = {}
    if (!name.trim()) next.name = 'Name is required'
    if (!provider) next.provider = 'Provider is required'
    if (!isEdit && !isBedrock && !baseUrl.trim()) next.base_url = 'Base URL is required'
    if (isBedrock) {
      const regionError = validateBedrockRegion(region)
      if (regionError) next.region = regionError
    }
    if (isBedrock && !bedrockModelId.trim()) next.bedrock_model_id = 'Bedrock model ID is required'
    if (isBedrock) {
      const arnError = validateRoleArn(bedrockAuth, bedrockRoleArn)
      if (arnError) next.bedrock_role_arn = arnError
      const keyRequired =
        bedrockAuth === 'api_key' && (!isEdit || toBedrockAuth(deployment.bedrock_auth) === 'iam')
      if (keyRequired && !apiKey.trim()) next.api_key = BEDROCK_API_KEY_ERROR
      const endpointError = validateBedrockEndpoint(bedrockAuth, region, baseUrl)
      if (endpointError) next.base_url = endpointError
    }
    setErrors(next)
    return Object.keys(next).length === 0
  }

  function handleSubmit(e: React.MouseEvent) {
    e.preventDefault()
    if (!validate()) return

    const parsedWeight = parseInt(weight, 10)
    const parsedPriority = parseInt(priority, 10)

    if (isEdit) {
      const params: Record<string, unknown> = {}
      if (name.trim() !== deployment.name) params.name = name.trim()
      if (provider !== deployment.provider) params.provider = provider
      if (isBedrock) {
        if (baseUrl.trim() !== deployment.base_url) params.base_url = baseUrl.trim()
      } else if (baseUrl.trim() && baseUrl.trim() !== deployment.base_url) {
        params.base_url = baseUrl.trim()
      }
      if (isIam) {
        if (toBedrockAuth(deployment.bedrock_auth) !== 'iam') params.api_key = ''
      } else if (apiKey.trim()) {
        params.api_key = apiKey.trim()
      }
      if (isBedrock && bedrockAuth !== toBedrockAuth(deployment.bedrock_auth)) params.bedrock_auth = bedrockAuth
      if (isBedrock && (isIam ? bedrockRoleArn.trim() : '') !== (deployment.bedrock_role_arn ?? '')) {
        params.bedrock_role_arn = isIam ? bedrockRoleArn.trim() : ''
      }
      if (isBedrock && normalizeBedrockRegion(region) !== (deployment.region ?? '')) params.region = normalizeBedrockRegion(region)
      if (isBedrock && bedrockModelId.trim() !== (deployment.bedrock_model_id ?? '')) {
        params.bedrock_model_id = bedrockModelId.trim()
      }
      if (isAzure && azureDeployment.trim() !== (deployment.azure_deployment ?? '')) {
        params.azure_deployment = azureDeployment.trim() || undefined
      }
      if (isAzure && azureApiVersion.trim() !== (deployment.azure_api_version ?? '')) {
        params.azure_api_version = azureApiVersion.trim() || undefined
      }
      if (!isNaN(parsedWeight) && parsedWeight !== deployment.weight) params.weight = parsedWeight
      if (!isNaN(parsedPriority) && parsedPriority !== deployment.priority) params.priority = parsedPriority
      const functionalProbePatchValue = functionalProbePatch(functionalProbe, deployment.functional_probe)
      if (functionalProbePatchValue !== undefined) params.functional_probe = functionalProbePatchValue

      updateDeployment.mutate(
        { modelId, deploymentId: deployment.id, params },
        {
          onSuccess: () => {
            toast({ variant: 'success', message: 'Deployment updated' })
            handleClose()
          },
          onError: (err) => {
            toast({ variant: 'error', message: err instanceof Error ? err.message : 'Failed to update deployment' })
          },
        },
      )
    } else {
      createDeployment.mutate(
        {
          modelId,
          params: {
            name: name.trim(),
            provider,
            base_url: baseUrl.trim() || undefined,
            api_key: isIam ? undefined : apiKey.trim() || undefined,
            azure_deployment: isAzure && azureDeployment.trim() ? azureDeployment.trim() : undefined,
            azure_api_version: isAzure && azureApiVersion.trim() ? azureApiVersion.trim() : undefined,
            region: isBedrock ? normalizeBedrockRegion(region) : undefined,
            bedrock_model_id: isBedrock ? bedrockModelId.trim() : undefined,
            bedrock_auth: isBedrock ? bedrockAuth : undefined,
            bedrock_role_arn: isIam && bedrockRoleArn.trim() ? bedrockRoleArn.trim() : undefined,
            weight: !isNaN(parsedWeight) ? parsedWeight : 1,
            priority: !isNaN(parsedPriority) ? parsedPriority : 0,
            functional_probe: piiFilterToParam(functionalProbe),
          },
        },
        {
          onSuccess: () => {
            toast({ variant: 'success', message: 'Deployment added' })
            handleClose()
          },
          onError: (err) => {
            toast({ variant: 'error', message: err instanceof Error ? err.message : 'Failed to add deployment' })
          },
        },
      )
    }
  }

  return (
    <Dialog open onClose={handleClose} title={isEdit ? 'Edit Deployment' : 'Add Deployment'}>
      <div className="space-y-4">
        <Input
          label="Name"
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder="e.g. primary"
          error={errors.name}
          disabled={isPending}
        />
        <Select
          label="Provider"
          options={PROVIDER_OPTIONS}
          value={provider}
          onChange={setProvider}
          disabled={isPending}
        />
        <Input
          label="Base URL"
          value={baseUrl}
          onChange={(e) => setBaseUrl(e.target.value)}
          placeholder={BASE_URL_PLACEHOLDERS[provider] ?? 'https://'}
          error={errors.base_url}
          description={isEdit && !isBedrock ? 'Leave empty to keep current' : undefined}
          disabled={isPending}
        />
        {isBedrock && isEdit && (
          <div>
            <Button type="button" variant="secondary" size="sm" onClick={() => setBaseUrl('')} disabled={isPending}>
              Use regional endpoint
            </Button>
          </div>
        )}
        {!isIam && (
          <Input
            label="API Key"
            type="password"
            value={apiKey}
            onChange={(e) => setApiKey(e.target.value)}
            placeholder={isEdit ? 'Leave empty to keep current' : 'sk-...'}
            description={isEdit ? 'Leave empty to keep current key' : 'Encrypted at rest, never shown again'}
            error={errors.api_key}
            disabled={isPending}
          />
        )}
        {isBedrock && (
          <BedrockFields
            region={region}
            bedrockModelId={bedrockModelId}
            auth={bedrockAuth}
            roleArn={bedrockRoleArn}
            onRegionChange={setRegion}
            onBedrockModelIdChange={setBedrockModelId}
            onAuthChange={setBedrockAuth}
            onRoleArnChange={setBedrockRoleArn}
            regionError={errors.region}
            bedrockModelIdError={errors.bedrock_model_id}
            roleArnError={errors.bedrock_role_arn}
            disabled={isPending}
          />
        )}
        {isAzure && (
          <>
            <Input
              label="Azure Deployment"
              value={azureDeployment}
              onChange={(e) => setAzureDeployment(e.target.value)}
              placeholder="e.g. gpt-4o-deployment"
              disabled={isPending}
            />
            <Input
              label="Azure API Version"
              value={azureApiVersion}
              onChange={(e) => setAzureApiVersion(e.target.value)}
              placeholder="e.g. 2024-02-01"
              disabled={isPending}
            />
          </>
        )}
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <Input
            label="Weight"
            type="number"
            value={weight}
            onChange={(e) => setWeight(e.target.value)}
            placeholder="1"
            disabled={isPending}
          />
          <Input
            label="Priority"
            type="number"
            value={priority}
            onChange={(e) => setPriority(e.target.value)}
            placeholder="0"
            disabled={isPending}
          />
        </div>
        <FunctionalProbeField value={functionalProbe} onChange={setFunctionalProbe} disabled={isPending} deployment />
        <div className="flex justify-end gap-2 pt-2">
          <Button variant="secondary" onClick={handleClose} disabled={isPending}>
            Cancel
          </Button>
          <Button onClick={handleSubmit} loading={isPending}>
            {isEdit ? 'Save Changes' : 'Add Deployment'}
          </Button>
        </div>
      </div>
    </Dialog>
  )
}

// ---------------------------------------------------------------------------
// CreateModelDialog
// ---------------------------------------------------------------------------

interface CreateModelDialogProps {
  open: boolean
  onClose: () => void
}

interface FormErrors {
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

interface DeploymentFormEntry {
  name: string
  provider: string
  baseUrl: string
  apiKey: string
  azureDeployment: string
  azureApiVersion: string
  region: string
  bedrockModelId: string
  bedrockAuth: BedrockAuth
  bedrockRoleArn: string
  weight: number
  priority: number
  functionalProbe: string
}

const emptyDeploymentEntry = (): DeploymentFormEntry => ({
  name: '',
  provider: 'openai',
  baseUrl: '',
  apiKey: '',
  azureDeployment: '',
  azureApiVersion: '',
  region: '',
  bedrockModelId: '',
  bedrockAuth: 'api_key',
  bedrockRoleArn: '',
  weight: 1,
  priority: 0,
  functionalProbe: 'default',
})

interface InlineDeploymentFormErrors {
  name?: string
  provider?: string
  base_url?: string
  region?: string
  bedrock_model_id?: string
  bedrock_role_arn?: string
  api_key?: string
}

interface TestResult {
  success: boolean
  message: string
  models?: string[]
  /** Number of models the endpoint returned (may exceed models.length). */
  total?: number
  truncated?: boolean
}

function TestModelList({
  models,
  total,
  truncated,
  onPick,
}: {
  models: string[]
  total?: number
  truncated?: boolean
  onPick: (id: string) => void
}) {
  const [open, setOpen] = useState(false)
  if (models.length === 0) return null
  const count = total ?? models.length
  return (
    <div className="space-y-2">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
        className="text-xs text-accent hover:underline focus:outline-none focus-visible:ring-2 focus-visible:ring-accent"
      >
        {open ? 'Hide' : 'Show'} {models.length} model {models.length === 1 ? 'id' : 'ids'}
      </button>
      <p className="text-xs text-text-tertiary">
        {truncated && count <= models.length
          ? `At least ${count} ${count === 1 ? 'model' : 'models'} available`
          : `${count} ${count === 1 ? 'model' : 'models'} available${truncated ? `, showing first ${models.length}` : ''}`}
      </p>
      {open && (
        <ul
          aria-label="Models returned by the endpoint"
          className="max-h-48 overflow-y-auto rounded-md border border-border bg-bg-secondary"
        >
          {models.map((id) => (
            <li key={id}>
              <button
                type="button"
                onClick={() => onPick(id)}
                className="w-full px-3 py-1 text-left font-mono text-xs text-text-secondary hover:bg-bg-tertiary hover:text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              >
                {id}
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

function CreateModelDialog({ open, onClose }: CreateModelDialogProps) {
  const [mode, setMode] = useState<'single' | 'loadbalanced'>('single')

  // Single-endpoint fields
  const [name, setName] = useState('')
  const [type, setType] = useState('chat')
  const [provider, setProvider] = useState('openai')
  const [baseUrl, setBaseUrl] = useState('')
  const [apiKey, setApiKey] = useState('')
  const [aliases, setAliases] = useState('')
  const [probeModel, setProbeModel] = useState('')
  const [maxContextTokens, setMaxContextTokens] = useState('')
  const [inputPricePer1m, setInputPricePer1m] = useState('')
  const [outputPricePer1m, setOutputPricePer1m] = useState('')
  const [cachedInputPricePer1m, setCachedInputPricePer1m] = useState('')
  const [cacheWritePricePer1m, setCacheWritePricePer1m] = useState('')
  const [azureDeployment, setAzureDeployment] = useState('')
  const [azureApiVersion, setAzureApiVersion] = useState('')
  const [region, setRegion] = useState('')
  const [bedrockModelId, setBedrockModelId] = useState('')
  const [bedrockAuth, setBedrockAuth] = useState<BedrockAuth>('api_key')
  const [bedrockRoleArn, setBedrockRoleArn] = useState('')
  const [timeout, setTimeout] = useState('')
  const [dropParams, setDropParams] = useState<string[]>([])
  const [piiFilter, setPiiFilter] = useState('default')
  const [functionalProbe, setFunctionalProbe] = useState('default')

  // Load-balanced fields
  const [strategy, setStrategy] = useState('round-robin')
  const [maxRetries, setMaxRetries] = useState('')
  const [fallbackModelName, setFallbackModelName] = useState('')
  const [deployments, setDeployments] = useState<DeploymentFormEntry[]>([])
  const [showDeploymentForm, setShowDeploymentForm] = useState(false)
  const [editingDeployment, setEditingDeployment] = useState<number | null>(null)
  const [depFormEntry, setDepFormEntry] = useState<DeploymentFormEntry>(emptyDeploymentEntry())
  const [depFormErrors, setDepFormErrors] = useState<InlineDeploymentFormErrors>({})

  const [errors, setErrors] = useState<FormErrors>({})
  const [testResult, setTestResult] = useState<TestResult | null>(null)
  const [testing, setTesting] = useState(false)
  const testSeqRef = useRef(0)

  // Invalidates any in-flight probe so a late response cannot restore a stale result.
  function resetTest() {
    testSeqRef.current += 1
    setTestResult(null)
    setTesting(false)
  }
  const [saving, setSaving] = useState(false)
  const submittingRef = useRef(false)

  const createModel = useCreateModel()
  const createDeployment = useCreateDeployment()
  const deleteDeployment = useDeleteDeployment()
  const deleteModel = useDeleteModel()
  const { toast } = useToast()
  const { data: license } = useLicense()
  const { data: modelsData } = useModels()
  const hasFallbackFeature = license?.features.includes('fallback_chains') ?? false

  function closeDialog() {
    setMode('single')
    setName('')
    setType('chat')
    setProvider('openai')
    setBaseUrl('')
    setApiKey('')
    setAliases('')
    setProbeModel('')
    setMaxContextTokens('')
    setInputPricePer1m('')
    setOutputPricePer1m('')
    setCachedInputPricePer1m('')
    setCacheWritePricePer1m('')
    setAzureDeployment('')
    setAzureApiVersion('')
    setRegion('')
    setBedrockModelId('')
    setBedrockAuth('api_key')
    setBedrockRoleArn('')
    setTimeout('')
    setDropParams([])
    setStrategy('round-robin')
    setMaxRetries('')
    setFallbackModelName('')
    setPiiFilter('default')
    setFunctionalProbe('default')
    setDeployments([])
    setShowDeploymentForm(false)
    setEditingDeployment(null)
    setDepFormEntry(emptyDeploymentEntry())
    setDepFormErrors({})
    setErrors({})
    resetTest()
    onClose()
  }

  // User-initiated dismissal (Escape, backdrop, X, Cancel) is ignored while a save or rollback runs.
  function handleClose() {
    if (submittingRef.current || isPending) return
    closeDialog()
  }

  function handleProviderChange(value: string) {
    setProvider(value)
    setBaseUrl('')
    resetTest()
  }

  async function handleTestConnection() {
    if (isBedrock) {
      const regionError = validateBedrockRegion(region)
      const endpointError = validateBedrockEndpoint(bedrockAuth, region, baseUrl)
      if (regionError || endpointError) {
        setErrors((prev) => ({ ...prev, region: regionError, base_url: endpointError }))
        resetTest()
        return
      }
      setErrors((prev) => ({ ...prev, region: undefined, base_url: undefined }))
    }
    resetTest()
    const seq = testSeqRef.current
    setTesting(true)
    try {
      const body: Record<string, string> = {
        provider,
        base_url: baseUrl.trim(),
      }
      if (!isIam) body.api_key = apiKey.trim()
      if (name.trim()) body.model_name = name.trim()
      if (isAzure) {
        if (azureDeployment.trim()) body.azure_deployment = azureDeployment.trim()
        if (azureApiVersion.trim()) body.azure_api_version = azureApiVersion.trim()
      }
      if (isBedrock) {
        body.region = normalizeBedrockRegion(region)
        body.bedrock_model_id = bedrockModelId.trim()
        body.bedrock_auth = bedrockAuth
        if (isIam && bedrockRoleArn.trim()) body.bedrock_role_arn = bedrockRoleArn.trim()
      }
      const res = await apiClient<TestResult>('/models/test-connection', {
        method: 'POST',
        body: JSON.stringify(body),
      })
      if (seq !== testSeqRef.current) return
      setTestResult(res)
    } catch (err) {
      if (seq !== testSeqRef.current) return
      setTestResult({ success: false, message: err instanceof Error ? err.message : 'Test failed' })
    } finally {
      if (seq === testSeqRef.current) setTesting(false)
    }
  }

  function validateDepForm(): boolean {
    const next: InlineDeploymentFormErrors = {}
    if (!depFormEntry.name.trim()) next.name = 'Name is required'
    if (!depFormEntry.provider) next.provider = 'Provider is required'
    const depIsBedrock = depFormEntry.provider === 'bedrock'
    if (!depIsBedrock && !depFormEntry.baseUrl.trim()) next.base_url = 'Base URL is required'
    if (depIsBedrock) {
      const regionError = validateBedrockRegion(depFormEntry.region)
      if (regionError) next.region = regionError
    }
    if (depIsBedrock && !depFormEntry.bedrockModelId.trim()) next.bedrock_model_id = 'Bedrock model ID is required'
    if (depIsBedrock) {
      const arnError = validateRoleArn(depFormEntry.bedrockAuth, depFormEntry.bedrockRoleArn)
      if (arnError) next.bedrock_role_arn = arnError
      if (depFormEntry.bedrockAuth === 'api_key' && !depFormEntry.apiKey.trim()) next.api_key = BEDROCK_API_KEY_ERROR
      const endpointError = validateBedrockEndpoint(depFormEntry.bedrockAuth, depFormEntry.region, depFormEntry.baseUrl)
      if (endpointError) next.base_url = endpointError
    }
    setDepFormErrors(next)
    return Object.keys(next).length === 0
  }

  function handleDepFormSave(e: React.MouseEvent) {
    e.preventDefault()
    if (!validateDepForm()) return

    if (editingDeployment !== null) {
      setDeployments((prev) => {
        const next = [...prev]
        next[editingDeployment] = { ...depFormEntry }
        return next
      })
      setEditingDeployment(null)
    } else {
      setDeployments((prev) => [...prev, { ...depFormEntry }])
      setShowDeploymentForm(false)
    }
    setDepFormEntry(emptyDeploymentEntry())
    setDepFormErrors({})
  }

  function handleDepFormCancel(e: React.MouseEvent) {
    e.preventDefault()
    setShowDeploymentForm(false)
    setEditingDeployment(null)
    setDepFormEntry(emptyDeploymentEntry())
    setDepFormErrors({})
  }

  function handleEditDeploymentEntry(index: number, e: React.MouseEvent) {
    e.preventDefault()
    setEditingDeployment(index)
    setShowDeploymentForm(false)
    setDepFormEntry({ ...deployments[index] })
    setDepFormErrors({})
  }

  function handleRemoveDeploymentEntry(index: number, e: React.MouseEvent) {
    e.preventDefault()
    setDeployments((prev) => prev.filter((_, i) => i !== index))
    if (editingDeployment === index) {
      setEditingDeployment(null)
      setDepFormEntry(emptyDeploymentEntry())
      setDepFormErrors({})
    }
  }

  function validate(): boolean {
    const next: FormErrors = {}

    if (!name.trim()) {
      next.name = 'Name is required'
    } else {
      const patternError = validatePatternName(name.trim())
      if (patternError) next.name = patternError
    }

    if (mode === 'single') {
      if (!provider) next.provider = 'Provider is required'
      if (isPattern && PATTERN_PROVIDERS_BLOCKED.includes(provider)) next.provider = PATTERN_PROVIDER_HINT
      if (!isBedrock && !baseUrl.trim()) next.base_url = 'Base URL is required'
      if (isBedrock) {
        if (type !== 'chat') next.type = BEDROCK_CHAT_ONLY_ERROR
        const regionError = validateBedrockRegion(region)
        if (regionError) next.region = regionError
        if (!bedrockModelId.trim()) next.bedrock_model_id = 'Bedrock model ID is required'
        const arnError = validateRoleArn(bedrockAuth, bedrockRoleArn)
        if (arnError) next.bedrock_role_arn = arnError
        if (bedrockAuth === 'api_key' && !apiKey.trim()) next.api_key = BEDROCK_API_KEY_ERROR
        const endpointError = validateBedrockEndpoint(bedrockAuth, region, baseUrl)
        if (endpointError) next.base_url = endpointError
      }
    } else {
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
      if (type !== 'chat' && deployments.some((d) => d.provider === 'bedrock')) {
        next.type = BEDROCK_CHAT_ONLY_ERROR
      }
    }

    setErrors(next)
    return Object.keys(next).length === 0
  }

  async function handleSubmit(e: React.MouseEvent) {
    e.preventDefault()
    if (submittingRef.current) return
    if (!validate()) return

    const parsedAliases = isPattern ? [] : aliases.split(',').map((a) => a.trim()).filter(Boolean)

    if (mode === 'single') {
      const params: CreateModelParams = {
        name: name.trim(),
        type,
        provider,
      }

      if (baseUrl.trim()) params.base_url = baseUrl.trim()
      if (!isIam && apiKey.trim()) params.api_key = apiKey.trim()
      if (maxContextTokens.trim()) {
        const parsed = parseInt(maxContextTokens, 10)
        if (!isNaN(parsed)) params.max_context_tokens = parsed
      }
      if (inputPricePer1m.trim()) {
        const parsed = parseFloat(inputPricePer1m)
        if (!isNaN(parsed)) params.input_price_per_1m = parsed
      }
      if (outputPricePer1m.trim()) {
        const parsed = parseFloat(outputPricePer1m)
        if (!isNaN(parsed)) params.output_price_per_1m = parsed
      }
      if (cachedInputPricePer1m.trim()) {
        const parsed = parseFloat(cachedInputPricePer1m)
        if (!isNaN(parsed)) params.cached_input_price_per_1m = parsed
      }
      if (cacheWritePricePer1m.trim()) {
        const parsed = parseFloat(cacheWritePricePer1m)
        if (!isNaN(parsed)) params.cache_write_price_per_1m = parsed
      }
      if (provider === 'azure') {
        if (azureDeployment.trim()) params.azure_deployment = azureDeployment.trim()
        if (azureApiVersion.trim()) params.azure_api_version = azureApiVersion.trim()
      }
      if (isBedrock) {
        params.region = normalizeBedrockRegion(region)
        params.bedrock_model_id = bedrockModelId.trim()
        params.bedrock_auth = bedrockAuth
        if (isIam && bedrockRoleArn.trim()) params.bedrock_role_arn = bedrockRoleArn.trim()
      }
      if (timeout.trim()) params.timeout = timeout.trim()
      if (dropParams.length > 0) params.drop_params = dropParams
      if (parsedAliases.length > 0) params.aliases = parsedAliases
      if (isPattern) params.match_prefix = true
      if (isPattern && probeModel.trim()) params.probe_model = probeModel.trim()
      const piiFilterValue = piiFilterToParam(piiFilter)
      if (piiFilterValue !== undefined) params.pii_filter = piiFilterValue
      const functionalProbeValue = piiFilterToParam(functionalProbe)
      if (functionalProbeValue !== undefined) params.functional_probe = functionalProbeValue

      createModel.mutate(params, {
        onSuccess: () => {
          toast({ variant: 'success', message: 'Model added' })
          closeDialog()
        },
        onError: (err) => {
          toast({
            variant: 'error',
            message: err instanceof Error ? err.message : 'Failed to add model',
          })
        },
      })
    } else {
      const params: CreateModelParams = {
        name: name.trim(),
        type,
        strategy,
      }

      if (maxRetries.trim()) {
        const parsed = parseInt(maxRetries, 10)
        if (!isNaN(parsed)) params.max_retries = parsed
      }
      if (fallbackModelName) params.fallback_model_name = fallbackModelName
      if (maxContextTokens.trim()) {
        const parsed = parseInt(maxContextTokens, 10)
        if (!isNaN(parsed)) params.max_context_tokens = parsed
      }
      if (inputPricePer1m.trim()) {
        const parsed = parseFloat(inputPricePer1m)
        if (!isNaN(parsed)) params.input_price_per_1m = parsed
      }
      if (outputPricePer1m.trim()) {
        const parsed = parseFloat(outputPricePer1m)
        if (!isNaN(parsed)) params.output_price_per_1m = parsed
      }
      if (cachedInputPricePer1m.trim()) {
        const parsed = parseFloat(cachedInputPricePer1m)
        if (!isNaN(parsed)) params.cached_input_price_per_1m = parsed
      }
      if (cacheWritePricePer1m.trim()) {
        const parsed = parseFloat(cacheWritePricePer1m)
        if (!isNaN(parsed)) params.cache_write_price_per_1m = parsed
      }
      if (timeout.trim()) params.timeout = timeout.trim()
      if (dropParams.length > 0) params.drop_params = dropParams
      if (parsedAliases.length > 0) params.aliases = parsedAliases
      if (isPattern) params.match_prefix = true
      if (isPattern && probeModel.trim()) params.probe_model = probeModel.trim()
      const piiFilterValueLB = piiFilterToParam(piiFilter)
      if (piiFilterValueLB !== undefined) params.pii_filter = piiFilterValueLB
      const functionalProbeValueLB = piiFilterToParam(functionalProbe)
      if (functionalProbeValueLB !== undefined) params.functional_probe = functionalProbeValueLB

      submittingRef.current = true
      setSaving(true)
      let createdModelId: string | null = null
      const createdDeploymentIds: string[] = []
      try {
        const model = await createModel.mutateAsync(params)
        createdModelId = model.id
        for (const dep of deployments) {
          const created = await createDeployment.mutateAsync({
            modelId: model.id,
            params: {
              name: dep.name,
              provider: dep.provider,
              base_url: dep.baseUrl.trim() || undefined,
              api_key: dep.provider === 'bedrock' && dep.bedrockAuth === 'iam' ? undefined : dep.apiKey || undefined,
              azure_deployment: dep.azureDeployment || undefined,
              azure_api_version: dep.azureApiVersion || undefined,
              region: dep.provider === 'bedrock' ? normalizeBedrockRegion(dep.region) : undefined,
              bedrock_model_id: dep.provider === 'bedrock' ? dep.bedrockModelId.trim() : undefined,
              bedrock_auth: dep.provider === 'bedrock' ? dep.bedrockAuth : undefined,
              bedrock_role_arn:
                dep.provider === 'bedrock' && dep.bedrockAuth === 'iam' && dep.bedrockRoleArn.trim()
                  ? dep.bedrockRoleArn.trim()
                  : undefined,
              weight: dep.weight,
              priority: dep.priority,
              functional_probe: piiFilterToParam(dep.functionalProbe),
            },
          })
          createdDeploymentIds.push(created.id)
        }
        toast({ variant: 'success', message: 'Model added' })
        closeDialog()
      } catch (err) {
        const message = err instanceof Error ? err.message : 'Failed to add model'
        if (createdModelId === null) {
          toast({ variant: 'error', message })
          return
        }
        for (const deploymentId of createdDeploymentIds) {
          try {
            await deleteDeployment.mutateAsync({ modelId: createdModelId, deploymentId })
          } catch {
            // Best effort: deployments of a deleted model are unreachable, so only the model delete decides the outcome.
          }
        }
        let modelDeleted = true
        try {
          await deleteModel.mutateAsync(createdModelId)
        } catch {
          modelDeleted = false
        }
        toast({
          variant: 'error',
          message: modelDeleted
            ? `${message} Nothing was saved.`
            : `${message} The model "${params.name}" was created but could not be removed. Delete it in the models list and try again.`,
        })
      } finally {
        submittingRef.current = false
        setSaving(false)
      }
    }
  }

  const isAzure = provider === 'azure'
  const isPattern = isPatternName(name.trim())
  const nameError = errors.name ?? (name.includes('*') ? (validatePatternName(name.trim()) ?? undefined) : undefined)
  const isBedrock = provider === 'bedrock'
  const isIam = isBedrock && bedrockAuth === 'iam'
  const isPending =
    saving || createModel.isPending || createDeployment.isPending || deleteDeployment.isPending || deleteModel.isPending
  const depFormIsAzure = depFormEntry.provider === 'azure'
  const depFormIsBedrock = depFormEntry.provider === 'bedrock'
  const depFormIsIam = depFormIsBedrock && depFormEntry.bedrockAuth === 'iam'
  const depFormIsOpen = showDeploymentForm || editingDeployment !== null

  const fallbackOptions: SelectOption[] = useMemo(() => {
    const allModels = modelsData?.data ?? []
    return [
      { value: '', label: 'None' },
      ...allModels
        .filter((m) => m.name !== name && m.type === type && !isPatternName(m.name))
        .map((m) => ({ value: m.name, label: m.name })),
    ]
  }, [modelsData, name, type])

  return (
    <Dialog
      open={open}
      onClose={handleClose}
      title="Add Model"
      closeOnEscape={!isPending}
      closeOnBackdrop={!isPending}
      closeDisabled={isPending}
    >
      <div className="space-y-4">
        <TabSwitcher
          tabs={[
            { key: 'single', label: 'Single Endpoint' },
            { key: 'loadbalanced', label: 'Load Balanced' },
          ]}
          activeKey={mode}
          onChange={(key) => setMode(key as 'single' | 'loadbalanced')}
          disabled={isPending}
        />

        <Input
          label="Name"
          value={name}
          onChange={(e) => { setName(e.target.value); resetTest() }}
          placeholder="e.g. gpt-4o or claude-*"
          description={isPattern && !nameError ? patternHelp(name.trim()) : undefined}
          error={nameError}
          disabled={isPending}
        />
        {mode === 'single' && (
          <ModelIdSearch
            provider={provider}
            onSelect={(id) => { setName(id); resetTest() }}
            disabled={isPending}
          />
        )}
        <Select
          label="Type"
          options={MODEL_TYPE_OPTIONS}
          value={type}
          onChange={setType}
          error={errors.type}
          disabled={isPending}
        />

        {mode === 'single' ? (
          <>
            <Select
              label="Provider"
              options={providerOptionsFor(isPattern)}
              value={provider}
              onChange={handleProviderChange}
              error={errors.provider}
              disabled={isPending}
            />
            {isPattern && (
              <p className="-mt-2 text-xs text-text-tertiary">{PATTERN_PROVIDER_HINT}</p>
            )}
            <Input
              label="Base URL"
              value={baseUrl}
              onChange={(e) => { setBaseUrl(e.target.value); resetTest() }}
              placeholder={BASE_URL_PLACEHOLDERS[provider] ?? 'https://'}
              error={errors.base_url}
              disabled={isPending}
            />
            {!isIam && (
              <Input
                label="API Key"
                type="password"
                value={apiKey}
                onChange={(e) => { setApiKey(e.target.value); resetTest() }}
                placeholder="sk-..."
                description="Encrypted at rest, never shown again"
                error={errors.api_key}
                disabled={isPending}
              />
            )}
            <div className="flex items-center gap-3">
              <Button
                type="button"
                variant="secondary"
                size="sm"
                loading={testing}
                disabled={isBedrock ? !region.trim() || !bedrockModelId.trim() : !baseUrl.trim()}
                onClick={handleTestConnection}
              >
                Test Connection
              </Button>
              {testResult && (
                <span className={cn('text-sm', testResult.success ? 'text-success' : 'text-error')}>
                  {testResult.success ? '✓' : '✗'} {testResult.message}
                </span>
              )}
            </div>
            {testResult?.success && testResult.models && (
              <TestModelList
                models={testResult.models}
                total={testResult.total}
                truncated={testResult.truncated}
                onPick={setName}
              />
            )}
            {isBedrock && (
              <BedrockFields
                region={region}
                bedrockModelId={bedrockModelId}
                onRegionChange={(v) => { setRegion(v); resetTest() }}
                onBedrockModelIdChange={(v) => { setBedrockModelId(v); resetTest() }}
                auth={bedrockAuth}
                roleArn={bedrockRoleArn}
                onAuthChange={(v) => { setBedrockAuth(v); resetTest() }}
                onRoleArnChange={(v) => { setBedrockRoleArn(v); resetTest() }}
                regionError={errors.region}
                bedrockModelIdError={errors.bedrock_model_id}
                roleArnError={errors.bedrock_role_arn}
                disabled={isPending}
              />
            )}
            {isAzure && (
              <>
                <Input
                  label="Azure Deployment"
                  value={azureDeployment}
                  onChange={(e) => { setAzureDeployment(e.target.value); resetTest() }}
                  placeholder="e.g. gpt-4o-deployment"
                  disabled={isPending}
                />
                <Input
                  label="Azure API Version"
                  value={azureApiVersion}
                  onChange={(e) => { setAzureApiVersion(e.target.value); resetTest() }}
                  placeholder="e.g. 2024-02-01"
                  disabled={isPending}
                />
              </>
            )}
          </>
        ) : (
          <>
            <Select
              label="Strategy"
              options={STRATEGY_OPTIONS}
              value={strategy}
              onChange={setStrategy}
              disabled={isPending}
            />
            <Input
              label="Max Retries"
              type="number"
              value={maxRetries}
              onChange={(e) => setMaxRetries(e.target.value)}
              placeholder="0"
              disabled={isPending}
            />
            <div>
              <Select
                label="Fallback Model"
                options={fallbackOptions}
                value={fallbackModelName}
                onChange={setFallbackModelName}
                disabled={isPending || !hasFallbackFeature}
              />
              {!hasFallbackFeature && (
                <p className="text-xs text-text-tertiary mt-1">
                  Available with an Enterprise license.
                </p>
              )}
              {hasFallbackFeature && license?.fallback_max_depth === 0 && (
                <p className="text-xs text-amber-400 mt-1">
                  Fallback is configured but disabled. Set fallback_max_depth in your server config to enable.
                </p>
              )}
              {hasFallbackFeature && (license?.fallback_max_depth ?? 0) > 0 && (
                <p className="text-xs text-text-tertiary mt-1">
                  When this model fails, requests automatically retry on the fallback model.
                </p>
              )}
            </div>

            {/* Deployments list */}
            <div>
              <div className="flex items-center justify-between mb-2">
                <span className="text-sm font-medium text-text-secondary">Deployments</span>
              </div>

              {deployments.length === 0 && !depFormIsOpen && (
                <p className="text-sm text-text-tertiary mb-2">No deployments added yet.</p>
              )}

              {deployments.length > 0 && (
                <div className="rounded-md border border-border mb-2 divide-y divide-border/40">
                  {deployments.map((dep, index) => (
                    <div key={index}>
                      {editingDeployment === index ? (
                        <div className="p-3 space-y-3 bg-bg-tertiary/50">
                          <p className="text-xs font-medium text-text-tertiary uppercase tracking-wider">Edit Deployment</p>
                          <Input
                            label="Name"
                            value={depFormEntry.name}
                            onChange={(e) => setDepFormEntry((prev) => ({ ...prev, name: e.target.value }))}
                            placeholder="e.g. primary"
                            error={depFormErrors.name}
                            disabled={isPending}
                          />
                          <Select
                            label="Provider"
                            options={PROVIDER_OPTIONS}
                            value={depFormEntry.provider}
                            onChange={(v) => setDepFormEntry((prev) => ({ ...prev, provider: v }))}
                            disabled={isPending}
                          />
                          <Input
                            label="Base URL"
                            value={depFormEntry.baseUrl}
                            onChange={(e) => setDepFormEntry((prev) => ({ ...prev, baseUrl: e.target.value }))}
                            placeholder={BASE_URL_PLACEHOLDERS[depFormEntry.provider] ?? 'https://'}
                            error={depFormErrors.base_url}
                            disabled={isPending}
                          />
                          {!depFormIsIam && (
                            <Input
                              label="API Key"
                              type="password"
                              value={depFormEntry.apiKey}
                              onChange={(e) => setDepFormEntry((prev) => ({ ...prev, apiKey: e.target.value }))}
                              placeholder="sk-..."
                              error={depFormErrors.api_key}
                              disabled={isPending}
                            />
                          )}
                          {depFormIsBedrock && (
                            <BedrockFields
                              region={depFormEntry.region}
                              bedrockModelId={depFormEntry.bedrockModelId}
                              onRegionChange={(v) => setDepFormEntry((prev) => ({ ...prev, region: v }))}
                              onBedrockModelIdChange={(v) => setDepFormEntry((prev) => ({ ...prev, bedrockModelId: v }))}
                              auth={depFormEntry.bedrockAuth}
                              roleArn={depFormEntry.bedrockRoleArn}
                              onAuthChange={(v) => setDepFormEntry((prev) => ({ ...prev, bedrockAuth: v }))}
                              onRoleArnChange={(v) => setDepFormEntry((prev) => ({ ...prev, bedrockRoleArn: v }))}
                              roleArnError={depFormErrors.bedrock_role_arn}
                              regionError={depFormErrors.region}
                              bedrockModelIdError={depFormErrors.bedrock_model_id}
                              disabled={isPending}
                            />
                          )}
                          {depFormIsAzure && (
                            <>
                              <Input
                                label="Azure Deployment"
                                value={depFormEntry.azureDeployment}
                                onChange={(e) => setDepFormEntry((prev) => ({ ...prev, azureDeployment: e.target.value }))}
                                placeholder="e.g. gpt-4o-deployment"
                                disabled={isPending}
                              />
                              <Input
                                label="Azure API Version"
                                value={depFormEntry.azureApiVersion}
                                onChange={(e) => setDepFormEntry((prev) => ({ ...prev, azureApiVersion: e.target.value }))}
                                placeholder="e.g. 2024-02-01"
                                disabled={isPending}
                              />
                            </>
                          )}
                          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                            <Input
                              label="Weight"
                              type="number"
                              value={String(depFormEntry.weight)}
                              onChange={(e) => setDepFormEntry((prev) => ({ ...prev, weight: parseInt(e.target.value, 10) || 1 }))}
                              placeholder="1"
                              disabled={isPending}
                            />
                            <Input
                              label="Priority"
                              type="number"
                              value={String(depFormEntry.priority)}
                              onChange={(e) => setDepFormEntry((prev) => ({ ...prev, priority: parseInt(e.target.value, 10) || 0 }))}
                              placeholder="0"
                              disabled={isPending}
                            />
                          </div>
                          <FunctionalProbeField
                            value={depFormEntry.functionalProbe}
                            onChange={(v) => setDepFormEntry((prev) => ({ ...prev, functionalProbe: v }))}
                            disabled={isPending}
                            deployment
                          />
                          <div className="flex gap-2">
                            <Button size="sm" onClick={handleDepFormSave} disabled={isPending}>
                              Save
                            </Button>
                            <Button size="sm" variant="secondary" onClick={handleDepFormCancel} disabled={isPending}>
                              Cancel
                            </Button>
                          </div>
                        </div>
                      ) : (
                        <div className="flex items-center justify-between px-3 py-2">
                          <div className="min-w-0">
                            <span className="font-mono text-sm text-text-primary">{dep.name}</span>
                            <span className="text-text-tertiary text-xs ml-2">
                              {providerLabels[dep.provider as ProviderKey] ?? dep.provider}
                            </span>
                            <span className="text-text-tertiary text-xs ml-2 truncate hidden sm:inline">
                              {dep.baseUrl.length > 40 ? dep.baseUrl.slice(0, 40) + '…' : dep.baseUrl}
                            </span>
                          </div>
                          <div className="flex items-center gap-1 shrink-0 ml-2">
                            <button
                              type="button"
                              onClick={(e) => handleEditDeploymentEntry(index, e)}
                              className="p-1 rounded text-text-tertiary hover:text-text-primary hover:bg-bg-tertiary transition-colors"
                              title="Edit deployment"
                              aria-label="Edit deployment"
                            >
                              <IconPencil />
                            </button>
                            <button
                              type="button"
                              onClick={(e) => handleRemoveDeploymentEntry(index, e)}
                              disabled={isPending}
                              className="p-1 rounded text-text-tertiary hover:text-error hover:bg-error/10 transition-colors disabled:opacity-50 disabled:pointer-events-none"
                              title="Remove deployment"
                              aria-label="Remove deployment"
                            >
                              <IconTrash />
                            </button>
                          </div>
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              )}

              {errors.deployments && (
                <p className="text-xs text-error mb-2">{errors.deployments}</p>
              )}

              {showDeploymentForm && (
                <div className="rounded-md border border-border p-3 space-y-3 mb-2 bg-bg-tertiary/50">
                  <p className="text-xs font-medium text-text-tertiary uppercase tracking-wider">New Deployment</p>
                  <Input
                    label="Name"
                    value={depFormEntry.name}
                    onChange={(e) => setDepFormEntry((prev) => ({ ...prev, name: e.target.value }))}
                    placeholder="e.g. primary"
                    error={depFormErrors.name}
                    disabled={isPending}
                  />
                  <Select
                    label="Provider"
                    options={PROVIDER_OPTIONS}
                    value={depFormEntry.provider}
                    onChange={(v) => setDepFormEntry((prev) => ({ ...prev, provider: v }))}
                    disabled={isPending}
                  />
                  <Input
                    label="Base URL"
                    value={depFormEntry.baseUrl}
                    onChange={(e) => setDepFormEntry((prev) => ({ ...prev, baseUrl: e.target.value }))}
                    placeholder={BASE_URL_PLACEHOLDERS[depFormEntry.provider] ?? 'https://'}
                    error={depFormErrors.base_url}
                    disabled={isPending}
                  />
                  {!depFormIsIam && (
                    <Input
                      label="API Key"
                      type="password"
                      value={depFormEntry.apiKey}
                      onChange={(e) => setDepFormEntry((prev) => ({ ...prev, apiKey: e.target.value }))}
                      placeholder="sk-..."
                      error={depFormErrors.api_key}
                      disabled={isPending}
                    />
                  )}
                  {depFormIsBedrock && (
                    <BedrockFields
                      region={depFormEntry.region}
                      bedrockModelId={depFormEntry.bedrockModelId}
                      onRegionChange={(v) => setDepFormEntry((prev) => ({ ...prev, region: v }))}
                      onBedrockModelIdChange={(v) => setDepFormEntry((prev) => ({ ...prev, bedrockModelId: v }))}
                      auth={depFormEntry.bedrockAuth}
                      roleArn={depFormEntry.bedrockRoleArn}
                      onAuthChange={(v) => setDepFormEntry((prev) => ({ ...prev, bedrockAuth: v }))}
                      onRoleArnChange={(v) => setDepFormEntry((prev) => ({ ...prev, bedrockRoleArn: v }))}
                      roleArnError={depFormErrors.bedrock_role_arn}
                      regionError={depFormErrors.region}
                      bedrockModelIdError={depFormErrors.bedrock_model_id}
                      disabled={isPending}
                    />
                  )}
                  {depFormIsAzure && (
                    <>
                      <Input
                        label="Azure Deployment"
                        value={depFormEntry.azureDeployment}
                        onChange={(e) => setDepFormEntry((prev) => ({ ...prev, azureDeployment: e.target.value }))}
                        placeholder="e.g. gpt-4o-deployment"
                        disabled={isPending}
                      />
                      <Input
                        label="Azure API Version"
                        value={depFormEntry.azureApiVersion}
                        onChange={(e) => setDepFormEntry((prev) => ({ ...prev, azureApiVersion: e.target.value }))}
                        placeholder="e.g. 2024-02-01"
                        disabled={isPending}
                      />
                    </>
                  )}
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <Input
                      label="Weight"
                      type="number"
                      value={String(depFormEntry.weight)}
                      onChange={(e) => setDepFormEntry((prev) => ({ ...prev, weight: parseInt(e.target.value, 10) || 1 }))}
                      placeholder="1"
                      disabled={isPending}
                    />
                    <Input
                      label="Priority"
                      type="number"
                      value={String(depFormEntry.priority)}
                      onChange={(e) => setDepFormEntry((prev) => ({ ...prev, priority: parseInt(e.target.value, 10) || 0 }))}
                      placeholder="0"
                      disabled={isPending}
                    />
                  </div>
                  <FunctionalProbeField
                    value={depFormEntry.functionalProbe}
                    onChange={(v) => setDepFormEntry((prev) => ({ ...prev, functionalProbe: v }))}
                    disabled={isPending}
                    deployment
                  />
                  <div className="flex gap-2">
                    <Button size="sm" onClick={handleDepFormSave} disabled={isPending}>
                      Add
                    </Button>
                    <Button size="sm" variant="secondary" onClick={handleDepFormCancel} disabled={isPending}>
                      Cancel
                    </Button>
                  </div>
                </div>
              )}

              {!depFormIsOpen && (
                <button
                  type="button"
                  onClick={(e) => { e.preventDefault(); setShowDeploymentForm(true) }}
                  className="text-xs text-accent hover:text-accent/80 transition-colors"
                >
                  + Add Deployment
                </button>
              )}
            </div>
          </>
        )}

        {isPattern ? (
          <ProbeModelField value={probeModel} onChange={setProbeModel} disabled={isPending} />
        ) : (
          <Input
            label="Aliases"
            value={aliases}
            onChange={(e) => setAliases(e.target.value)}
            placeholder="default, gpt4, latest"
            description="Comma-separated. Must be globally unique."
            disabled={isPending}
          />
        )}

        <details className="group">
          <summary className="flex items-center justify-between cursor-pointer list-none select-none py-2">
            <span className="text-xs font-medium tracking-wider uppercase text-text-tertiary">
              Advanced Settings
            </span>
            <svg
              className="h-3.5 w-3.5 text-text-tertiary transition-transform duration-200 group-open:rotate-180"
              fill="none"
              viewBox="0 0 24 24"
              stroke="currentColor"
              strokeWidth={2}
              aria-hidden="true"
            >
              <path strokeLinecap="round" strokeLinejoin="round" d="M19 9l-7 7-7-7" />
            </svg>
          </summary>
          <div className="space-y-4 pt-2">
            <Input
              label="Max Context Tokens"
              type="number"
              value={maxContextTokens}
              onChange={(e) => setMaxContextTokens(e.target.value)}
              placeholder="e.g. 128000"
              disabled={isPending}
            />
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
              <Input
                label="Input Price per 1M tokens"
                type="number"
                value={inputPricePer1m}
                onChange={(e) => setInputPricePer1m(e.target.value)}
                placeholder="e.g. 2.50"
                disabled={isPending}
              />
              <Input
                label="Output Price per 1M tokens"
                type="number"
                value={outputPricePer1m}
                onChange={(e) => setOutputPricePer1m(e.target.value)}
                placeholder="e.g. 10.00"
                disabled={isPending}
              />
            </div>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
              <Input
                label="Cached Input Price per 1M tokens"
                description="Leave empty to bill cached reads at the input price"
                type="number"
                value={cachedInputPricePer1m}
                onChange={(e) => setCachedInputPricePer1m(e.target.value)}
                placeholder="e.g. 0.25"
                disabled={isPending}
              />
              <Input
                label="Cache Write Price per 1M tokens"
                description="Leave empty to use the input price"
                type="number"
                value={cacheWritePricePer1m}
                onChange={(e) => setCacheWritePricePer1m(e.target.value)}
                placeholder="e.g. 3.75"
                disabled={isPending}
              />
            </div>
            <PriceListHint
              mode="create"
              provider={provider}
              name={name}
              bedrockModelId={provider === 'bedrock' ? bedrockModelId : undefined}
              values={{ input: inputPricePer1m, output: outputPricePer1m, cachedInput: cachedInputPricePer1m, cacheWrite: cacheWritePricePer1m }}
              disabled={isPending}
              onApply={(v) => {
                setInputPricePer1m(v.input)
                setOutputPricePer1m(v.output)
                setCachedInputPricePer1m(v.cachedInput)
                setCacheWritePricePer1m(v.cacheWrite)
              }}
            />
            <Input
              label="Timeout"
              value={timeout}
              onChange={(e) => setTimeout(e.target.value)}
              placeholder="e.g. 30s, 2m, 5m"
              description="Per-model upstream timeout. Empty = use global default."
              disabled={isPending}
            />
            <DropParamsField value={dropParams} onChange={setDropParams} disabled={isPending} />
            <div>
              <Select
                label="PII Filter"
                options={PII_FILTER_OPTIONS}
                value={piiFilter}
                onChange={setPiiFilter}
                disabled={isPending}
              />
              <p className="text-xs text-text-tertiary mt-1">
                Controls the PII filter for requests to this model. Default applies network-based rules.
              </p>
            </div>
            <FunctionalProbeField value={functionalProbe} onChange={setFunctionalProbe} disabled={isPending} />
          </div>
        </details>

        <div className="flex justify-end gap-2 pt-2">
          <Button
            variant="secondary"
            onClick={handleClose}
            disabled={isPending}
          >
            Cancel
          </Button>
          <Button onClick={handleSubmit} loading={isPending}>
            Add Model
          </Button>
        </div>
      </div>
    </Dialog>
  )
}

// ---------------------------------------------------------------------------
// EditModelDialog
// ---------------------------------------------------------------------------

interface EditModelDialogProps {
  model: ModelResponse
  onClose: () => void
}

function EditModelDialog({ model, onClose }: EditModelDialogProps) {
  const [name, setName] = useState(model.name)
  const [provider, setProvider] = useState(model.provider)
  const [type, setType] = useState(model.type || 'chat')
  const [baseUrl, setBaseUrl] = useState(model.base_url)
  const [apiKey, setApiKey] = useState('')
  const [aliases, setAliases] = useState((model.aliases ?? []).join(', '))
  const [probeModel, setProbeModel] = useState(model.probe_model ?? '')
  const [maxContextTokens, setMaxContextTokens] = useState(
    model.max_context_tokens > 0 ? String(model.max_context_tokens) : '',
  )
  const [inputPrice, setInputPrice] = useState(
    model.input_price_per_1m > 0 ? String(model.input_price_per_1m) : '',
  )
  const [outputPrice, setOutputPrice] = useState(
    model.output_price_per_1m > 0 ? String(model.output_price_per_1m) : '',
  )
  const [cachedInputPrice, setCachedInputPrice] = useState(
    (model.cached_input_price_per_1m ?? 0) > 0 ? String(model.cached_input_price_per_1m) : '',
  )
  const [cacheWritePrice, setCacheWritePrice] = useState(
    (model.cache_write_price_per_1m ?? 0) > 0 ? String(model.cache_write_price_per_1m) : '',
  )
  const [azureDeployment, setAzureDeployment] = useState(model.azure_deployment ?? '')
  const [azureApiVersion, setAzureApiVersion] = useState(model.azure_api_version ?? '')
  const [region, setRegion] = useState(model.region ?? '')
  const [bedrockModelId, setBedrockModelId] = useState(model.bedrock_model_id ?? '')
  const [bedrockAuth, setBedrockAuth] = useState<BedrockAuth>(toBedrockAuth(model.bedrock_auth))
  const [bedrockRoleArn, setBedrockRoleArn] = useState(model.bedrock_role_arn ?? '')
  const [errors, setErrors] = useState<FormErrors>({})
  const [timeout, setTimeout] = useState(model.timeout ?? '')
  const [dropParams, setDropParams] = useState<string[]>(model.drop_params ?? [])
  const [fallbackModelName, setFallbackModelName] = useState(model.fallback_model_name ?? '')
  const [piiFilter, setPiiFilter] = useState(() => piiFilterFromResponse(model.pii_filter))
  const [functionalProbe, setFunctionalProbe] = useState(() => piiFilterFromResponse(model.functional_probe))

  const updateModel = useUpdateModel()
  const { toast } = useToast()
  const { data: license } = useLicense()
  const { data: modelsData } = useModels()
  const hasFallbackFeature = license?.features.includes('fallback_chains') ?? false

  const isAzure = provider === 'azure'
  const isBedrock = provider === 'bedrock'
  const isIam = isBedrock && bedrockAuth === 'iam'
  // An existing exact name that merely contains '*' stays exact until it is renamed.
  const isPattern = isPatternName(name.trim()) && (!!model.is_pattern || name.trim() !== model.name)
  // An unchanged existing exact name that contains '*' is never rejected.
  const keepsLegacyName = !model.is_pattern && name.trim() === model.name
  const nameError = errors.name ?? (name.includes('*') && !keepsLegacyName ? (validatePatternName(name.trim()) ?? undefined) : undefined)

  const fallbackOptions: SelectOption[] = useMemo(() => {
    const allModels = modelsData?.data ?? []
    return [
      { value: '', label: 'None' },
      ...allModels
        .filter((m) => m.name !== name && m.type === type && !isPatternName(m.name))
        .map((m) => ({ value: m.name, label: m.name })),
    ]
  }, [modelsData, name, type])

  function handleSubmit(e: React.FormEvent | React.MouseEvent) {
    e.preventDefault()

    const patternNameError = keepsLegacyName ? null : validatePatternName(name.trim())
    if (patternNameError || (isPattern && PATTERN_PROVIDERS_BLOCKED.includes(provider))) {
      setErrors({
        name: patternNameError ?? undefined,
        provider: patternNameError ? undefined : PATTERN_PROVIDER_HINT,
      })
      return
    }

    if (isBedrock) {
      const next: FormErrors = {}
      if (type !== 'chat') next.type = BEDROCK_CHAT_ONLY_ERROR
      const regionError = validateBedrockRegion(region)
      if (regionError) next.region = regionError
      if (!bedrockModelId.trim()) next.bedrock_model_id = 'Bedrock model ID is required'
      const arnError = validateRoleArn(bedrockAuth, bedrockRoleArn)
      if (arnError) next.bedrock_role_arn = arnError
      if (bedrockAuth === 'api_key' && toBedrockAuth(model.bedrock_auth) === 'iam' && !apiKey.trim()) {
        next.api_key = BEDROCK_API_KEY_ERROR
      }
      const endpointError = validateBedrockEndpoint(bedrockAuth, region, baseUrl)
      if (endpointError) next.base_url = endpointError
      setErrors(next)
      if (Object.keys(next).length > 0) return
    } else {
      setErrors({})
    }

    const params: UpdateModelParams = {}

    if (name.trim() !== model.name) params.name = name.trim()
    if (provider !== model.provider) params.provider = provider
    if (type !== (model.type || 'chat')) params.type = type
    if (baseUrl.trim() !== model.base_url) params.base_url = baseUrl.trim()
    if (isIam) {
      if (toBedrockAuth(model.bedrock_auth) !== 'iam') params.api_key = ''
    } else if (apiKey.trim()) {
      params.api_key = apiKey.trim()
    }

    if (maxContextTokens.trim()) {
      const parsed = parseInt(maxContextTokens, 10)
      if (!isNaN(parsed) && parsed !== model.max_context_tokens) {
        params.max_context_tokens = parsed
      }
    } else if (model.max_context_tokens > 0) {
      params.max_context_tokens = 0
    }

    if (inputPrice.trim()) {
      const parsed = parseFloat(inputPrice)
      if (!isNaN(parsed) && parsed !== model.input_price_per_1m) {
        params.input_price_per_1m = parsed
      }
    } else if (model.input_price_per_1m > 0) {
      params.input_price_per_1m = 0
    }

    if (outputPrice.trim()) {
      const parsed = parseFloat(outputPrice)
      if (!isNaN(parsed) && parsed !== model.output_price_per_1m) {
        params.output_price_per_1m = parsed
      }
    } else if (model.output_price_per_1m > 0) {
      params.output_price_per_1m = 0
    }

    if (cachedInputPrice.trim()) {
      const parsed = parseFloat(cachedInputPrice)
      if (!isNaN(parsed) && parsed !== (model.cached_input_price_per_1m ?? 0)) {
        params.cached_input_price_per_1m = parsed
      }
    } else if ((model.cached_input_price_per_1m ?? 0) > 0) {
      params.cached_input_price_per_1m = 0
    }

    if (cacheWritePrice.trim()) {
      const parsed = parseFloat(cacheWritePrice)
      if (!isNaN(parsed) && parsed !== (model.cache_write_price_per_1m ?? 0)) {
        params.cache_write_price_per_1m = parsed
      }
    } else if ((model.cache_write_price_per_1m ?? 0) > 0) {
      params.cache_write_price_per_1m = 0
    }

    if (isBedrock) {
      if (normalizeBedrockRegion(region) !== (model.region ?? '')) params.region = normalizeBedrockRegion(region)
      if (bedrockModelId.trim() !== (model.bedrock_model_id ?? '')) {
        params.bedrock_model_id = bedrockModelId.trim()
      }
      if (bedrockAuth !== toBedrockAuth(model.bedrock_auth)) params.bedrock_auth = bedrockAuth
      if ((isIam ? bedrockRoleArn.trim() : '') !== (model.bedrock_role_arn ?? '')) {
        params.bedrock_role_arn = isIam ? bedrockRoleArn.trim() : ''
      }
    }

    if (isAzure) {
      if (azureDeployment.trim() !== (model.azure_deployment ?? '')) {
        params.azure_deployment = azureDeployment.trim()
      }
      if (azureApiVersion.trim() !== (model.azure_api_version ?? '')) {
        params.azure_api_version = azureApiVersion.trim()
      }
    }

    const trimmedTimeout = timeout.trim()
    if (trimmedTimeout !== (model.timeout ?? '')) {
      params.timeout = trimmedTimeout || undefined
    }

    if (!sameSet(dropParams, model.drop_params ?? [])) {
      params.drop_params = dropParams
    }

    if (!isPattern) {
      const newAliases = aliases.split(',').map((a) => a.trim()).filter(Boolean)
      const sortedNew = [...newAliases].sort()
      const sortedOld = [...(model.aliases ?? [])].sort()
      if (JSON.stringify(sortedNew) !== JSON.stringify(sortedOld)) {
        params.aliases = newAliases
      }
    }

    if (isPattern && (model.aliases ?? []).length > 0) {
      params.aliases = []
    }

    if (isPattern !== !!model.is_pattern) {
      params.match_prefix = isPattern
    }

    if (isPattern && probeModel.trim() !== (model.probe_model ?? '')) {
      params.probe_model = probeModel.trim()
    }
    if (!isPattern && (model.probe_model ?? '') !== '') {
      params.probe_model = ''
    }

    if (fallbackModelName !== (model.fallback_model_name ?? '')) {
      // Empty string sent as empty string — backend treats it as "clear"
      // Non-empty string sent as the chosen name
      params.fallback_model_name = fallbackModelName || ''
    }

    const newPiiFilter = piiFilterToParam(piiFilter)
    const currentPiiFilter = model.pii_filter
    // Only include in the patch when the value differs from what the server has.
    // null and undefined both mean "default", so compare normalized values.
    const piiFilterChanged =
      newPiiFilter !== currentPiiFilter &&
      !(newPiiFilter === undefined && (currentPiiFilter === undefined || currentPiiFilter === null))
    if (piiFilterChanged) {
      // Send null to clear (reset to default), boolean to set explicitly.
      params.pii_filter = newPiiFilter ?? null
    }

    const functionalProbePatchValue = functionalProbePatch(functionalProbe, model.functional_probe)
    if (functionalProbePatchValue !== undefined) params.functional_probe = functionalProbePatchValue

    if (Object.keys(params).length === 0) {
      onClose()
      return
    }

    updateModel.mutate(
      { modelId: model.id, params },
      {
        onSuccess: () => {
          toast({ variant: 'success', message: 'Model updated' })
          onClose()
        },
        onError: (err) => {
          toast({
            variant: 'error',
            message: err instanceof Error ? err.message : 'Update failed',
          })
        },
      },
    )
  }

  return (
    <Dialog open onClose={onClose} title="Edit Model">
      <form onSubmit={handleSubmit} className="space-y-4" noValidate>
        <Input
          label="Name"
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder="e.g. gpt-4o or claude-*"
          description={isPattern && !nameError ? patternHelp(name.trim()) : undefined}
          error={nameError}
          disabled={updateModel.isPending}
        />
        <ModelIdSearch provider={provider} onSelect={setName} disabled={updateModel.isPending} />
        <Select
          label="Provider"
          options={providerOptionsFor(isPattern)}
          value={provider}
          onChange={setProvider}
          error={errors.provider}
          disabled={updateModel.isPending}
        />
        {isPattern && (
          <p className="-mt-2 text-xs text-text-tertiary">{PATTERN_PROVIDER_HINT}</p>
        )}
        <Select
          label="Type"
          options={MODEL_TYPE_OPTIONS}
          value={type}
          onChange={setType}
          error={errors.type}
          disabled={updateModel.isPending}
        />
        <Input
          label="Base URL"
          value={baseUrl}
          onChange={(e) => setBaseUrl(e.target.value)}
          placeholder={BASE_URL_PLACEHOLDERS[provider] ?? 'https://'}
          error={errors.base_url}
          disabled={updateModel.isPending}
        />
        {isBedrock && (
          <div>
            <Button
              type="button"
              variant="secondary"
              size="sm"
              onClick={() => setBaseUrl('')}
              disabled={updateModel.isPending}
            >
              Use regional endpoint
            </Button>
          </div>
        )}
        {!isIam && (
          <Input
            label="API Key"
            type="password"
            value={apiKey}
            onChange={(e) => setApiKey(e.target.value)}
            placeholder="Leave empty to keep current key"
            description="Leave empty to keep current key. Enter a new value to replace."
            error={errors.api_key}
            disabled={updateModel.isPending}
          />
        )}
        <Input
          label="Max Context Tokens"
          type="number"
          value={maxContextTokens}
          onChange={(e) => setMaxContextTokens(e.target.value)}
          placeholder="e.g. 128000"
          disabled={updateModel.isPending}
        />
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <Input
            label="Input Price per 1M tokens"
            type="number"
            value={inputPrice}
            onChange={(e) => setInputPrice(e.target.value)}
            placeholder="e.g. 2.50"
            disabled={updateModel.isPending}
          />
          <Input
            label="Output Price per 1M tokens"
            type="number"
            value={outputPrice}
            onChange={(e) => setOutputPrice(e.target.value)}
            placeholder="e.g. 10.00"
            disabled={updateModel.isPending}
          />
        </div>
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <Input
            label="Cached Input Price per 1M tokens"
            description="Leave empty to bill cached reads at the input price"
            type="number"
            value={cachedInputPrice}
            onChange={(e) => setCachedInputPrice(e.target.value)}
            placeholder="e.g. 0.25"
            disabled={updateModel.isPending}
          />
          <Input
            label="Cache Write Price per 1M tokens"
            description="Leave empty to use the input price"
            type="number"
            value={cacheWritePrice}
            onChange={(e) => setCacheWritePrice(e.target.value)}
            placeholder="e.g. 3.75"
            disabled={updateModel.isPending}
          />
        </div>
        <PriceListHint
          mode="edit"
          provider={provider}
          name={name}
          bedrockModelId={isBedrock ? bedrockModelId : undefined}
          values={{ input: inputPrice, output: outputPrice, cachedInput: cachedInputPrice, cacheWrite: cacheWritePrice }}
          disabled={updateModel.isPending}
          onApply={(v) => {
            setInputPrice(v.input)
            setOutputPrice(v.output)
            setCachedInputPrice(v.cachedInput)
            setCacheWritePrice(v.cacheWrite)
          }}
        />
        {isBedrock && (
          <BedrockFields
            region={region}
            bedrockModelId={bedrockModelId}
            onRegionChange={setRegion}
            onBedrockModelIdChange={setBedrockModelId}
            auth={bedrockAuth}
            roleArn={bedrockRoleArn}
            onAuthChange={setBedrockAuth}
            onRoleArnChange={setBedrockRoleArn}
            regionError={errors.region}
            bedrockModelIdError={errors.bedrock_model_id}
            roleArnError={errors.bedrock_role_arn}
            disabled={updateModel.isPending}
          />
        )}
        {isAzure && (
          <>
            <Input
              label="Azure Deployment"
              value={azureDeployment}
              onChange={(e) => setAzureDeployment(e.target.value)}
              placeholder="e.g. gpt-4o-deployment"
              disabled={updateModel.isPending}
            />
            <Input
              label="Azure API Version"
              value={azureApiVersion}
              onChange={(e) => setAzureApiVersion(e.target.value)}
              placeholder="e.g. 2024-02-01"
              disabled={updateModel.isPending}
            />
          </>
        )}
        <Input
          label="Timeout"
          value={timeout}
          onChange={(e) => setTimeout(e.target.value)}
          placeholder="e.g. 30s, 2m, 5m"
          description="Per-model upstream timeout. Empty = use global default."
          disabled={updateModel.isPending}
        />
        <DropParamsField value={dropParams} onChange={setDropParams} disabled={updateModel.isPending} />
        <div>
          <Select
            label="Fallback Model"
            options={fallbackOptions}
            value={fallbackModelName}
            onChange={setFallbackModelName}
            disabled={updateModel.isPending || !hasFallbackFeature}
          />
          {!hasFallbackFeature && (
            <p className="text-xs text-text-tertiary mt-1">
              Available with an Enterprise license.
            </p>
          )}
          {hasFallbackFeature && license?.fallback_max_depth === 0 && (
            <p className="text-xs text-amber-400 mt-1">
              Fallback is configured but disabled. Set fallback_max_depth in your server config to enable.
            </p>
          )}
          {hasFallbackFeature && (license?.fallback_max_depth ?? 0) > 0 && (
            <p className="text-xs text-text-tertiary mt-1">
              When this model fails, requests automatically retry on the fallback model.
            </p>
          )}
        </div>
        {isPattern ? (
          <ProbeModelField value={probeModel} onChange={setProbeModel} disabled={updateModel.isPending} />
        ) : (
          <Input
            label="Aliases"
            value={aliases}
            onChange={(e) => setAliases(e.target.value)}
            placeholder="default, gpt4, latest"
            description="Comma-separated. Must be globally unique."
            disabled={updateModel.isPending}
          />
        )}
        <div>
          <Select
            label="PII Filter"
            options={PII_FILTER_OPTIONS}
            value={piiFilter}
            onChange={setPiiFilter}
            disabled={updateModel.isPending}
          />
          <p className="text-xs text-text-tertiary mt-1">
            Controls the PII filter for requests to this model. Default applies network-based rules.
          </p>
        </div>
        <FunctionalProbeField value={functionalProbe} onChange={setFunctionalProbe} disabled={updateModel.isPending} />
        <div className="flex justify-end gap-2 pt-2">
          <Button variant="secondary" onClick={onClose} disabled={updateModel.isPending}>
            Cancel
          </Button>
          <Button onClick={handleSubmit} loading={updateModel.isPending}>
            Save Changes
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

// ---------------------------------------------------------------------------
// ModelsPage
// ---------------------------------------------------------------------------

export default function ModelsPage() {
  const [showCreateDialog, setShowCreateDialog] = useState(false)
  const [editModel, setEditModel] = useState<ModelResponse | null>(null)
  const [deleteModelId, setDeleteModelId] = useState<string | null>(null)
  const [expandedModels, setExpandedModels] = useState<Set<string>>(new Set())
  const [editDeployment, setEditDeployment] = useState<{ modelId: string; deployment: DeploymentResponse | null } | null>(null)
  const [deleteDeployment, setDeleteDeployment] = useState<{ modelId: string; deploymentId: string } | null>(null)

  const { data: models, isLoading } = useModels()
  const { data: healthData } = useModelHealth()
  const { data: me } = useMe()
  const isSystemAdmin = me?.is_system_admin === true
  const { data: suggestionData } = usePriceSuggestions(isSystemAdmin)
  const { data: catalogInfo } = usePricingCatalogInfo(isSystemAdmin)
  const [showPriceReview, setShowPriceReview] = useState(false)
  const deleteModel = useDeleteModel()
  const toggleModel = useToggleModel()
  const deleteDeploymentMutation = useDeleteDeployment()
  const { toast } = useToast()

  const allModels = models?.data ?? []
  const activeCount = allModels.filter((m) => m.is_active).length
  const inactiveCount = allModels.length - activeCount

  const suggestions = useMemo(
    () => (Array.isArray(suggestionData?.data) ? suggestionData.data : []),
    [suggestionData],
  )
  const unpricedSuggestionIds = useMemo(
    () => new Set(suggestions.filter((s) => s.reason === 'unpriced').map((s) => s.model_id)),
    [suggestions],
  )
  const unpricedCount = suggestionData?.unpriced_count ?? unpricedSuggestionIds.size
  const differsCount = suggestionData?.differs_count ?? suggestions.length - unpricedSuggestionIds.size

  // Build O(1) lookup: model name → health info
  const healthByName = React.useMemo(() => {
    const map = new Map<string, ModelHealthInfo>()
    for (const h of healthData?.models ?? []) {
      map.set(h.name, h)
    }
    return map
  }, [healthData])

  const columns: Column<ModelResponse>[] = [
    {
      key: 'name',
      header: 'Name',
      render: (row) => (
        <span className="inline-flex items-center gap-2">
          <span className="font-mono text-text-primary text-sm">{row.name}</span>
          {row.is_pattern && <PatternBadge />}
          {!isPatternName(row.name) && unpricedSuggestionIds.has(row.id) && (
            <span
              title="List price available"
              aria-label="List price available"
              role="img"
              className="text-accent"
            >
              <svg className="h-3.5 w-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2} aria-hidden="true">
                <path strokeLinecap="round" strokeLinejoin="round" d="M12 6v12m-3-2.8.9.9c1.2.9 3 .9 4.2 0 1.2-1 1.2-2.5 0-3.4-.6-.5-1.4-.7-2.1-.9-.7-.2-1.5-.4-2.1-.9-1.2-1-1.2-2.5 0-3.4 1.2-.9 3-.9 4.2 0l.9.9" />
              </svg>
            </span>
          )}
        </span>
      ),
    },
    {
      key: 'provider',
      header: 'Provider',
      render: (row) => {
        const depCount = row.deployments?.length ?? 0
        if (depCount > 0) {
          return (
            <div className="flex items-center gap-2">
              <Badge variant="info">{depCount} deployments</Badge>
              {row.strategy && <Badge variant="muted">{row.strategy}</Badge>}
            </div>
          )
        }
        const key = isKnownProvider(row.provider) ? row.provider : 'custom'
        return (
          <Badge variant={providerBadgeVariant[key]}>
            {providerLabels[key]}
          </Badge>
        )
      },
    },
    {
      key: 'type',
      header: 'Type',
      render: (row) => (
        <Badge variant={typeBadgeVariant[row.type] ?? 'muted'}>
          {typeLabels[row.type] ?? row.type ?? 'Chat'}
        </Badge>
      ),
    },
    {
      key: 'health',
      header: 'Health',
      render: (row) => {
        if (row.deployments?.length) {
          const depHealths = row.deployments
            .map((d) => healthByName.get(`${row.name}/${d.name}`))
            .filter((h): h is ModelHealthInfo => h != null)
          if (depHealths.length === 0) return <HealthBadge info={undefined} />
          const allUnhealthy = depHealths.every((h) => h.status === 'unhealthy')
          const allHealthy = depHealths.every((h) => h.status === 'healthy')
          const allUnknown = depHealths.every((h) => h.status === 'unknown')
          const status = allUnknown ? 'unknown' : allUnhealthy ? 'unhealthy' : allHealthy ? 'healthy' : 'degraded'
          const avgLatency = Math.round(
            depHealths.reduce((sum, h) => sum + (h.latency_ms ?? 0), 0) / depHealths.length,
          )
          const syntheticInfo: ModelHealthInfo = {
            name: row.name,
            status,
            latency_ms: avgLatency,
            last_check: '',
            health_ok: null,
            models_ok: null,
            functional_ok: null,
          }
          return <HealthBadge info={syntheticInfo} />
        }
        return <HealthBadge info={healthByName.get(row.name)} />
      },
    },
    {
      key: 'aliases',
      header: 'Aliases',
      render: (row) => {
        const list = row.aliases ?? []
        if (list.length === 0) return <span className="text-text-tertiary">—</span>
        return (
          <div className="flex flex-wrap gap-1">
            {list.map((a) => (
              <Badge key={a} variant="muted">{a}</Badge>
            ))}
          </div>
        )
      },
    },
    {
      key: 'max_context_tokens',
      header: 'Context',
      render: (row) =>
        row.max_context_tokens > 0 ? (
          <span className="text-text-secondary">
            {row.max_context_tokens.toLocaleString()}
          </span>
        ) : (
          <span className="text-text-tertiary">—</span>
        ),
    },
    {
      key: 'source',
      header: 'Source',
      render: (row) => (
        <Badge variant={row.source === 'yaml' ? 'muted' : 'default'}>
          {row.source}
        </Badge>
      ),
    },
    {
      key: 'is_active',
      header: 'Status',
      render: (row) => (
        <Toggle
          aria-label={`Toggle ${row.name} active`}
          checked={row.is_active}
          onChange={(activate) =>
            toggleModel.mutate(
              { modelId: row.id, activate },
              {
                onError: (err) => {
                  toast({
                    variant: 'error',
                    message:
                      err instanceof Error
                        ? err.message
                        : 'Failed to update model status',
                  })
                },
              },
            )
          }
          disabled={toggleModel.isPending && toggleModel.variables?.modelId === row.id}
          size="sm"
        />
        ),
    },
    {
      key: 'actions',
      header: '',
      align: 'right',
      render: (row) => {
        if (row.source !== 'api') return null
        return (
          <div className="flex items-center justify-end gap-1">
            {!row.deployments?.length && row.strategy && (
              <button
                type="button"
                onClick={() => setEditDeployment({ modelId: row.id, deployment: null })}
                title="Add deployment"
                aria-label="Add deployment"
                className="p-1.5 rounded-md text-text-tertiary hover:text-accent hover:bg-accent/10 transition-colors"
              >
                <svg className="h-4 w-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2} aria-hidden="true">
                  <path strokeLinecap="round" strokeLinejoin="round" d="M12 4v16m8-8H4" />
                </svg>
              </button>
            )}
            <button
              type="button"
              onClick={() => setEditModel(row)}
              disabled={deleteModel.isPending && deleteModelId === row.id}
              title="Edit model"
              aria-label="Edit model"
              className="p-1.5 rounded-md text-text-tertiary hover:text-text-primary hover:bg-bg-tertiary transition-colors disabled:opacity-40"
            >
              <IconPencil />
            </button>
            <button
              type="button"
              onClick={() => setDeleteModelId(row.id)}
              disabled={deleteModel.isPending && deleteModelId === row.id}
              title="Delete model"
              aria-label="Delete model"
              className="p-1.5 rounded-md text-text-tertiary hover:text-error hover:bg-error/10 transition-colors disabled:opacity-40"
            >
              <IconTrash />
            </button>
          </div>
        )
      },
    },
  ]

  function handleDelete() {
    if (!deleteModelId) return
    deleteModel.mutate(deleteModelId, {
      onSuccess: () => {
        toast({ variant: 'success', message: 'Model deleted' })
        setDeleteModelId(null)
      },
      onError: (err) => {
        toast({
          variant: 'error',
          message: err instanceof Error ? err.message : 'Failed to delete model',
        })
        setDeleteModelId(null)
      },
    })
  }

  function handleDeleteDeployment() {
    if (!deleteDeployment) return
    deleteDeploymentMutation.mutate(
      { modelId: deleteDeployment.modelId, deploymentId: deleteDeployment.deploymentId },
      {
        onSuccess: () => {
          toast({ variant: 'success', message: 'Deployment deleted' })
          setDeleteDeployment(null)
        },
        onError: (err) => {
          toast({
            variant: 'error',
            message: err instanceof Error ? err.message : 'Failed to delete deployment',
          })
          setDeleteDeployment(null)
        },
      },
    )
  }

  return (
    <>
      <PageHeader
        title="Models"
        description="System model registry"
        actions={
          <Button onClick={() => setShowCreateDialog(true)}>Add Model</Button>
        }
      />

      {isSystemAdmin && suggestions.length > 0 && (
        <div className="mb-6 flex flex-col gap-3 sm:flex-row sm:items-center">
          <Banner
            className="flex-1"
            variant="info"
            title={
              unpricedCount > 0
                ? `${unpricedCount} ${unpricedCount === 1 ? 'model has' : 'models have'} no price and a list price is available`
                : `${differsCount} ${differsCount === 1 ? 'model differs' : 'models differ'} from the current list price`
            }
            description={
              unpricedCount > 0 && differsCount > 0
                ? `${differsCount} ${differsCount === 1 ? 'model differs' : 'models differ'} from the current list price`
                : undefined
            }
          />
          <Button variant="secondary" onClick={() => setShowPriceReview(true)}>
            Review
          </Button>
        </div>
      )}

      {/* Stat cards */}
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-4 mb-6">
        <StatCard
          label="Total Models"
          value={isLoading ? '—' : allModels.length}
          icon={<IconLayers />}
          iconColor="purple"
        />
        <StatCard
          label="Active"
          value={isLoading ? '—' : activeCount}
          icon={<IconActivity />}
          iconColor="green"
        />
        <StatCard
          label="Inactive"
          value={isLoading ? '—' : inactiveCount}
          icon={<IconPauseCircle />}
          iconColor="yellow"
        />
      </div>

      <Table<ModelResponse>
        columns={columns}
        data={allModels}
        keyExtractor={(row) => row.id}
        loading={isLoading}
        emptyMessage="No models configured"
        expandedKeys={expandedModels}
        onToggleExpand={(key) => {
          setExpandedModels((prev) => {
            const next = new Set(prev)
            if (next.has(key)) next.delete(key)
            else next.add(key)
            return next
          })
        }}
        renderExpandedRow={(row) => {
          if (!row.deployments?.length) return null
          const isApi = row.source === 'api'
          return (
            <div className="py-3" style={{ paddingLeft: 'calc(2rem + 1rem + 1rem)' }}>
              {row.deployments?.length ? (
                <table className="min-w-full">
                  <thead>
                    <tr className="border-b border-border/40">
                      <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Deployment</th>
                      <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Provider</th>
                      <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Health</th>
                      <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Base URL</th>
                      <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Weight</th>
                      <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-left">Priority</th>
                      {isApi && (
                        <th className="px-3 py-2 text-[10px] font-medium text-text-tertiary uppercase tracking-wider text-right">Actions</th>
                      )}
                    </tr>
                  </thead>
                  <tbody>
                    {row.deployments.map((dep: DeploymentResponse) => (
                      <tr key={dep.id} className="border-b border-border/20 last:border-b-0">
                        <td className="px-3 py-2 text-sm">
                          <span className="font-mono text-text-secondary">{dep.name}</span>
                        </td>
                        <td className="px-3 py-2 text-sm">
                          <Badge
                            variant={providerBadgeVariant[dep.provider as keyof typeof providerBadgeVariant] ?? 'muted'}
                          >
                            {providerLabels[dep.provider as keyof typeof providerLabels] ?? dep.provider}
                          </Badge>
                        </td>
                        <td className="px-3 py-2 text-sm">
                          <HealthBadge info={healthByName.get(`${row.name}/${dep.name}`)} />
                        </td>
                        <td className="px-3 py-2 text-sm">
                          <span className="text-xs text-text-tertiary font-mono">{dep.base_url}</span>
                        </td>
                        <td className="px-3 py-2 text-sm text-text-secondary">{dep.weight}</td>
                        <td className="px-3 py-2 text-sm text-text-secondary">{dep.priority}</td>
                        {isApi && (
                          <td className="px-3 py-2 text-sm text-right">
                            <div className="flex items-center justify-end gap-1">
                              <button
                                type="button"
                                onClick={() => setEditDeployment({ modelId: row.id, deployment: dep })}
                                title="Edit deployment"
                                aria-label="Edit deployment"
                                className="p-1 rounded text-text-tertiary hover:text-text-primary hover:bg-bg-tertiary transition-colors"
                              >
                                <IconPencil />
                              </button>
                              <button
                                type="button"
                                onClick={() => setDeleteDeployment({ modelId: row.id, deploymentId: dep.id })}
                                title="Delete deployment"
                                aria-label="Delete deployment"
                                className="p-1 rounded text-text-tertiary hover:text-error hover:bg-error/10 transition-colors"
                              >
                                <IconTrash />
                              </button>
                            </div>
                          </td>
                        )}
                      </tr>
                    ))}
                  </tbody>
                </table>
              ) : null}
              {isApi && (
                <div className="mt-2">
                  <button
                    type="button"
                    onClick={() => setEditDeployment({ modelId: row.id, deployment: null })}
                    className="text-xs text-accent hover:text-accent/80 transition-colors"
                  >
                    + Add Deployment
                  </button>
                </div>
              )}
            </div>
          )
        }}
      />

      <CreateModelDialog
        open={showCreateDialog}
        onClose={() => setShowCreateDialog(false)}
      />

      {showPriceReview && (
        <PriceReviewDialog
          open
          onClose={() => setShowPriceReview(false)}
          suggestions={suggestions}
          snapshotDate={suggestionData?.snapshot_date ?? ''}
          info={catalogInfo}
          currency={me?.currency}
        />
      )}

      {editModel !== null && (
        <EditModelDialog
          model={editModel}
          onClose={() => setEditModel(null)}
        />
      )}

      <ConfirmDialog
        open={deleteModelId !== null}
        onClose={() => setDeleteModelId(null)}
        onConfirm={handleDelete}
        title="Delete Model"
        description="Are you sure you want to delete this model? This action cannot be undone. YAML-sourced models must be removed from the config file."
        confirmLabel="Delete"
        loading={deleteModel.isPending}
      />

      {editDeployment !== null && (
        <DeploymentDialog
          modelId={editDeployment.modelId}
          deployment={editDeployment.deployment}
          onClose={() => setEditDeployment(null)}
        />
      )}

      <ConfirmDialog
        open={deleteDeployment !== null}
        onClose={() => setDeleteDeployment(null)}
        onConfirm={handleDeleteDeployment}
        title="Delete Deployment"
        description="Are you sure you want to delete this deployment?"
        confirmLabel="Delete"
        loading={deleteDeploymentMutation.isPending}
      />
    </>
  )
}
