// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { interpretSSOTestResult, useTestSSOConnection } from './useOrgSSO'

function json(body: unknown): Response {
  return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
}

function wrapper({ children }: { children: ReactNode }) {
  const queryClient = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
}

describe('interpretSSOTestResult', () => {
  it('treats status ok as success', () => {
    expect(interpretSSOTestResult({ status: 'ok' })).toEqual({ ok: true, message: undefined })
  })

  it('treats status error as failure and keeps the message', () => {
    expect(interpretSSOTestResult({ status: 'error', message: 'issuer discovery failed' })).toEqual({
      ok: false,
      message: 'issuer discovery failed',
    })
  })

  it('falls back to a default message on failure without one', () => {
    expect(interpretSSOTestResult({ status: 'error' }).message).toBe('Connection test failed')
  })
})

describe('useTestSSOConnection', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
  })

  it('returns the backend status for a successful test', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json({ status: 'ok' })))
    const { result } = renderHook(() => useTestSSOConnection('org1'), { wrapper })
    result.current.mutate('https://idp.example.com')
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(interpretSSOTestResult(result.current.data!).ok).toBe(true)
  })

  it('returns the backend status and message for a failed test', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json({ status: 'error', message: 'issuer discovery failed' })))
    const { result } = renderHook(() => useTestSSOConnection('org1'), { wrapper })
    result.current.mutate('https://idp.example.com')
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(interpretSSOTestResult(result.current.data!)).toEqual({ ok: false, message: 'issuer discovery failed' })
  })
})
