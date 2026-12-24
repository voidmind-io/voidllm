import type { CreateMCPServerParams, MCPServerResponse, UpdateMCPServerParams } from '../../hooks/useMCPServers'

/** The fields of the server form, as typed. */
export interface ServerValues {
  /** Scope and team are chosen on create only. */
  scope: string
  teamId: string
  name: string
  alias: string
  url: string
  authType: string
  authToken: string
  authHeader: string
  tokenUrl: string
  clientId: string
  clientSecret: string
  scopes: string
  registration: string
  protocolVersion: string
  /** The URL and token URL a typed secret was typed for. The URL is empty until one is filled in. */
  secretUrl: string
  secretTokenUrl: string
}

export type SetServerValue = <K extends keyof ServerValues>(field: K, value: ServerValues[K]) => void

/** Why a typed secret is gone. */
export interface SecretNote {
  text: string
  /** The next save is stopped once, so that it cannot go out without the secret unnoticed. */
  stop: boolean
}

export interface ServerErrors {
  scope?: string
  team?: string
  name?: string
  alias?: string
  url?: string
  auth_header?: string
  oauth_client_id?: string
  oauth_client_secret?: string
  oauth_token_url?: string
}

export type ServerSectionId = 'general' | 'authentication'

export function errorCounts(errors: ServerErrors): Partial<Record<ServerSectionId, number>> {
  const counts: Partial<Record<ServerSectionId, number>> = {}
  for (const key of Object.keys(errors) as (keyof ServerErrors)[]) {
    const section: ServerSectionId = key === 'auth_header' || key.startsWith('oauth_') ? 'authentication' : 'general'
    counts[section] = (counts[section] ?? 0) + 1
  }
  return counts
}

export function emptyServer(scope: string): ServerValues {
  return {
    scope,
    teamId: '',
    name: '',
    alias: '',
    url: '',
    authType: 'none',
    authToken: '',
    authHeader: '',
    tokenUrl: '',
    clientId: '',
    clientSecret: '',
    scopes: '',
    registration: 'auto',
    protocolVersion: 'auto',
    secretUrl: '',
    secretTokenUrl: '',
  }
}

/** The client id of an automatic mode is VoidLLM's own, not something to edit. */
export function manualClientId(server: MCPServerResponse): string {
  return server.oauth_client_mode === 'manual' ? (server.oauth_client_id ?? '') : ''
}

/** Stored secrets are never returned, so both secret fields start empty. */
export function valuesFromServer(server: MCPServerResponse): ServerValues {
  return {
    scope: server.scope,
    teamId: server.team_id ?? '',
    name: server.name,
    alias: server.alias,
    url: server.url,
    authType: server.auth_type,
    authToken: '',
    authHeader: server.auth_header ?? '',
    tokenUrl: server.oauth_token_url ?? '',
    clientId: server.auth_type === 'oauth_user' ? manualClientId(server) : (server.oauth_client_id ?? ''),
    clientSecret: '',
    scopes: server.oauth_scopes ?? '',
    registration: server.oauth_client_registration || 'auto',
    protocolVersion: server.protocol_version || 'auto',
    secretUrl: '',
    secretTokenUrl: '',
  }
}

/** Surrounding spaces are never saved, so they are no difference. */
function same(a: string, b: string): boolean {
  return a.trim() === b.trim()
}

/** Takes over a typed value. A secret remembers the destination it was typed for. */
export function withValue<K extends keyof ServerValues>(values: ServerValues, field: K, value: ServerValues[K]): ServerValues {
  const next = { ...values, [field]: value }
  if (field === 'authToken' || field === 'clientSecret') {
    next.secretUrl = value ? next.url.trim() : ''
    next.secretTokenUrl = value ? next.tokenUrl.trim() : ''
  }
  return next
}

export function hasSecret(values: ServerValues): boolean {
  return values.authToken !== '' || values.clientSecret !== ''
}

export function withoutSecrets(values: ServerValues): ServerValues {
  return { ...values, authToken: '', clientSecret: '', secretUrl: '', secretTokenUrl: '' }
}

/**
 * Drops a typed secret whose destination is no longer the one it was typed for.
 * A URL filled in for the first time after the secret becomes its destination.
 * An empty token URL means discovery, so it is a destination like any other.
 */
export function checkSecrets(values: ServerValues): { values: ServerValues; dropped: boolean } {
  if (!hasSecret(values)) return { values, dropped: false }
  const url = values.url.trim()
  const tokenUrl = values.authType === 'oauth' ? values.tokenUrl.trim() : ''
  const moved =
    (values.secretUrl !== '' && url !== values.secretUrl) ||
    (values.authType === 'oauth' && tokenUrl !== values.secretTokenUrl)
  if (moved) return { values: withoutSecrets(values), dropped: true }
  return {
    values: { ...values, secretUrl: values.secretUrl || url },
    dropped: false,
  }
}

/**
 * Switches the auth type. A typed secret belongs to the type it was typed for,
 * so it is dropped. A new server also drops the settings the next type has no
 * field for; an existing one keeps them, so that switching back restores them.
 */
export function withAuthType(values: ServerValues, authType: string, creating: boolean): ServerValues {
  if (authType === values.authType) return values
  const next = { ...values, authType, authToken: '', clientSecret: '' }
  if (creating) {
    if (authType !== 'oauth') next.tokenUrl = ''
    if (authType !== 'oauth' && authType !== 'oauth_user') {
      next.clientId = ''
      next.scopes = ''
    }
  }
  return next
}

/** Switches the scope of a new server, leaving an auth type the scope does not offer. */
export function withScope(values: ServerValues, scope: string, sharedOAuthUserAllowed: boolean): ServerValues {
  const next = { ...values, scope, teamId: '' }
  const unavailable =
    (scope === 'user' && values.authType === 'oauth') ||
    (scope !== 'user' && values.authType === 'oauth_user' && !sharedOAuthUserAllowed)
  return unavailable ? withAuthType(next, 'none', true) : next
}

function validateCommon(values: ServerValues): ServerErrors {
  const next: ServerErrors = {}
  if (!values.name.trim()) next.name = 'Name is required'
  if (!values.alias.trim()) next.alias = 'Alias is required'
  if (!values.url.trim()) next.url = 'URL is required'
  if (values.authType === 'header' && !values.authHeader.trim()) {
    next.auth_header = 'Header name is required for custom header auth'
  }
  return next
}

/** What the API requires when a server is created with, or switched to, client credentials. */
function validateClientCredentials(values: ServerValues): ServerErrors {
  const next: ServerErrors = {}
  if (!values.clientId.trim()) next.oauth_client_id = 'Client ID is required'
  if (!values.clientSecret.trim()) next.oauth_client_secret = 'Client secret is required'
  return next
}

function validateTokenUrl(values: ServerValues): ServerErrors {
  const tokenUrl = values.tokenUrl.trim()
  return tokenUrl && !tokenUrl.startsWith('https://') ? { oauth_token_url: 'Token URL must use HTTPS' } : {}
}

export function validateCreate(values: ServerValues): ServerErrors {
  const next = validateCommon(values)
  if (!values.scope) next.scope = 'Scope is required'
  if (values.scope === 'team' && !values.teamId) next.team = 'Team is required'
  if (values.authType === 'oauth_user' && values.clientSecret.trim() && !values.clientId.trim()) {
    next.oauth_client_id = 'Client ID is required when a client secret is set'
  }
  if (values.authType === 'oauth') Object.assign(next, validateClientCredentials(values), validateTokenUrl(values))
  return next
}

export function validateEdit(values: ServerValues, server: MCPServerResponse): ServerErrors {
  const next = validateCommon(values)
  const manual = manualClientId(server)
  if (values.authType === 'oauth_user' && values.clientSecret.trim() && !values.clientId.trim() && !manual) {
    next.oauth_client_id = 'Client ID is required when a client secret is set'
  }
  if (values.authType === 'oauth_user' && manual && !values.clientId.trim()) {
    next.oauth_client_id = 'The client ID cannot be cleared here. Use "Use automatic client registration" under Advanced.'
  }
  if (values.authType === 'oauth') {
    if (server.auth_type !== 'oauth') {
      Object.assign(next, validateClientCredentials(values), validateTokenUrl(values))
    } else {
      if ((server.oauth_client_id ?? '').trim() && !values.clientId.trim()) next.oauth_client_id = 'Client ID is required'
      if (!same(values.tokenUrl, server.oauth_token_url ?? '')) Object.assign(next, validateTokenUrl(values))
    }
  }
  return next
}

export function buildCreate(values: ServerValues): CreateMCPServerParams {
  const { authType } = values
  const params: CreateMCPServerParams = {
    name: values.name.trim(),
    alias: values.alias.trim(),
    url: values.url.trim(),
    auth_type: authType,
    protocol_version: values.protocolVersion,
  }
  if ((authType === 'bearer' || authType === 'header') && values.authToken.trim()) {
    params.auth_token = values.authToken.trim()
  }
  if (authType === 'header' && values.authHeader.trim()) {
    params.auth_header = values.authHeader.trim()
  }
  if (authType === 'oauth') {
    if (values.tokenUrl.trim()) params.oauth_token_url = values.tokenUrl.trim()
    if (values.clientId.trim()) params.oauth_client_id = values.clientId.trim()
    if (values.clientSecret.trim()) params.oauth_client_secret = values.clientSecret.trim()
    if (values.scopes.trim()) params.oauth_scopes = values.scopes.trim()
  }
  if (authType === 'oauth_user') {
    params.oauth_client_registration = values.registration
    if (values.clientId.trim()) params.oauth_client_id = values.clientId.trim()
    if (values.clientSecret.trim()) params.oauth_client_secret = values.clientSecret.trim()
    if (values.scopes.trim()) params.oauth_scopes = values.scopes.trim()
  }
  return params
}

/** The PATCH body: only what differs from the stored server. */
export function buildPatch(values: ServerValues, server: MCPServerResponse): UpdateMCPServerParams {
  const { authType } = values
  const url = values.url.trim()
  const params: UpdateMCPServerParams = {}

  if (!same(values.name, server.name)) params.name = values.name.trim()
  if (!same(values.alias, server.alias)) params.alias = values.alias.trim()
  if (!same(url, server.url)) params.url = url
  if (authType !== server.auth_type) params.auth_type = authType
  if ((authType === 'bearer' || authType === 'header') && values.authToken.trim()) {
    params.auth_token = values.authToken.trim()
    // New credentials are always written together with the destination they are for.
    params.url = url
  }
  if (authType === 'header' && !same(values.authHeader, server.auth_header ?? '')) {
    params.auth_header = values.authHeader.trim() || undefined
  }
  if (authType === 'oauth') {
    if (!same(values.tokenUrl, server.oauth_token_url ?? '')) {
      params.oauth_token_url = values.tokenUrl.trim()
    }
    // The API wants the client ID on every switch to client credentials.
    if (authType !== server.auth_type || !same(values.clientId, server.oauth_client_id ?? '')) {
      params.oauth_client_id = values.clientId.trim()
    }
    if (values.clientSecret.trim()) {
      params.oauth_client_secret = values.clientSecret.trim()
      params.url = url
      params.oauth_token_url = values.tokenUrl.trim()
    }
    if (!same(values.scopes, server.oauth_scopes ?? '')) {
      // An empty string is sent on purpose: it clears the scopes.
      params.oauth_scopes = values.scopes.trim()
    }
  }
  if (authType === 'oauth_user') {
    if (!same(values.clientId, manualClientId(server))) {
      params.oauth_client_id = values.clientId.trim()
    }
    if (values.clientSecret.trim()) {
      params.oauth_client_secret = values.clientSecret.trim()
      // New credentials are always written together with the destination they are for.
      params.url = url
    }
    if (!same(values.scopes, server.oauth_scopes ?? '')) {
      // An empty string is sent on purpose: it clears the scopes.
      params.oauth_scopes = values.scopes.trim()
    }
    if (values.registration !== (server.oauth_client_registration || 'auto')) {
      params.oauth_client_registration = values.registration
    }
  }
  if (values.protocolVersion !== (server.protocol_version || 'auto')) {
    params.protocol_version = values.protocolVersion
  }
  return params
}

/** How many settings a save would change. A destination repeated beside a new credential is not one. */
export function changeCount(values: ServerValues, server: MCPServerResponse): number {
  return Object.keys(buildPatch(values, server)).filter((key) => {
    if (key === 'url') return !same(values.url, server.url)
    if (key === 'oauth_token_url') return !same(values.tokenUrl, server.oauth_token_url ?? '')
    if (key === 'oauth_client_id' && values.authType === 'oauth') {
      return !same(values.clientId, server.oauth_client_id ?? '')
    }
    return true
  }).length
}

export interface CredentialState {
  destinationChanged: boolean
  /** A stored token stays when the field is left empty. */
  tokenKept: boolean
  secretKept: boolean
  /** Saving removes a stored credential. */
  removed: boolean
}

export function credentialState(values: ServerValues, server: MCPServerResponse): CredentialState {
  const { authType } = values
  const serverUsesToken = server.auth_type === 'bearer' || server.auth_type === 'header'
  const hasStoredToken = server.has_auth_token ?? serverUsesToken
  const hasStoredSecret = server.has_oauth_client_secret ?? server.auth_type === 'oauth'
  const destinationChanged =
    !same(values.url, server.url) ||
    (authType === 'oauth' && !same(values.tokenUrl, server.oauth_token_url ?? ''))
  const tokenKept = hasStoredToken && (authType === 'bearer' || authType === 'header')
  const secretKept = hasStoredSecret && (authType === 'oauth' || authType === 'oauth_user')
  const removed =
    (hasStoredToken && (!tokenKept || destinationChanged)) ||
    (hasStoredSecret && (!secretKept || destinationChanged))
  return { destinationChanged, tokenKept, secretKept, removed }
}

/**
 * Takes over server changes into every field the user has not touched. A typed
 * secret is dropped when the destination, auth type or client changed on the
 * server: it must not be saved for one the user has not seen.
 */
export function mergeValues(
  draft: ServerValues,
  before: MCPServerResponse,
  after: MCPServerResponse,
): { values: ServerValues; secretDropped: boolean } {
  const old = valuesFromServer(before)
  const fresh = valuesFromServer(after)
  const values: ServerValues = { ...draft }
  for (const key of Object.keys(draft) as (keyof ServerValues)[]) {
    if (same(draft[key], old[key])) values[key] = fresh[key]
  }
  const moved =
    !same(old.url, fresh.url) ||
    !same(old.tokenUrl, fresh.tokenUrl) ||
    old.authType !== fresh.authType ||
    !same(old.clientId, fresh.clientId)
  const secretDropped = moved && hasSecret(draft)
  return { values: secretDropped ? withoutSecrets(values) : values, secretDropped }
}
