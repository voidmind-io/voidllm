import { announceSessionChange, clearSession, SessionEndedError, sessionToken } from '../lib/session'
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

export { SessionEndedError }

/** Request options; timeoutMs defaults to 15s, null disables the timeout. */
export type ApiClientOptions = RequestInit & { timeoutMs?: number | null }

/**
 * Sends one request with the session of this page and hands the OK response to
 * read. Nothing is returned once the session has changed.
 */
const request = async <T>(
  endpoint: string,
  options: ApiClientOptions | undefined,
  read: (res: Response) => Promise<T>,
): Promise<T> => {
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

  // Nothing may be sent or cached once storage holds another session.
  const sessionChanged = () => (localStorage.getItem(LOCAL_STORAGE_KEY) ?? '') !== key
  const abandon = (): Promise<never> => {
    announceSessionChange()
    return Promise.reject(new SessionEndedError())
  }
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

  let data: T
  try {
    data = await read(res)
  } catch (err) {
    throw wrapAbort(err)
  }
  if (sessionChanged()) return abandon()
  return data
}

const apiClient = <T>(endpoint: string, options?: ApiClientOptions): Promise<T> =>
  request(endpoint, options, async (res) => {
    // DELETE endpoints return no body. Callers must use apiClient<void>().
    if (res.status === 204) return undefined as T
    return (await res.json()) as T
  })

/** For answers without a body whose status says something, such as 202 instead of 204. */
export const apiStatus = (endpoint: string, options?: ApiClientOptions): Promise<number> =>
  request(endpoint, options, (res) => Promise.resolve(res.status))

/** A file sent by the server, with the name it chose. */
export interface Download {
  blob: Blob
  filename: string | undefined
}

/** Fetches a file with the same session rules as every other request. */
export const apiDownload = (endpoint: string, options?: ApiClientOptions): Promise<Download> =>
  request(endpoint, options, async (res) => ({
    blob: await res.blob(),
    filename: /filename="([^"]+)"/.exec(res.headers.get('Content-Disposition') ?? '')?.[1],
  }))

export default apiClient
