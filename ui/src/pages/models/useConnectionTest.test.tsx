/** The request "Test Connection" sends for the Google providers. */
import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { valuesFromModel, type ModelFormValues } from './modelForm'
import { model } from './testServer'
import { TEST_FIELDS, useConnectionTest } from './useConnectionTest'

afterEach(() => {
  vi.unstubAllGlobals()
})

/** Runs the test without a saved model, as the create page does, and returns the body sent. */
async function sent(over: Partial<ModelFormValues>): Promise<Record<string, unknown>> {
  const fetch = vi.fn<(url: string, init?: RequestInit) => Promise<unknown>>()
  fetch.mockResolvedValue({
    ok: true,
    status: 200,
    json: () => Promise.resolve({ success: true, message: 'ok' }),
  })
  vi.stubGlobal('fetch', fetch)
  const { result } = renderHook(() => useConnectionTest())
  await act(() => result.current.run({ ...valuesFromModel(model()), ...over }))
  return JSON.parse(fetch.mock.calls[0][1]?.body as string) as Record<string, unknown>
}

const GOOGLE = { gcpProject: ' my-project ', gcpLocation: ' europe-west4 ', probeModel: ' gemini-2.5-flash ' }

describe('connection test of Google providers', () => {
  it('sends the trimmed Vertex project and location', async () => {
    const body = await sent({ ...GOOGLE, provider: 'vertex', name: 'gemini-pro' })
    expect(body).toMatchObject({ gcp_project: 'my-project', gcp_location: 'europe-west4' })
    expect(body).not.toHaveProperty('probe_model')
    expect(body).not.toHaveProperty('model_id')
  })

  it('leaves out empty Vertex fields', async () => {
    const body = await sent({ provider: 'vertex', name: 'gemini-*', gcpProject: ' ', gcpLocation: '', probeModel: ' ' })
    expect(body).not.toHaveProperty('gcp_project')
    expect(body).not.toHaveProperty('gcp_location')
    expect(body).not.toHaveProperty('probe_model')
  })

  it.each(['gemini', 'vertex'])('sends the probe model for a %s pattern entry', async (provider) => {
    const body = await sent({ ...GOOGLE, provider, name: 'gemini-* ' })
    expect(body).toMatchObject({ probe_model: 'gemini-2.5-flash' })
  })

  it('sends neither to another provider', async () => {
    const body = await sent({ ...GOOGLE, provider: 'openai', name: 'gpt-*' })
    for (const field of ['gcp_project', 'gcp_location', 'probe_model']) expect(body).not.toHaveProperty(field)
  })

  it('counts the three fields as tested', () => {
    for (const field of ['gcpProject', 'gcpLocation', 'probeModel'] as const) expect(TEST_FIELDS.has(field)).toBe(true)
  })
})
