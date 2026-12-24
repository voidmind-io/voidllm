import type { SelectOption } from '../../components/ui/Select'
import type { ProviderKey } from '../../lib/providers'
import { PATTERN_PROVIDERS_BLOCKED, patternPrefix } from '../../lib/modelPattern'

export const providerLabels: Record<ProviderKey, string> = {
  openai: 'OpenAI',
  anthropic: 'Anthropic',
  azure: 'Azure',
  bedrock: 'AWS Bedrock',
  vllm: 'vLLM',
  ollama: 'Ollama',
  custom: 'Custom',
}

export const PROVIDER_OPTIONS = [
  { value: 'openai', label: 'OpenAI' },
  { value: 'anthropic', label: 'Anthropic' },
  { value: 'azure', label: 'Azure' },
  { value: 'bedrock', label: 'AWS Bedrock' },
  { value: 'vllm', label: 'vLLM' },
  { value: 'ollama', label: 'Ollama' },
  { value: 'custom', label: 'Custom' },
]

export function providerOptionsFor(pattern: boolean): SelectOption[] {
  return PROVIDER_OPTIONS.map((o) => ({
    ...o,
    disabled: pattern && PATTERN_PROVIDERS_BLOCKED.includes(o.value),
  }))
}

export const PATTERN_PROVIDER_HINT =
  'Pattern entries are not available for Azure and AWS Bedrock, which map to a fixed deployment or model id.'

export function patternHelp(name: string): string {
  return `Matches any model id starting with '${patternPrefix(name)}'. The requested id is sent to the provider.`
}

export const MODEL_TYPE_OPTIONS = [
  { value: 'chat', label: 'Chat' },
  { value: 'embedding', label: 'Embedding' },
  { value: 'reranking', label: 'Reranking' },
  { value: 'completion', label: 'Completion' },
  { value: 'image', label: 'Image Generation' },
  { value: 'audio_transcription', label: 'Audio Transcription' },
  { value: 'tts', label: 'Text to Speech' },
]

export const STRATEGY_OPTIONS = [
  { value: 'round-robin', label: 'Round Robin' },
  { value: 'least-latency', label: 'Least Latency' },
  { value: 'weighted', label: 'Weighted' },
  { value: 'priority', label: 'Priority' },
]

// Tri-state: 'default' maps to undefined (omit from request), 'true' / 'false' map to boolean.
export const DROP_PARAM_OPTIONS = [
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

export function sameSet(a: string[], b: string[]): boolean {
  return a.length === b.length && [...a].sort().join(',') === [...b].sort().join(',')
}

export const PII_FILTER_OPTIONS = [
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
export function piiFilterToParam(value: string): boolean | undefined {
  if (value === 'true') return true
  if (value === 'false') return false
  return undefined
}

/** Converts an API boolean (or undefined/null) to the Select string value. */
export function piiFilterFromResponse(value: boolean | undefined | null): string {
  if (value === true) return 'true'
  if (value === false) return 'false'
  return 'default'
}

export const FUNCTIONAL_PROBE_ON_OFF = [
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

export const FUNCTIONAL_PROBE_OPTIONS = [
  {
    value: 'default',
    label: 'Default (follow global setting)',
    description: 'Probed only when functional health probes are enabled globally.',
  },
  ...FUNCTIONAL_PROBE_ON_OFF,
]

export const FUNCTIONAL_PROBE_DEPLOYMENT_OPTIONS = [
  {
    value: 'default',
    label: 'Default (follow model setting)',
    description: "Follows the model's setting, or the global setting if the model has none.",
  },
  ...FUNCTIONAL_PROBE_ON_OFF,
]

export const FUNCTIONAL_PROBE_HELP =
  'Functional probes send real requests to the upstream, which are billed by paid providers. Turn them off for paid models. The global health check setting stays the master switch.'

/** Computes the functional_probe patch value for an update: undefined when unchanged, null to clear. */
export function functionalProbePatch(
  selected: string,
  current: boolean | null | undefined,
): boolean | null | undefined {
  const next = piiFilterToParam(selected)
  if (next === (current ?? undefined)) return undefined
  return next ?? null
}

export const typeLabels: Record<string, string> = {
  chat: 'Chat',
  embedding: 'Embedding',
  reranking: 'Reranking',
  completion: 'Completion',
  image: 'Image',
  audio_transcription: 'Audio',
  tts: 'TTS',
}

export const typeBadgeVariant: Record<string, 'default' | 'info' | 'muted' | 'success' | 'warning'> = {
  chat: 'default',
  embedding: 'info',
  reranking: 'info',
  completion: 'muted',
  image: 'success',
  audio_transcription: 'warning',
  tts: 'warning',
}

export const BASE_URL_PLACEHOLDERS: Record<string, string> = {
  openai: 'https://api.openai.com/v1',
  anthropic: 'https://api.anthropic.com',
  azure: 'https://<resource>.openai.azure.com',
  bedrock: 'Optional - defaults to https://bedrock-runtime.<region>.amazonaws.com',
  vllm: 'http://localhost:8000/v1',
  ollama: 'http://localhost:11434/v1',
  custom: 'https://your-endpoint/v1',
}
