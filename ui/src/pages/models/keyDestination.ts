/**
 * Whether a change of provider or server leaves a stored upstream API key
 * without an owner. This only helps the person at the form: the server decides,
 * with NewDestination in internal/provider/destination.go.
 */
import { ApiError } from '../../api/client'
import { normalizeBedrockRegion, type BedrockAuth } from './bedrock'

export const KEY_AGAIN_ERROR = 'Enter the API key again. The stored key belongs to the previous provider or server.'

const DEFAULT_PORTS: Record<string, string> = { http: '80', https: '443' }

const lowerAscii = (s: string) => s.replace(/[A-Z]/g, (c) => c.toLowerCase())

/** Scheme, host and port of a URL. Anything without a scheme and host is kept as it is. */
function origin(url: string): string {
  const match = /^([a-z][a-z0-9+.-]*):\/\/([^/?#]*)/i.exec(url)
  if (!match) return url
  const authority = match[2].slice(match[2].lastIndexOf('@') + 1)
  const parts = /^(\[[^\]]*\]|[^:[\]]*)(?::(\d*))?$/.exec(authority)
  if (!parts || !parts[1]) return url
  const scheme = lowerAscii(match[1])
  return `${scheme}://${lowerAscii(parts[1])}:${parts[2] || DEFAULT_PORTS[scheme] || ''}`
}

/** Identifies the server a key is sent to. The region counts for Bedrock without a URL only. */
export function destinationOf(provider: string, baseUrl: string, region: string): string {
  const regional = provider === 'bedrock' && region ? `https://bedrock-runtime.${region}.amazonaws.com` : ''
  return `${provider} ${origin(baseUrl || regional)}`
}

/** What a stored model or deployment says about itself. */
export interface StoredDestination {
  provider: string
  base_url?: string
  region?: string
  bedrock_auth?: string
}

/** What the form holds. */
export interface KeyValues {
  provider: string
  baseUrl: string
  region: string
  apiKey: string
  bedrockAuth: BedrockAuth
  /** The destination for which "Save without a key" was chosen. */
  removeKeyFor: string
  /** The destination for which the server asked for the key again. */
  refusedFor: string
}

export interface KeyState {
  target: string
  /** "Save without a key" can be offered. Bedrock with API key authentication needs one. */
  canRemove: boolean
  /** The stored key is removed by this save. */
  remove: boolean
  /** Saving has to wait for a key or the choice to remove it. */
  missing: boolean
}

/**
 * The server does not say whether a key is stored, so one is assumed unless the
 * entry uses Bedrock with IAM. keptUrl is what an empty URL field stands for.
 */
export function keyState(v: KeyValues, stored: StoredDestination, keptUrl = ''): KeyState {
  const target = destinationOf(v.provider, v.baseUrl.trim() || keptUrl, normalizeBedrockRegion(v.region))
  const isBedrock = v.provider === 'bedrock'
  const mayBeStored = !(stored.provider === 'bedrock' && stored.bedrock_auth === 'iam')
  const moved = target !== destinationOf(stored.provider, stored.base_url ?? '', stored.region ?? '')
  const asking =
    !(isBedrock && v.bedrockAuth === 'iam') &&
    !v.apiKey.trim() &&
    ((mayBeStored && moved) || v.refusedFor === target)
  const canRemove = asking && !isBedrock
  const remove = canRemove && v.removeKeyFor === target
  return { target, canRemove, remove, missing: asking && !remove }
}

export function isKeyRequired(err: unknown): boolean {
  return err instanceof ApiError && err.status === 400 && err.code === 'api_key_required'
}

/** Other conflicts, such as a name that is taken, keep their own message. */
export function isDestinationConflict(err: unknown): boolean {
  return err instanceof ApiError && err.status === 409 && err.message.includes('destination changed')
}
