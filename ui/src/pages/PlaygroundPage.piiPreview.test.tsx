import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { describe, it, expect, vi, beforeEach } from 'vitest'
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

function setup(preview: Reply, chat: Reply = { status: 200, body: { choices: [{ message: { content: 'real answer' } }] } }) {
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
      return reply({ status: 200, body: { models: [{ name: 'chat-alpha', type: 'chat' }] } })
    }),
  )
  return calls
}

function renderPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <PlaygroundPage />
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
    Element.prototype.scrollIntoView = vi.fn()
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
    await userEvent.click(screen.getByRole('button', { name: 'Provider sees' }))
    expect(screen.getAllByTestId('pii-chip')).toHaveLength(3)
  })

  it.each([
    ['model_private', 'PII off: private model'],
    ['pii_disabled', 'PII off'],
    ['pii_filter_off', 'PII filter off for this model'],
  ])('shows the badge for %s', async (reason, text) => {
    setup({ status: 200, body: { applies: false, reason, messages: [], replacements: [] } })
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

  it('says nothing was sent when both preview and real request fail with 503', async () => {
    const err = { status: 503, body: { error: { code: 'pii_detector_unavailable', message: 'PII detection is temporarily unavailable' } } }
    setup(err, err)
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(
      await screen.findByText('PII detection unavailable, nothing was sent to the provider'),
    ).toBeInTheDocument()
  })

  it('shows other preview errors without crashing', async () => {
    setup({ status: 400, body: { error: { code: 'attachments_not_anonymizable', message: 'Attachments cannot be anonymized' } } })
    await ready()
    await userEvent.click(toggle())
    await send('hello')
    expect(await screen.findByText(/Preview unavailable: Attachments cannot be anonymized/)).toBeInTheDocument()
    expect(await screen.findByText('real answer')).toBeInTheDocument()
  })
})
