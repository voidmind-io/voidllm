import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import PlaygroundPage from './PlaygroundPage'

const PREVIEW = '/api/v1/playground/pii-preview'
const CHAT = '/api/v1/playground/chat/completions'
const STORAGE_KEY = 'voidllm_playground_pii_preview'

interface Reply {
  status: number
  body: unknown
}

interface Calls {
  preview: string[]
  chat: string[]
}

function setup(
  preview: Reply,
  chat: Reply = { status: 200, body: { choices: [{ message: { content: 'real answer' } }] } },
  isSystemAdmin = false,
) {
  const calls: Calls = { preview: [], chat: [] }
  const reply = (r: Reply) => ({
    ok: r.status >= 200 && r.status < 300,
    status: r.status,
    json: () => Promise.resolve(r.body),
    text: () => Promise.resolve(JSON.stringify(r.body)),
  })
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input.toString()
      if (url.includes(PREVIEW)) {
        calls.preview.push(String(init?.body))
        return reply(preview)
      }
      if (url.includes(CHAT)) {
        calls.chat.push(String(init?.body))
        return reply(chat)
      }
      if (url.endsWith('/api/v1/me')) return reply({ status: 200, body: { is_system_admin: isSystemAdmin } })
      return reply({ status: 200, body: { models: [{ name: 'chat-alpha', type: 'chat' }] } })
    }),
  )
  return calls
}

function renderPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <PlaygroundPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

async function ready() {
  renderPage()
  await waitFor(() => expect(screen.getByRole('combobox')).toHaveTextContent('chat-alpha'))
  await userEvent.click(screen.getByRole('switch', { name: 'Stream response' }))
}

async function send(text: string) {
  await userEvent.type(screen.getByPlaceholderText('Type your message...'), text)
  await userEvent.click(screen.getByRole('button', { name: /send message/i }))
}

const toggle = () => screen.getByRole('switch', { name: 'Show what the provider sees' })

const okPreview = (overrides: Record<string, unknown> = {}): Reply => ({
  status: 200,
  body: {
    applies: true,
    reason: 'ok',
    coverage: 'all',
    messages: [
      { role: 'system', text: 'You are a helpful assistant.' },
      { role: 'user', text: 'Hi PII_NM_ab12 from PII_LC_cd34 and PII_NM_ab12' },
    ],
    replacements: [
      { pseudonym: 'PII_NM_ab12', type: 'NAME', original: 'Peter Müller' },
      { pseudonym: 'PII_LC_cd34', type: 'LOCATION', original: '東京😀' },
    ],
    ...overrides,
  },
})

const USER_TEXT = 'Hi Peter Müller from 東京😀 and Peter Müller'

describe('PlaygroundPage - PII preview', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
  })

  it('is off by default and persists when toggled', async () => {
    setup(okPreview())
    await ready()
    expect(toggle()).toHaveAttribute('aria-checked', 'false')
    await userEvent.click(toggle())
    expect(localStorage.getItem(STORAGE_KEY)).toBe('true')
  })

  it('restores the toggle from localStorage', async () => {
    localStorage.setItem(STORAGE_KEY, 'true')
    setup(okPreview())
    await ready()
    expect(toggle()).toHaveAttribute('aria-checked', 'true')
  })

  it('does not call the preview endpoint when the toggle is off', async () => {
    const calls = setup(okPreview())
    await ready()
    await send('hello')
    await waitFor(() => expect(calls.chat).toHaveLength(1))
    expect(calls.preview).toHaveLength(0)
  })

  it('calls preview with the same body as the chat request when on', async () => {
    const calls = setup(okPreview())
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    await waitFor(() => expect(calls.preview).toHaveLength(1))
    await waitFor(() => expect(calls.chat).toHaveLength(1))
    expect(calls.preview[0]).toBe(calls.chat[0])
  })

  it('previews the request with its token limit', async () => {
    const calls = setup(okPreview())
    await ready()
    await userEvent.click(toggle())
    fireEvent.change(screen.getByRole('textbox', { name: 'Max tokens' }), { target: { value: '256' } })
    await send('hello')
    await waitFor(() => expect(calls.preview).toHaveLength(1))
    expect(JSON.parse(calls.preview[0])).toHaveProperty('max_completion_tokens', 256)
    expect(JSON.parse(calls.preview[0])).not.toHaveProperty('max_tokens')
  })

  it('renders highlights, tooltip and badge from the preview', async () => {
    setup(okPreview())
    await ready()
    await userEvent.click(toggle())
    await send(USER_TEXT)
    const marks = await screen.findAllByTestId('pii-highlight')
    expect(marks).toHaveLength(3)
    expect(marks[1]).toHaveTextContent('東京😀')
    const tip = document.getElementById(marks[0].getAttribute('aria-describedby') ?? '')
    expect(tip).toHaveTextContent('Peter Müller → PII_NM_ab12')
    expect(screen.getByText('PII on')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: 'Provider sees' }))
    expect(screen.getAllByTestId('pii-chip')).toHaveLength(3)
  })

  it.each([
    ['model_private', 'PII off: private model'],
    ['pii_disabled', 'PII off'],
    ['pii_filter_off', 'PII filter off for this model'],
  ])('shows the badge for %s', async (reason, text) => {
    setup({ status: 200, body: { applies: false, reason, coverage: 'none', messages: [], replacements: [] } })
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(screen.queryByTestId('pii-preview')).toBeNull()
  })

  it('shows the truncated note', async () => {
    setup(okPreview({ truncated: true }))
    await ready()
    await userEvent.click(toggle())
    await send(USER_TEXT)
    expect(await screen.findByText('Too many replacements to show all')).toBeInTheDocument()
  })

  it('renders the real answer when the preview fails with 503', async () => {
    setup({ status: 503, body: { error: { code: 'pii_detector_unavailable', message: 'PII detection is temporarily unavailable' } } })
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(await screen.findByText('real answer')).toBeInTheDocument()
    expect(await screen.findByText(/Preview unavailable: PII detection is temporarily unavailable/)).toBeInTheDocument()
    expect(screen.queryByText(/nothing was sent to the provider/)).toBeNull()
  })

  it('says nothing was sent when the real request fails with pii_detector_unavailable', async () => {
    const err = { status: 503, body: { error: { code: 'pii_detector_unavailable', message: 'PII detection is temporarily unavailable' } } }
    setup(err, err)
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(
      await screen.findByText('PII detection unavailable, nothing was sent to the provider'),
    ).toBeInTheDocument()
  })

  it.each([
    [true, 2],
    [false, 0],
  ])('words a missing detector license, system admin: %s', async (isSystemAdmin, links) => {
    const err = { status: 503, body: { error: { code: 'pii_detector_license_required', message: 'PII detection requires an Enterprise license' } } }
    setup(err, err, isSystemAdmin)
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    const sentence = 'PII detection is missing an Enterprise license, nothing was sent to the provider.'
    const full = links > 0 ? `${sentence} Open the license page` : sentence
    // The line under the message and the error box read the same.
    await waitFor(() => expect(screen.getByRole('alert').textContent).toBe(full))
    await waitFor(() => expect(screen.getAllByRole('status').map((el) => el.textContent)).toContain(full))
    expect(screen.queryAllByRole('link', { name: 'Open the license page' })).toHaveLength(links)
  })

  it('words a missing detector license with the preview off', async () => {
    const err = { status: 503, body: { error: { code: 'pii_detector_license_required', message: 'PII detection requires an Enterprise license' } } }
    setup(okPreview(), err, true)
    await ready()
    await send('hello')
    expect(await screen.findByRole('alert')).toHaveTextContent('PII detection is missing an Enterprise license')
    expect(await screen.findByRole('link', { name: 'Open the license page' })).toHaveAttribute('href', '/license')
  })

  it('shows other preview errors without crashing', async () => {
    setup({ status: 400, body: { error: { code: 'attachments_not_anonymizable', message: 'attachments cannot be sent while the PII filter is active for this model' } } })
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(await screen.findByText(/Preview unavailable: attachments cannot be sent while the PII filter is active for this model/)).toBeInTheDocument()
    expect(await screen.findByText('real answer')).toBeInTheDocument()
  })
  it('uses the generic line when the chat failed with a different 503 code', async () => {
    const pre = { status: 503, body: { error: { code: 'pii_detector_unavailable', message: 'PII detection is temporarily unavailable' } } }
    const chat = { status: 503, body: { error: { code: 'upstream_down', message: 'upstream down' } } }
    setup(pre, chat)
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(await screen.findByText(/Preview unavailable: PII detection is temporarily unavailable/)).toBeInTheDocument()
    expect(screen.queryByText(/nothing was sent to the provider/)).toBeNull()
  })

  it('shows a coverage warning on the panel and badge when partial', async () => {
    setup(okPreview({ coverage: 'partial', unfiltered_targets: 2 }))
    await ready()
    await userEvent.click(toggle())
    await send(USER_TEXT)
    expect(await screen.findByText('PII partial')).toBeInTheDocument()
    expect(
      screen.getByText('PII partial: 2 of the possible targets for this model send text unfiltered (fallback or other deployment)'),
    ).toBeInTheDocument()
    expect(screen.queryByText('PII on')).toBeNull()
  })

  it('shows PII off for coverage none', async () => {
    setup({ status: 200, body: { applies: false, reason: 'pii_disabled', coverage: 'none', messages: [], replacements: [] } })
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(await screen.findByText('PII off')).toBeInTheDocument()
  })

  it('shows a per-message info line when PII does not apply', async () => {
    setup({ status: 200, body: { applies: false, reason: 'model_private', coverage: 'none', messages: [], replacements: [] } })
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(await screen.findByText(/PII filtering is off for this message: the model is private/)).toBeInTheDocument()
  })

  it('shows a short note for preview_rate_limited', async () => {
    setup({ status: 429, body: { error: { code: 'preview_rate_limited', message: 'slow down' } } })
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(await screen.findByText('Preview paused: too many previews, try again in a minute')).toBeInTheDocument()
  })

  it('passes the chat abort signal to the preview request and ignores AbortError', async () => {
    const signals: (AbortSignal | undefined)[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === 'string' ? input : input.toString()
        if (url.includes(PREVIEW)) {
          signals.push(init?.signal ?? undefined)
          throw new DOMException('aborted', 'AbortError')
        }
        if (url.includes(CHAT)) {
          return { ok: true, status: 200, json: () => Promise.resolve({ choices: [{ message: { content: 'real answer' } }] }), text: () => Promise.resolve('') }
        }
        return { ok: true, status: 200, json: () => Promise.resolve({ models: [{ name: 'chat-alpha', type: 'chat' }] }) }
      }),
    )
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    await waitFor(() => expect(signals).toHaveLength(1))
    expect(signals[0]).toBeInstanceOf(AbortSignal)
    expect(await screen.findByText('real answer')).toBeInTheDocument()
    expect(screen.queryByText(/Preview unavailable/)).toBeNull()
  })

  it('keeps each message state and lets the badge follow the latest message', async () => {
    let n = 0
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = typeof input === 'string' ? input : input.toString()
        const reply = (body: unknown) => ({ ok: true, status: 200, json: () => Promise.resolve(body), text: () => Promise.resolve(JSON.stringify(body)) })
        if (url.includes(PREVIEW)) {
          n += 1
          return reply(
            n === 1
              ? { applies: false, reason: 'model_private', coverage: 'none', messages: [], replacements: [] }
              : { applies: true, reason: 'ok', coverage: 'all', messages: [{ role: 'system', text: 's' }, { role: 'user', text: 'a' }, { role: 'assistant', text: 'x' }, { role: 'user', text: 'second' }], replacements: [] },
          )
        }
        if (url.includes(CHAT)) return reply({ choices: [{ message: { content: 'x' } }] })
        return reply({ models: [{ name: 'chat-alpha', type: 'chat' }] })
      }),
    )
    await ready()
    await userEvent.click(toggle())
    await send('one')
    expect(await screen.findByText('PII off: private model')).toBeInTheDocument()
    await send('two')
    expect(await screen.findByText('PII on')).toBeInTheDocument()
    expect(screen.queryByText('PII off: private model')).toBeNull()
    expect(screen.getByText(/PII filtering is off for this message: the model is private/)).toBeInTheDocument()
  })

  it('hides the badge when the credential changes', async () => {
    setup(okPreview())
    await ready()
    await userEvent.click(toggle())
    await send(USER_TEXT)
    expect(await screen.findByText('PII on')).toBeInTheDocument()
    await userEvent.type(screen.getByLabelText('API key override'), 'vl_uk_other')
    await waitFor(() => expect(screen.queryByText('PII on')).toBeNull())
  })

  it('uses the generic line for a pii_detector_unavailable chat error that is not HTTP 503', async () => {
    const pre = { status: 503, body: { error: { code: 'pii_detector_unavailable', message: 'PII detection is temporarily unavailable' } } }
    const chat = { status: 502, body: { error: { code: 'pii_detector_unavailable', message: 'upstream said so' } } }
    setup(pre, chat)
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(await screen.findByText(/Preview unavailable: PII detection is temporarily unavailable/)).toBeInTheDocument()
    expect(screen.queryByText(/nothing was sent to the provider/)).toBeNull()
  })

  it('explains mixed_off in the badge title and the info line', async () => {
    setup({ status: 200, body: { applies: false, reason: 'mixed_off', coverage: 'none', messages: [], replacements: [] } })
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(await screen.findByText(/it is off for all targets of this model/)).toBeInTheDocument()
    expect(screen.getByText('PII off')).toHaveAttribute('title', 'PII off for all targets of this model')
  })

  it('prunes preview state for messages that rolled out of the history', async () => {
    setup({ status: 200, body: { applies: false, reason: 'model_private', coverage: 'none', messages: [], replacements: [] } })
    await ready()
    await userEvent.click(toggle())
    for (let i = 0; i < 27; i++) {
      await userEvent.type(screen.getByPlaceholderText('Type your message...'), 'm')
      await userEvent.click(screen.getByRole('button', { name: /send message/i }))
      await waitFor(() => expect(screen.getAllByText('real answer').length).toBeGreaterThanOrEqual(Math.min(i + 1, 25)))
    }
    await waitFor(() =>
      expect(screen.getAllByText(/PII filtering is off for this message/).length).toBeLessThanOrEqual(26),
    )
  }, 60000)
})

describe('PlaygroundPage - following the answer', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
  })

  /** jsdom has no layout: gives the transcript a height and records scrolling. */
  function transcript() {
    const box = document.querySelector<HTMLElement>('[data-chat-scroll]')!
    let top = 0
    let height = 1000
    Object.defineProperties(box, {
      clientHeight: { get: () => 200 },
      scrollHeight: { get: () => height },
      scrollTop: { get: () => top, set: (v: number) => { top = v } },
    })
    const scrollTo = vi.fn((options: ScrollToOptions) => {
      top = Math.min(options.top ?? 0, height - 200)
      fireEvent.scroll(box)
    })
    box.scrollTo = scrollTo as unknown as typeof box.scrollTo
    return {
      scrollTo,
      top: () => top,
      grow: (by: number) => { height += by },
      userScrollsTo: (v: number) => { top = v; fireEvent.scroll(box) },
    }
  }

  function deferred() {
    let release = () => {}
    const promise = new Promise<void>((resolve) => { release = resolve })
    return { promise, release }
  }

  /** Holds back the chat answer and the preview until the test lets them go. */
  async function setupLate() {
    const chat = deferred()
    const preview = deferred()
    setup(okPreview())
    const answer = vi.mocked(fetch).getMockImplementation()!
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      if (String(input).includes(CHAT)) await chat.promise
      if (String(input).includes(PREVIEW)) await preview.promise
      return answer(input, init)
    })
    await ready()
    return { chat, preview, box: transcript() }
  }

  /** Returns once the answer is on the page and the effects it caused have run. */
  async function arrive(chat: { release: () => void }) {
    await act(async () => chat.release())
    expect(screen.getByText('real answer')).toBeInTheDocument()
  }

  it('leaves a user who scrolled up where they are', async () => {
    const { chat, box } = await setupLate()
    await send('hello')
    box.userScrollsTo(100)
    box.grow(500)
    await arrive(chat)
    expect(box.top()).toBe(100)
  })

  it('follows for a user at the bottom and after sending again', async () => {
    const { chat, box } = await setupLate()
    await send('hello')
    expect(box.top()).toBe(800)
    box.grow(500)
    chat.release()
    await screen.findByText('real answer')
    // The page scrolls in an effect, which can run after the text is in the DOM.
    await waitFor(() => expect(box.top()).toBe(1300))
    box.userScrollsTo(100)
    await send('again')
    expect(box.top()).toBe(1300)
  })

  it('keeps the end in view when the preview arrives late', async () => {
    const { chat, preview, box } = await setupLate()
    await userEvent.click(toggle())
    await send('hello')
    // A scroll for the answer that is still pending would hide a missing one for the preview.
    await arrive(chat)
    box.grow(300)
    preview.release()
    await screen.findByTestId('pii-preview')
    await waitFor(() => expect(box.top()).toBe(1100))
  })
})
