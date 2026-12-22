import { requestToken } from '../lib/session'

const LOGOUT_TIMEOUT_MS = 3000

/**
 * Best-effort server-side logout. Uses fetch directly (not apiClient) so the
 * client's 401 handler does not fire mid-logout. All failures are swallowed so
 * local logout always proceeds.
 */
export async function logoutRequest(): Promise<void> {
  const token = requestToken()
  if (token === null) return
  try {
    await fetch('/api/v1/auth/logout', {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Authorization: `Bearer ${token}`,
      },
      signal: AbortSignal.timeout(LOGOUT_TIMEOUT_MS),
    })
  } catch {
    // Ignored on purpose: the client clears its session regardless.
  }
}
