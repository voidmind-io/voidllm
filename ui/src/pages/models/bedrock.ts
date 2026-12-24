import type { SelectOption } from '../../components/ui/Select'

export type BedrockAuth = 'api_key' | 'iam'

export const BEDROCK_AUTH_OPTIONS: SelectOption[] = [
  { value: 'api_key', label: 'API key' },
  { value: 'iam', label: 'IAM role (AWS credential chain)' },
]

const BEDROCK_ROLE_ARN_PATTERN = /^arn:aws[a-z-]*:iam::\d{12}:role\/[\w+=,.@/-]+$/
const BEDROCK_ROLE_ARN_ERROR = 'Role ARN must look like arn:aws:iam::123456789012:role/name'

export function toBedrockAuth(value: string | undefined): BedrockAuth {
  return value === 'iam' ? 'iam' : 'api_key'
}

export function validateRoleArn(auth: BedrockAuth, roleArn: string): string | undefined {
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
export const BEDROCK_REGION_PATTERN = /^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$/
// Mirrors bedrockVPCEndpointRe in internal/provider/bedrock.go.
const BEDROCK_VPC_ENDPOINT_PATTERN = /^vpce-[a-z0-9]+(-[a-z0-9]+)*$/

export function normalizeBedrockRegion(region: string): string {
  return region.trim().toLowerCase()
}

export function validateBedrockRegion(region: string): string | undefined {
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

export function validateBedrockEndpoint(auth: BedrockAuth, region: string, baseUrl: string): string | undefined {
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

export const BEDROCK_API_KEY_ERROR = 'API key is required when authentication is set to API key'

export const BEDROCK_CHAT_ONLY_ERROR = 'Bedrock supports chat models only'
