import { afterEach, describe, expect, it, vi } from 'vitest'
import { queryClient } from '../lib/queryClient'
import { fetchAllPages } from './allPages'

afterEach(() => vi.unstubAllGlobals())

/** Answers one reply per request, the last one from then on. */
function answer(...replies: { status?: number; body: unknown }[]) {
  const fetch = vi.fn<(url: string, init?: RequestInit) => Promise<unknown>>(async () => {
    const { status = 200, body } = replies.length > 1 ? replies.shift()! : replies[0]
    return { ok: status < 400, status, statusText: String(status), json: () => Promise.resolve(body) }
  })
  vi.stubGlobal('fetch', fetch)
  return fetch
}

const page = (id: string, more = false) => ({ body: { data: [id], has_more: more, next_cursor: more ? id : undefined } })
const refused = { status: 500, body: { error: { message: 'boom' } } }
const signal = () => new AbortController().signal

describe('fetchAllPages', () => {
  it('reads every page with the cursor of the one before and keeps the parameters', async () => {
    const fetch = answer(page('a', true), page('b'))
    await expect(fetchAllPages('/models', signal(), { params: { include_inactive: 'true' } })).resolves.toEqual([
      'a',
      'b',
    ])
    expect(fetch.mock.calls.map(([url]) => url)).toEqual([
      '/api/v1/models?include_inactive=true&limit=100',
      '/api/v1/models?include_inactive=true&limit=100&cursor=a',
    ])
  })

  it('fails when a later page fails', async () => {
    answer(page('a', true), refused)
    await expect(fetchAllPages('/x', signal())).rejects.toThrow('boom')
  })

  it('returns what was read before a later page fails, when a part is enough', async () => {
    answer(page('a', true), refused)
    await expect(fetchAllPages('/x', signal(), { keepPartial: true })).resolves.toEqual(['a'])
  })

  it('fails on the first page also when a part is enough', async () => {
    answer(refused)
    await expect(fetchAllPages('/x', signal(), { keepPartial: true })).rejects.toThrow('boom')
  })

  it('fails after twenty pages when the server still offers more', async () => {
    const fetch = answer(page('a', true))
    await expect(fetchAllPages('/x', signal())).rejects.toThrow('only 20 entries could be read')
    expect(fetch).toHaveBeenCalledTimes(20)
  })

  it('fails when the server offers more without saying where', async () => {
    answer({ body: { data: ['a'], has_more: true } })
    await expect(fetchAllPages('/x', signal())).rejects.toThrow('incomplete')
  })

  it('is not read a second time when the list cannot be read to its end', async () => {
    const fetch = answer(page('a', true))
    const read = queryClient.fetchQuery({
      queryKey: ['incomplete'],
      queryFn: ({ signal }) => fetchAllPages('/x', signal),
      retryDelay: 0,
    })
    await expect(read).rejects.toThrow('incomplete')
    expect(fetch).toHaveBeenCalledTimes(20)
    queryClient.clear()
  })

  it('passes the abort signal on', async () => {
    const fetch = answer(page('a'))
    const controller = new AbortController()
    await fetchAllPages('/x', controller.signal)
    const sent = fetch.mock.calls[0][1]?.signal
    expect(sent?.aborted).toBe(false)
    controller.abort()
    expect(sent?.aborted).toBe(true)
  })
})
