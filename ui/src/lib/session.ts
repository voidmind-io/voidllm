import { LOCAL_STORAGE_KEY, SESSION_EXPIRY_KEY } from './constants'

/** Largest delay setTimeout accepts (about 24.8 days). */
const MAX_TIMEOUT_MS = 2_147_483_647

// The token of the session this page is showing. Another tab can replace the
// stored one at any time, so requests must not read it from storage.
let bound: string | null = null
const listeners = new Set<() => void>()
// Counts every change of the binding made by this page.
let epoch = 0

export const SESSION_ENDED_MESSAGE = 'Your session changed. Nothing was sent.'

/** A request or write that belongs to a session this page no longer has. */
export class SessionEndedError extends Error {
  constructor() {
    super(SESSION_ENDED_MESSAGE)
    this.name = 'SessionEndedError'
  }
}

/**
 * Captures the current session. The returned check is true once it has been
 * replaced or removed, and stays true for this capture.
 */
export function captureSession(): () => boolean {
  const owner = epoch
  return () => epoch !== owner || !isSessionCurrent()
}

const storedToken = () => localStorage.getItem(LOCAL_STORAGE_KEY) ?? ''

/** The token this page is bound to, taken from storage on first use. */
export function sessionToken(): string {
  bound ??= storedToken()
  return bound
}

/** Adopts the stored token. Only call together with dropping all cached data. */
export function bindSession(): void {
  bound = storedToken()
  epoch++
}

/** Forgets the binding, so that tests start like a fresh page load. */
export function resetSessionBinding(): void {
  bound = null
}

/** False once storage holds another token (or none) than the page is bound to. */
export function isSessionCurrent(): boolean {
  return storedToken() === sessionToken()
}

/** Registers the signed-in tree, which remounts when the session changes. */
export function onSessionChange(listener: () => void): () => void {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

/** Tells the signed-in tree, if one is mounted, to check the session. */
export function announceSessionChange(): void {
  queueMicrotask(() => listeners.forEach((listener) => listener()))
}

/** The token to send with a request, or null when the request must not be sent. */
export function requestToken(): string | null {
  if (isSessionCurrent()) return sessionToken()
  announceSessionChange()
  return null
}

/** Stores the session token and its expiry (when known). */
export function storeSession(token: string, expiresAt?: string): void {
  localStorage.setItem(LOCAL_STORAGE_KEY, token)
  if (expiresAt) {
    localStorage.setItem(SESSION_EXPIRY_KEY, expiresAt)
  } else {
    localStorage.removeItem(SESSION_EXPIRY_KEY)
  }
  bound = token
  epoch++
}

/**
 * Removes the session of the given token from storage. Returns false and
 * leaves storage alone when it holds another session by now.
 */
export function clearSession(owner: string = sessionToken()): boolean {
  const stored = storedToken()
  if (stored !== '' && stored !== owner) return false
  localStorage.removeItem(LOCAL_STORAGE_KEY)
  localStorage.removeItem(SESSION_EXPIRY_KEY)
  bound = ''
  epoch++
  return true
}

/** Returns the stored session expiry in epoch ms, or null if unknown or unparsable. */
export function getSessionExpiryMs(): number | null {
  const raw = localStorage.getItem(SESSION_EXPIRY_KEY)
  if (!raw) return null
  const ms = Date.parse(raw)
  return Number.isNaN(ms) ? null : ms
}

/** True when a stored expiry exists and has passed. */
export function isSessionExpired(now: number = Date.now()): boolean {
  const ms = getSessionExpiryMs()
  return ms !== null && ms <= now
}

/** Milliseconds until expiry clamped to setTimeout limits, or null if no expiry is known. */
export function msUntilSessionExpiry(now: number = Date.now()): number | null {
  const ms = getSessionExpiryMs()
  if (ms === null) return null
  return Math.min(Math.max(ms - now, 0), MAX_TIMEOUT_MS)
}
