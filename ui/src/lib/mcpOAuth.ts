/** Messages for the fixed failure codes the OAuth callback redirect carries. */
export const OAUTH_CALLBACK_MESSAGES: Record<string, string> = {
  invalid_state:
    'The sign-in request is invalid, expired or was already used. Start the sign-in again.',
  browser_mismatch:
    'The sign-in has to be finished in the same browser that started it. Start it again from this browser.',
  access_denied: 'Access was declined, so the account was not connected.',
  provider_error: 'The authorization server reported an error. Try again later.',
  issuer_mismatch:
    'The response came from an unexpected authorization server and was rejected. Start the sign-in again.',
  exchange_failed: 'The authorization server did not accept the sign-in. Try again.',
  server_unavailable: 'This MCP server is gone, disabled or no longer available to you.',
  server_changed:
    'The OAuth configuration of the server changed while you were signing in. Start the sign-in again.',
  internal_error: 'VoidLLM could not store the connection. Try again.',
  rate_limited: 'Too many sign-in attempts. Wait a moment and try again.',
}

export const OAUTH_CONNECTED_MESSAGE = 'Account connected'

/** Returns the user-facing message for an error code, with a generic one for unknown codes. */
export function oauthCallbackMessage(code: string | null): string {
  if (code && Object.prototype.hasOwnProperty.call(OAUTH_CALLBACK_MESSAGES, code)) {
    return OAUTH_CALLBACK_MESSAGES[code]
  }
  return 'The sign-in could not be completed. Try again.'
}

/** Label for a connection status. */
export function connectionStatusLabel(status: string): string {
  if (status === 'connected') return 'Connected'
  if (status === 'refresh_failed') return 'Needs reconnect'
  return 'Not connected'
}

/** Badge variant for a connection status. */
export function connectionStatusVariant(status: string): 'success' | 'warning' | 'muted' {
  if (status === 'connected') return 'success'
  if (status === 'refresh_failed') return 'warning'
  return 'muted'
}

export const OAUTH_NOT_CONNECTED_MESSAGE =
  'The sign-in finished, but the account is not connected yet. Check the status and try again.'
