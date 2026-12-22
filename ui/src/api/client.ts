import { announceSessionChange, clearSession, sessionToken } from '../lib/session'
import { LOCAL_STORAGE_KEY } from '../lib/constants'
import { queryClient } from '../lib/queryClient'
import { loginUrlWithNext } from '../lib/nextPath'

const DEFAULT_TIMEOUT_MS = 15_000

/** Error thrown for non-OK API responses, carrying the HTTP status and, when the server sent one, its error code. */
export class ApiError extends Error {
  status: number
  code?: string
  /** Extra string fields the server attached to the error, when any. */
  details?: Record<string, string>

  constructor(status: number, message: string, code?: string, details?: Record<string, string>) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.details = details
  }
}

/** Request options; timeoutMs defaults to 15s, null disables the timeout. */
export type ApiClientOptions = RequestInit & { timeoutMs?: number | null }

const apiClient = async <T>(endpoint: string, options?: ApiClientOptions): Promise<T> => {
  const { timeoutMs, signal: callerSignal, ...init } = options ?? {}
  const key = sessionToken()

  const timeoutSignal =
    timeoutMs === null ? null : AbortSignal.timeout(timeoutMs ?? DEFAULT_TIMEOUT_MS)
  const signals: AbortSignal[] = []
  if (callerSignal) signals.push(callerSignal)
  if (timeoutSignal) signals.push(timeoutSignal)
  const signal =
    signals.length === 0 ? undefined : signals.length === 1 ? signals[0] : AbortSignal.any(signals)

  const wrapAbort = (err: unknown): unknown =>
    callerSignal?.aborted !== true && timeoutSignal?.aborted === true
      ? new ApiError(0, 'Request timed out')
      : err

  // Nothing may be sent, cached or reported once storage holds another session.
  // With a signed-in tree to remount, the call never settles, so no caller of
  // the old session runs on and shows an error.
  const sessionChanged = () => (localStorage.getItem(LOCAL_STORAGE_KEY) ?? '') !== key
  const abandon = (): Promise<never> =>
    announceSessionChange()
      ? new Promise<never>(() => {})
      : Promise.reject(new ApiError(0, 'Session changed'))
  if (sessionChanged()) return abandon()

  let res: Response
  try {
    res = await fetch(`/api/v1${endpoint}`, {
      ...init,
      signal,
      headers: {
        'Content-Type': 'application/json',
        Authorization: `Bearer ${key}`,
        ...init.headers,
      },
    })
  } catch (err) {
    if (sessionChanged()) return abandon()
    throw wrapAbort(err)
  }

  if (sessionChanged()) return abandon()

  if (res.status === 401) {
    clearSession(key)
    queryClient.clear()
    window.location.href = loginUrlWithNext()
    throw new ApiError(401, 'Session expired')
  }

  if (!res.ok) {
    let error: unknown
    try {
      error = await res.json()
    } catch (err) {
      if (wrapAbort(err) !== err) throw wrapAbort(err)
      error = { error: { message: res.statusText } }
    }
    if (sessionChanged()) return abandon()
    const body = error as { error?: { message?: string; code?: string; details?: Record<string, string> } }
    throw new ApiError(res.status, body?.error?.message ?? 'Unknown error', body?.error?.code, body?.error?.details)
  }

  if (res.status === 204) {
    // DELETE endpoints return no body. Callers must use apiClient<void>().
    return undefined as T
  }

  let data: T
  try {
    data = (await res.json()) as T
  } catch (err) {
    throw wrapAbort(err)
  }
  if (sessionChanged()) return abandon()
  return data
}

export default apiClient
