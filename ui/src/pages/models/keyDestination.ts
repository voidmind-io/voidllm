/**
 * Whether a change of provider or address leaves a stored upstream API key
 * without an owner. This only helps the person at the form: the server decides,
 * with NewDestination in internal/provider/destination.go.
 */
import { ApiError } from '../../api/client'
import { BEDROCK_REGION_PATTERN, normalizeBedrockRegion, type BedrockAuth } from './bedrock'

export const KEY_AGAIN_ERROR = 'Enter the API key again. The stored key belongs to the previous provider or address.'

export const SERVER_CHANGED_ERROR = 'The address changed meanwhile. Enter the API key again.'

const DEFAULT_PORTS: Record<string, string> = { http: '80', https: '443' }

const lowerAscii = (s: string) => s.replace(/[A-Z]/g, (c) => c.toLowerCase())

/** A host in lower case. The zone of an IPv6 address is case sensitive and is left alone. */
function lowerHost(host: string): string {
  const zone = host.includes(':') ? host.indexOf('%') : -1
  if (zone < 0) return lowerAscii(host)
  // The closing bracket follows the zone and has no case.
  return lowerAscii(host.slice(0, zone)) + host.slice(zone)
}

/**
 * A host percent-decoded as Go does it, or null where Go rejects the URL:
 * outside of an IPv6 zone only non-ASCII bytes and "%25" may be escaped.
 */
function decodeHost(host: string): string | null {
  const zone = host.startsWith('[') ? host.indexOf('%25') : -1
  if (/%(?![89a-f][0-9a-f]|25)/i.test(zone < 0 ? host : host.slice(0, zone))) return null
  try {
    return decodeURIComponent(host)
  } catch {
    return host
  }
}

/**
 * Path, query and fragment as typed: nothing is decoded or cleaned. Trailing
 * slashes do not count, unless there is a query or fragment.
 */
function comparedPath(path: string): string {
  if (/[?#]/.test(path)) return path
  let end = path.length
  while (path[end - 1] === '/') end--
  return path.slice(0, end)
}

/**
 * The address of a URL: scheme, host, port and path, without user name and
 * password. Anything without a scheme and host is kept as it is.
 */
function address(url: string): string {
  const match = /^([a-z][a-z0-9+.-]*):\/\/([^/?#]*)/i.exec(url)
  if (!match) return url
  const authority = match[2].slice(match[2].lastIndexOf('@') + 1)
  const parts = /^(\[[^\]]*\]|[^:[\]]*)(?::(\d*))?$/.exec(authority)
  if (!parts || !parts[1] || parts[1] === '[]') return url
  const host = decodeHost(parts[1])
  if (host === null) return url
  const scheme = lowerAscii(match[1])
  const port = parts[2]?.replace(/^0+(?=\d)/, '') || DEFAULT_PORTS[scheme] || ''
  return `${scheme}://${lowerHost(host)}:${port}${comparedPath(url.slice(match[0].length))}`
}

/** Identifies the address a key is sent to. The region counts for Bedrock without a URL only. */
export function destinationOf(provider: string, baseUrl: string, region: string): string {
  const regional =
    provider === 'bedrock' && BEDROCK_REGION_PATTERN.test(region) ? `https://bedrock-runtime.${region}.amazonaws.com` : ''
  return `${provider} ${address(baseUrl || regional)}`
}

/** What a stored model or deployment says about itself. */
export interface StoredDestination {
  provider: string
  base_url?: string
  region?: string
  has_api_key: boolean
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
  /** The destination that replaced the one a key or the choice was entered for. */
  changedUnder: string
}

export interface KeyState {
  target: string
  /** A key is stored: the entry says so, or the server has just asked for it. */
  stored: boolean
  /** The provider or address differs from the one the stored key belongs to. */
  movedFromStored: boolean
  /** "Save without a key" can be offered. Bedrock with API key authentication needs one. */
  canRemove: boolean
  /** The stored key is removed by this save. */
  remove: boolean
  /** Saving has to wait for a key or the choice to remove it. */
  missing: boolean
  /** What the key field says while it is missing. */
  error: string
}

/** The destination the form shows. A URL is sent without surrounding spaces. */
function targetOf(v: KeyValues, keptUrl: string): string {
  return destinationOf(v.provider, v.baseUrl.trim() || keptUrl.trim(), normalizeBedrockRegion(v.region))
}

/**
 * A typed key, and the choice to save without one, belong to the destination on
 * the screen at that time. When fresh server data changes it, both are dropped.
 */
export function keepKeyWithDestination<T extends KeyValues>(
  before: T,
  after: T,
  keptBefore = '',
  keptAfter = '',
): T {
  const old = targetOf(before, keptBefore)
  const target = targetOf(after, keptAfter)
  const entered = before.apiKey.trim() || before.removeKeyFor === old || before.changedUnder === old
  if (old === target || !entered) return after
  return { ...after, apiKey: '', removeKeyFor: '', changedUnder: target }
}

/** keptUrl is what an empty URL field stands for. */
export function keyState(v: KeyValues, stored: StoredDestination, keptUrl = ''): KeyState {
  const target = targetOf(v, keptUrl)
  const isBedrock = v.provider === 'bedrock'
  // A key can be stored after the entry was read; the server's refusal says so.
  const refused = v.refusedFor === target
  const hasKey = stored.has_api_key || refused
  const moved = target !== destinationOf(stored.provider, stored.base_url?.trim() ?? '', stored.region ?? '')
  const changed = v.changedUnder === target
  const asking =
    !(isBedrock && v.bedrockAuth === 'iam') && !v.apiKey.trim() && (refused || changed || (hasKey && moved))
  const canRemove = asking && !isBedrock && hasKey
  const remove = canRemove && v.removeKeyFor === target
  const error = changed ? SERVER_CHANGED_ERROR : KEY_AGAIN_ERROR
  return { target, stored: hasKey, movedFromStored: hasKey && moved, canRemove, remove, missing: asking && !remove, error }
}

export function isKeyRequired(err: unknown): boolean {
  return err instanceof ApiError && err.status === 400 && err.code === 'api_key_required'
}

/** Other conflicts, such as a name that is taken, keep their own message. */
export function isDestinationConflict(err: unknown): boolean {
  return err instanceof ApiError && err.status === 409 && err.message.includes('destination changed')
}
