import { LOCAL_STORAGE_KEY } from '../lib/constants'
import { clearSession } from '../lib/session'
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
  const key = localStorage.getItem(LOCAL_STORAGE_KEY) ?? ''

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

  // A response that belongs to another session must neither reach the cache
  // nor end the new session.
  const assertSameSession = () => {
    if ((localStorage.getItem(LOCAL_STORAGE_KEY) ?? '') !== key) {
      throw new ApiError(0, 'Session changed')
    }
  }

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
    throw wrapAbort(err)
  }

  assertSameSession()

  if (res.status === 401) {
    clearSession()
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
  assertSameSession()
  return data
}

export default apiClient
