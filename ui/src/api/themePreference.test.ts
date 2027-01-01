import { afterEach, describe, expect, it, vi } from 'vitest'
import { updateThemePreference } from './auth'

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  localStorage.clear()
})

describe('updateThemePreference', () => {
  it('PATCHes /me/preferences with the theme and the current session', async () => {
    localStorage.setItem('voidllm_session', 'vl_sk_test')
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({ theme: 'light' }), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)

    await updateThemePreference('light')
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit]
    expect(url).toBe('/api/v1/me/preferences')
    expect(init.method).toBe('PATCH')
    expect(JSON.parse(String(init.body))).toEqual({ theme: 'light' })
    expect((init.headers as Record<string, string>).Authorization).toBe('Bearer vl_sk_test')
  })
})
