import React from 'react'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { describe, it, expect, vi, beforeEach, onTestFinished } from 'vitest'
import PlaygroundPage from './PlaygroundPage'
import { sessionToken } from '../lib/session'
import { LOCAL_STORAGE_KEY } from '../lib/constants'

// ---------------------------------------------------------------------------
// Types used in mocks (mirror the production types)
// ---------------------------------------------------------------------------

interface MockAvailableModel {
  name: string
  type: string
  pattern?: boolean
  examples?: string[]
}

// ---------------------------------------------------------------------------
// Test fixtures
// ---------------------------------------------------------------------------

const CHAT_MODELS: MockAvailableModel[] = [
  { name: 'chat-alpha', type: 'chat' },
  { name: 'chat-beta', type: 'chat' },
]

const CHAT_AND_COMPLETION_MODELS: MockAvailableModel[] = [
  { name: 'chat-a', type: 'chat' },
  { name: 'chat-b', type: 'chat' },
  { name: 'comp-a', type: 'completion' },
  { name: 'comp-b', type: 'completion' },
]

const COMPLETION_AND_EMBEDDING_MODELS: MockAvailableModel[] = [
  { name: 'comp-1', type: 'completion' },
  { name: 'embed-1', type: 'embedding' },
]

// ---------------------------------------------------------------------------
// Render helpers
// ---------------------------------------------------------------------------

function renderPlaygroundPage() {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  function Wrapper({ children }: { children: React.ReactNode }) {
    return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  }
  return render(<PlaygroundPage />, { wrapper: Wrapper })
}

// ---------------------------------------------------------------------------
// Fetch mock helpers
// ---------------------------------------------------------------------------

type FetchMockEntry = {
  matcher: (url: string) => boolean
  response: unknown
  method?: string
}

function setupFetchMock(entries: FetchMockEntry[], capturedBodies?: Map<string, string>) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input.toString()
    const method = (init?.method ?? 'GET').toUpperCase()

    const entry = entries.find(
      (e) => e.matcher(url) && (!e.method || e.method.toUpperCase() === method),
    )

    if (entry) {
      if (capturedBodies && init?.body) {
        capturedBodies.set(`${method}:${url}`, init.body as string)
      }
      return {
        ok: true,
        status: 200,
        json: () => Promise.resolve(entry.response),
      }
    }

    return {
      ok: true,
      status: 200,
      json: () => Promise.resolve({}),
    }
  }))
}

function availableModelsEntry(models: MockAvailableModel[]): FetchMockEntry {
  return {
    matcher: (u) => u.includes('/api/v1/me/available-models'),
    method: 'GET',
    response: { models },
  }
}

function getModelSelect(): HTMLElement {
  return screen.getByRole('combobox')
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

describe('PlaygroundPage — default tab and model selection', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('activates the first available tab once models load', async () => {
    setupFetchMock([availableModelsEntry(COMPLETION_AND_EMBEDDING_MODELS)])
    renderPlaygroundPage()

    const completionTab = await screen.findByRole('tab', { name: 'Completion' })
    expect(completionTab).toHaveAttribute('aria-selected', 'true')

    const embeddingTab = screen.getByRole('tab', { name: 'Embedding' })
    expect(embeddingTab).toHaveAttribute('aria-selected', 'false')
  })

  it('selects the first model of the active tab without any user interaction', async () => {
    setupFetchMock([availableModelsEntry(CHAT_MODELS)])
    renderPlaygroundPage()

    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-alpha'))
  })

  it('selects the first model of a newly active tab, dropping the previous tab\'s selection', async () => {
    setupFetchMock([availableModelsEntry(CHAT_AND_COMPLETION_MODELS)])
    renderPlaygroundPage()

    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-a'))

    // Explicitly select a different model on the chat tab
    await userEvent.click(getModelSelect())
    await userEvent.click(screen.getByRole('option', { name: 'chat-b' }))
    expect(getModelSelect()).toHaveTextContent('chat-b')

    // Switch to the Completion tab
    await userEvent.click(screen.getByRole('tab', { name: 'Completion' }))

    // The new tab shows its own first model, not the model from the old tab
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('comp-a'))
    expect(getModelSelect()).not.toHaveTextContent('chat-b')
  })

  it('restores the previously selected model when switching back to its tab', async () => {
    setupFetchMock([availableModelsEntry(CHAT_AND_COMPLETION_MODELS)])
    renderPlaygroundPage()

    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-a'))

    await userEvent.click(getModelSelect())
    await userEvent.click(screen.getByRole('option', { name: 'chat-b' }))
    expect(getModelSelect()).toHaveTextContent('chat-b')

    await userEvent.click(screen.getByRole('tab', { name: 'Completion' }))
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('comp-a'))

    await userEvent.click(screen.getByRole('tab', { name: 'Chat' }))

    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-b'))
  })

  it('keeps an explicitly selected model that belongs to the active tab across an unrelated re-render', async () => {
    setupFetchMock([availableModelsEntry(CHAT_MODELS)])
    renderPlaygroundPage()

    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-alpha'))

    await userEvent.click(getModelSelect())
    await userEvent.click(screen.getByRole('option', { name: 'chat-beta' }))
    expect(getModelSelect()).toHaveTextContent('chat-beta')

    // Trigger a state update/re-render unrelated to tab or model selection
    await userEvent.click(screen.getByRole('switch', { name: 'Stream response' }))

    expect(getModelSelect()).toHaveTextContent('chat-beta')
  })

  it('sends the selected model in the chat request body', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        availableModelsEntry(CHAT_MODELS),
        {
          matcher: (u) => u.includes('/api/v1/playground/chat/completions'),
          method: 'POST',
          response: {
            choices: [{ message: { content: 'hello there' } }],
            usage: { prompt_tokens: 3, completion_tokens: 2, total_tokens: 5 },
          },
        },
      ],
      capturedBodies,
    )
    renderPlaygroundPage()

    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-alpha'))

    await userEvent.click(getModelSelect())
    await userEvent.click(screen.getByRole('option', { name: 'chat-beta' }))

    // Disable streaming so the mocked response can be a plain JSON body
    await userEvent.click(screen.getByRole('switch', { name: 'Stream response' }))

    await userEvent.type(screen.getByPlaceholderText('Type your message...'), 'Hello there')
    await userEvent.click(screen.getByRole('button', { name: /send message/i }))

    await waitFor(() =>
      expect(capturedBodies.has('POST:/api/v1/playground/chat/completions')).toBe(true),
    )
    const body = JSON.parse(capturedBodies.get('POST:/api/v1/playground/chat/completions') ?? '{}')
    expect(body.model).toBe('chat-beta')
  })

  async function sendAndCapture(beforeSend?: () => Promise<void>) {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        availableModelsEntry(CHAT_MODELS),
        {
          matcher: (u) => u.includes('/api/v1/playground/chat/completions'),
          method: 'POST',
          response: {
            choices: [{ message: { content: 'ok' } }],
            usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 },
          },
        },
      ],
      capturedBodies,
    )
    renderPlaygroundPage()
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-alpha'))
    await userEvent.click(screen.getByRole('switch', { name: 'Stream response' }))
    if (beforeSend) await beforeSend()
    await userEvent.type(screen.getByPlaceholderText('Type your message...'), 'Hi')
    await userEvent.click(screen.getByRole('button', { name: /send message/i }))
    await waitFor(() =>
      expect(capturedBodies.has('POST:/api/v1/playground/chat/completions')).toBe(true),
    )
    return JSON.parse(capturedBodies.get('POST:/api/v1/playground/chat/completions') ?? '{}')
  }

  it('omits temperature from the request body by default', async () => {
    const body = await sendAndCapture()
    expect(body).not.toHaveProperty('temperature')
  })

  const maxTokensBox = () => screen.getByRole('textbox', { name: 'Max tokens' })

  it('sends no token limit by default', async () => {
    const body = await sendAndCapture(async () => {
      expect(maxTokensBox()).toHaveValue('')
      expect(maxTokensBox()).toHaveAttribute('placeholder', 'Model default')
    })
    expect(body).not.toHaveProperty('max_tokens')
    expect(body).not.toHaveProperty('max_completion_tokens')
  })

  it('sends a typed limit as max_completion_tokens', async () => {
    const body = await sendAndCapture(async () => {
      fireEvent.change(maxTokensBox(), { target: { value: '256' } })
    })
    expect(body.max_completion_tokens).toBe(256)
    expect(body).not.toHaveProperty('max_tokens')
  })

  it('sends the limit with a streamed request too', async () => {
    const capturedBodies = new Map<string, string>()
    const chat = { matcher: (u: string) => u.includes('/api/v1/playground/chat/completions'), response: {} }
    setupFetchMock([availableModelsEntry(CHAT_MODELS), chat], capturedBodies)
    renderPlaygroundPage()
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-alpha'))
    fireEvent.change(maxTokensBox(), { target: { value: '256' } })
    await userEvent.type(screen.getByPlaceholderText('Type your message...'), 'Hi')
    await userEvent.click(screen.getByRole('button', { name: /send message/i }))
    const key = 'POST:/api/v1/playground/chat/completions'
    await waitFor(() => expect(capturedBodies.has(key)).toBe(true))
    const body = JSON.parse(capturedBodies.get(key) ?? '{}')
    expect(body).toMatchObject({ stream: true, max_completion_tokens: 256 })
    expect(body).not.toHaveProperty('max_tokens')
  })

  it('sends no token limit once the field is emptied again', async () => {
    const body = await sendAndCapture(async () => {
      fireEvent.change(maxTokensBox(), { target: { value: '256' } })
      await userEvent.clear(maxTokensBox())
    })
    expect(body).not.toHaveProperty('max_tokens')
    expect(body).not.toHaveProperty('max_completion_tokens')
  })

  it.each(['0', '-5', 'abc', '1.5', '1e3'])('sends nothing while the token limit is %s', async (value) => {
    setupFetchMock([availableModelsEntry(CHAT_MODELS)])
    renderPlaygroundPage()
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-alpha'))
    fireEvent.change(maxTokensBox(), { target: { value } })
    const message = screen.getByPlaceholderText('Type your message...')
    fireEvent.change(message, { target: { value: 'Hi' } })

    expect(maxTokensBox()).toHaveValue(value)
    expect(maxTokensBox()).toHaveAccessibleDescription('Enter a whole number greater than 0, or leave empty.')
    expect(screen.getByText('Check max tokens')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /send message/i })).toBeDisabled()
    fireEvent.keyDown(message, { key: 'Enter' })
    expect(message).toHaveValue('Hi')
    expect(vi.mocked(fetch).mock.calls.some(([url]) => String(url).includes('/chat/completions'))).toBe(false)

    fireEvent.change(maxTokensBox(), { target: { value: '' } })
    expect(screen.queryByText('Check max tokens')).toBeNull()
    expect(screen.getByRole('button', { name: /send message/i })).toBeEnabled()
  })

  it('includes temperature after turning off model default and changing the slider', async () => {
    const body = await sendAndCapture(async () => {
      await userEvent.click(screen.getByRole('switch', { name: 'Model default temperature' }))
      fireEvent.change(screen.getByRole('slider', { name: 'Temperature' }), {
        target: { value: '1.2' },
      })
    })
    expect(body.temperature).toBe(1.2)
  })

  it('omits temperature after toggling model default off, moving the slider, and back on', async () => {
    const body = await sendAndCapture(async () => {
      const toggle = screen.getByRole('switch', { name: 'Model default temperature' })
      await userEvent.click(toggle)
      fireEvent.change(screen.getByRole('slider', { name: 'Temperature' }), {
        target: { value: '1.2' },
      })
      await userEvent.click(toggle)
    })
    expect(body).not.toHaveProperty('temperature')
  })

  it('sends the initial temperature 0.7 when model default is off and the slider is untouched', async () => {
    const body = await sendAndCapture(async () => {
      await userEvent.click(screen.getByRole('switch', { name: 'Model default temperature' }))
    })
    expect(body.temperature).toBe(0.7)
  })

  it('renders safely with an empty model list and selects no model', async () => {
    setupFetchMock([availableModelsEntry([])])
    renderPlaygroundPage()

    await waitFor(() => expect(getModelSelect()).toHaveTextContent('No models available'))
    expect(getModelSelect()).toBeDisabled()
    expect(screen.getByText('No model selected')).toBeInTheDocument()
    expect(screen.queryByRole('tab')).not.toBeInTheDocument()
  })
})

// ---------------------------------------------------------------------------
// Attachments
// ---------------------------------------------------------------------------

describe('PlaygroundPage - attachments', () => {
  const CHAT_URL = 'POST:/api/v1/playground/chat/completions'

  class FakeImage {
    onload: (() => void) | null = null
    onerror: (() => void) | null = null
    naturalWidth = imgSize.width
    naturalHeight = imgSize.height
    set src(_v: string) {
      void (gate ?? Promise.resolve()).then(() => this.onload?.())
    }
  }

  let gate: Promise<void> | null = null
  let imgSize = { width: 64, height: 64 }

  beforeEach(() => {
    vi.restoreAllMocks()
    gate = null
    imgSize = { width: 64, height: 64 }
    vi.stubGlobal('Image', FakeImage)
    localStorage.clear()
    sessionStorage.clear()
  })

  function setup(capturedBodies: Map<string, string>[] | Map<string, string>) {
    const bodies = capturedBodies instanceof Map ? capturedBodies : capturedBodies[0]
    setupFetchMock(
      [
        availableModelsEntry(CHAT_MODELS),
        {
          matcher: (u) => u.includes('/api/v1/playground/chat/completions'),
          method: 'POST',
          response: {
            choices: [{ message: { content: 'ok' } }],
            usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 },
          },
        },
      ],
      bodies,
    )
  }

  async function ready() {
    renderPlaygroundPage()
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-alpha'))
    await userEvent.click(screen.getByRole('switch', { name: 'Stream response' }))
  }

  function fileInput(): HTMLInputElement {
    return screen.getByLabelText('Attachment file input') as HTMLInputElement
  }

  const png = () => new File(['png-bytes'], 'pic.png', { type: 'image/png' })
  const pdf = () => new File(['%PDF-1.4'], 'doc.pdf', { type: 'application/pdf' })

  async function send(text: string) {
    if (text) await userEvent.type(screen.getByPlaceholderText('Type your message...'), text)
    await userEvent.click(screen.getByRole('button', { name: /send message/i }))
  }

  function lastBody(bodies: Map<string, string>) {
    return JSON.parse(bodies.get(CHAT_URL) ?? '{}')
  }

  it('sends an image and a PDF as content parts, text first', async () => {
    const bodies = new Map<string, string>()
    setup(bodies)
    await ready()
    await userEvent.upload(fileInput(), [png(), pdf()])
    await screen.findByText('pic.png')
    await screen.findByText('doc.pdf')
    await send('look')
    await waitFor(() => expect(bodies.has(CHAT_URL)).toBe(true))
    const userMsg = lastBody(bodies).messages.find((m: { role: string }) => m.role === 'user')
    expect(userMsg.content).toEqual([
      { type: 'text', text: 'look' },
      { type: 'image_url', image_url: { url: expect.stringMatching(/^data:image\/png;base64,/) } },
      {
        type: 'file',
        file: { filename: 'doc.pdf', file_data: expect.stringMatching(/^data:application\/pdf;base64,/) },
      },
    ])
    // Rendered in the user bubble and chips are cleared from the composer
    expect(await screen.findByAltText('pic.png')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Remove pic.png' })).not.toBeInTheDocument()
  })

  it('keeps messages without attachments as plain strings', async () => {
    const bodies = new Map<string, string>()
    setup(bodies)
    await ready()
    await send('plain')
    await waitFor(() => expect(bodies.has(CHAT_URL)).toBe(true))
    const userMsg = lastBody(bodies).messages.find((m: { role: string }) => m.role === 'user')
    expect(userMsg.content).toBe('plain')
  })

  it('re-sends earlier attachments with the history', async () => {
    const bodies = new Map<string, string>()
    setup(bodies)
    await ready()
    await userEvent.upload(fileInput(), png())
    await screen.findByText('pic.png')
    await send('first')
    await screen.findByText('ok')
    bodies.clear()
    await send('second')
    await waitFor(() => expect(bodies.has(CHAT_URL)).toBe(true))
    const users = lastBody(bodies).messages.filter((m: { role: string }) => m.role === 'user')
    expect(users).toHaveLength(2)
    expect(Array.isArray(users[0].content)).toBe(true)
    expect(users[0].content[1].type).toBe('image_url')
    expect(users[1].content).toBe('second')
  })

  it('attaches and sends without crypto.randomUUID (plain HTTP)', async () => {
    vi.stubGlobal('crypto', {})
    onTestFinished(() => void vi.unstubAllGlobals())
    const bodies = new Map<string, string>()
    setup(bodies)
    await ready()
    await userEvent.upload(fileInput(), png())
    await screen.findByRole('button', { name: 'Remove pic.png' })
    await send('hi')
    expect(await screen.findByText('ok')).toBeInTheDocument()
  })

  it('removes an attachment before sending', async () => {
    const bodies = new Map<string, string>()
    setup(bodies)
    await ready()
    await userEvent.upload(fileInput(), png())
    await userEvent.click(await screen.findByRole('button', { name: 'Remove pic.png' }))
    expect(screen.queryByText('pic.png')).not.toBeInTheDocument()
    await send('x')
    await waitFor(() => expect(bodies.has(CHAT_URL)).toBe(true))
    const userMsg = lastBody(bodies).messages.find((m: { role: string }) => m.role === 'user')
    expect(userMsg.content).toBe('x')
  })

  it('attaches a pasted image', async () => {
    setup(new Map())
    await ready()
    const textarea = screen.getByPlaceholderText('Type your message...')
    fireEvent.paste(textarea, { clipboardData: { files: [png()], getData: () => '' } })
    expect(await screen.findByText('pic.png')).toBeInTheDocument()
  })

  it('attaches files dropped on the composer', async () => {
    setup(new Map())
    await ready()
    fireEvent.drop(screen.getByTestId('composer'), { dataTransfer: { files: [pdf()] } })
    expect(await screen.findByText('doc.pdf')).toBeInTheDocument()
  })

  it('rejects an oversize PDF with an inline message', async () => {
    setup(new Map())
    await ready()
    const big = new File([new Uint8Array(10 * 1024 * 1024 + 1)], 'huge.pdf', {
      type: 'application/pdf',
    })
    await userEvent.upload(fileInput(), big)
    expect(await screen.findByRole('alert')).toHaveTextContent(/huge\.pdf.*larger/)
    expect(screen.queryByRole('button', { name: 'Remove huge.pdf' })).not.toBeInTheDocument()
  })

  it('refuses to send when the conversation exceeds 19 MB', async () => {
    const bodies = new Map<string, string>()
    setup(bodies)
    await ready()
    // Two 9.9 MB PDFs plus a 1 MB-ish system prompt/history pushes base64 over 19 MB
    const mk = (n: string) =>
      new File([new Uint8Array(9.9 * 1024 * 1024)], n, { type: 'application/pdf' })
    await userEvent.upload(fileInput(), [mk('a.pdf'), mk('b.pdf')])
    await screen.findByText('b.pdf')
    await send('go')
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Conversation too large: remove attachments or clear the chat',
    )
    expect(bodies.has(CHAT_URL)).toBe(false)
    // Draft is preserved so the user can remove attachments
    expect(screen.getByRole('button', { name: 'Remove a.pdf' })).toBeInTheDocument()
  })

  it('never writes attachments to storage', async () => {
    const bodies = new Map<string, string>()
    setup(bodies)
    const setItem = vi.spyOn(Storage.prototype, 'setItem')
    await ready()
    await userEvent.upload(fileInput(), png())
    await send('stored?')
    await waitFor(() => expect(bodies.has(CHAT_URL)).toBe(true))
    expect(setItem).not.toHaveBeenCalled()
    expect(JSON.stringify({ ...localStorage })).not.toContain('base64')
    expect(JSON.stringify({ ...sessionStorage })).not.toContain('base64')
  })

  it('labels the attach button', async () => {
    setup(new Map())
    await ready()
    expect(screen.getByRole('button', { name: 'Attach files' })).toBeInTheDocument()
  })

  function holdGate() {
    let release: () => void = () => {}
    gate = new Promise<void>((resolve) => {
      release = resolve
    })
    return release
  }

  const pngs = (n: number, prefix = 'p') =>
    Array.from({ length: n }, (_, i) => new File(['x'], `${prefix}${i}.png`, { type: 'image/png' }))

  it('disables Send while preparing and enables it afterwards', async () => {
    setup(new Map())
    await ready()
    const release = holdGate()
    await userEvent.type(screen.getByPlaceholderText('Type your message...'), 'hello')
    await userEvent.upload(fileInput(), png())
    expect(await screen.findByText('Preparing attachments...')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /send message/i })).toBeDisabled()
    release()
    expect(await screen.findByRole('button', { name: 'Remove pic.png' })).toBeInTheDocument()
    expect(screen.queryByText('Preparing attachments...')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /send message/i })).toBeEnabled()
  })

  it('Clear discards a running preparation so it never lands in a later draft', async () => {
    setup(new Map())
    await ready()
    await send('first')
    await screen.findByText('ok')
    const release = holdGate()
    await userEvent.upload(fileInput(), png())
    await screen.findByText('Preparing attachments...')
    await userEvent.click(screen.getByRole('button', { name: 'Clear' }))
    release()
    await new Promise((r) => setTimeout(r, 20))
    expect(screen.queryByText('pic.png')).not.toBeInTheDocument()
    expect(screen.queryByText('Preparing attachments...')).not.toBeInTheDocument()
  })

  it('counts overlapping adds against the limit and reports skipped files', async () => {
    setup(new Map())
    await ready()
    const release = holdGate()
    await userEvent.upload(fileInput(), pngs(6, 'a'))
    await userEvent.upload(fileInput(), pngs(6, 'b'))
    release()
    await screen.findByRole('button', { name: 'Remove a0.png' })
    await waitFor(() =>
      expect(screen.getAllByRole('button', { name: /^Remove / })).toHaveLength(10),
    )
    expect(screen.getByRole('alert')).toHaveTextContent('2 files were skipped')
  })

  it('accepts exactly 10 files and skips the 11th with a message', async () => {
    setup(new Map())
    await ready()
    await userEvent.upload(fileInput(), pngs(10))
    await waitFor(() =>
      expect(screen.getAllByRole('button', { name: /^Remove / })).toHaveLength(10),
    )
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Attach files' })).toBeDisabled()
    fireEvent.drop(screen.getByTestId('composer'), {
      dataTransfer: { files: [new File(['x'], 'eleven.png', { type: 'image/png' })] },
    })
    expect(await screen.findByRole('alert')).toHaveTextContent('1 file was skipped')
    expect(screen.queryByText('eleven.png')).not.toBeInTheDocument()
  })

  it('accepts a PDF of exactly 10 MiB and rejects one byte more', async () => {
    setup(new Map())
    await ready()
    const mib = 10 * 1024 * 1024
    await userEvent.upload(
      fileInput(),
      new File([new Uint8Array(mib)], 'exact.pdf', { type: 'application/pdf' }),
    )
    expect(await screen.findByRole('button', { name: 'Remove exact.pdf' })).toBeInTheDocument()
    await userEvent.upload(
      fileInput(),
      new File([new Uint8Array(mib + 1)], 'over.pdf', { type: 'application/pdf' }),
    )
    expect(await screen.findByRole('alert')).toHaveTextContent('over.pdf')
    expect(screen.queryByRole('button', { name: 'Remove over.pdf' })).not.toBeInTheDocument()
  })

  it('request guard trips only because of base64 overhead', async () => {
    const mib = 1024 * 1024
    const mk = (n: string, size: number) =>
      new File([new Uint8Array(size)], n, { type: 'application/pdf' })

    // 2 x 7.4 MiB raw = 14.8 MiB (< 19 MiB) but ~19.7 MiB once base64 encoded
    const blocked = new Map<string, string>()
    setup(blocked)
    const { unmount } = renderPlaygroundPage()
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-alpha'))
    await userEvent.click(screen.getByRole('switch', { name: 'Stream response' }))
    await userEvent.upload(fileInput(), [mk('a.pdf', 7.4 * mib), mk('b.pdf', 7.4 * mib)])
    await screen.findByText('b.pdf')
    await send('go')
    expect(await screen.findByRole('alert')).toHaveTextContent('Conversation too large')
    expect(blocked.has(CHAT_URL)).toBe(false)
    unmount()

    // 2 x 7 MiB raw = ~18.7 MiB encoded, just under the limit
    const allowed = new Map<string, string>()
    setup(allowed)
    renderPlaygroundPage()
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-alpha'))
    await userEvent.click(screen.getByRole('switch', { name: 'Stream response' }))
    await userEvent.upload(fileInput(), [mk('c.pdf', 7 * mib), mk('d.pdf', 7 * mib)])
    await screen.findByText('d.pdf')
    await send('go')
    await waitFor(() => expect(allowed.has(CHAT_URL)).toBe(true))
  })

  it('rejects a GIF larger than 2048 px', async () => {
    setup(new Map())
    await ready()
    imgSize = { width: 3000, height: 100 }
    await userEvent.upload(fileInput(), new File(['GIF89a'], 'wide.gif', { type: 'image/gif' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/wide\.gif.*2048px/)
    expect(screen.queryByRole('button', { name: 'Remove wide.gif' })).not.toBeInTheDocument()
  })

  it('keeps pasted text when the clipboard also carries an image', async () => {
    setup(new Map())
    await ready()
    const textarea = screen.getByPlaceholderText('Type your message...')
    const notPrevented = fireEvent.paste(textarea, {
      clipboardData: { files: [png()], getData: () => 'some text' },
    })
    expect(notPrevented).toBe(true)
    expect(await screen.findByText('pic.png')).toBeInTheDocument()
  })

  it('attaches a pasted PDF', async () => {
    setup(new Map())
    await ready()
    fireEvent.paste(screen.getByPlaceholderText('Type your message...'), {
      clipboardData: { files: [pdf()], getData: () => '' },
    })
    expect(await screen.findByText('doc.pdf')).toBeInTheDocument()
  })

  it('renders a PDF chip in the user bubble after sending', async () => {
    setup(new Map())
    await ready()
    await userEvent.upload(fileInput(), pdf())
    await screen.findByRole('button', { name: 'Remove doc.pdf' })
    await send('read this')
    await screen.findByText('ok')
    expect(screen.getByText('doc.pdf')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Remove doc.pdf' })).not.toBeInTheDocument()
  })

  it('sends an attachments-only message without a text part', async () => {
    const bodies = new Map<string, string>()
    setup(bodies)
    await ready()
    await userEvent.upload(fileInput(), png())
    await screen.findByText('pic.png')
    await send('')
    await waitFor(() => expect(bodies.has(CHAT_URL)).toBe(true))
    const userMsg = lastBody(bodies).messages.find((m: { role: string }) => m.role === 'user')
    expect(userMsg.content).toHaveLength(1)
    expect(userMsg.content[0].type).toBe('image_url')
  })
  it('keeps the valid PNG when an oversized GIF precedes it with one slot left', async () => {
    setup(new Map())
    await ready()
    await userEvent.upload(fileInput(), pngs(9, 'f'))
    await waitFor(() =>
      expect(screen.getAllByRole('button', { name: /^Remove / })).toHaveLength(9),
    )
    const queue = [{ width: 3000, height: 10 }, { width: 64, height: 64 }]
    class SequencedImage extends FakeImage {
      constructor() {
        super()
        const next = queue.shift()
        if (next) {
          this.naturalWidth = next.width
          this.naturalHeight = next.height
        }
      }
    }
    vi.stubGlobal('Image', SequencedImage)
    await userEvent.upload(fileInput(), [
      new File(['GIF89a'], 'wide.gif', { type: 'image/gif' }),
      new File(['x'], 'last.png', { type: 'image/png' }),
    ])
    expect(await screen.findByRole('button', { name: 'Remove last.png' })).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('wide.gif')
    expect(screen.getByRole('alert')).not.toHaveTextContent('skipped')
  })

  it('a late batch does not overwrite a newer error', async () => {
    setup(new Map())
    await ready()
    imgSize = { width: 3000, height: 10 }
    const release = holdGate()
    await userEvent.upload(fileInput(), new File(['GIF89a'], 'late.gif', { type: 'image/gif' }))
    await screen.findByText('Preparing attachments...')
    await userEvent.upload(
      fileInput(),
      new File([new Uint8Array(10 * 1024 * 1024 + 1)], 'newer.pdf', { type: 'application/pdf' }),
    )
    expect(await screen.findByRole('alert')).toHaveTextContent('newer.pdf')
    release()
    await waitFor(() => expect(screen.queryByText('Preparing attachments...')).not.toBeInTheDocument())
    expect(screen.getByRole('alert')).toHaveTextContent('newer.pdf')
    expect(screen.getByRole('alert')).not.toHaveTextContent('late.gif')
  })

  it('enables Clear when only attachments are pending', async () => {
    setup(new Map())
    await ready()
    expect(screen.getByRole('button', { name: 'Clear' })).toBeDisabled()
    await userEvent.upload(fileInput(), png())
    await screen.findByText('pic.png')
    expect(screen.getByRole('button', { name: 'Clear' })).toBeEnabled()
    await userEvent.click(screen.getByRole('button', { name: 'Clear' }))
    expect(screen.queryByText('pic.png')).not.toBeInTheDocument()
  })

  it('ignores an error from a request aborted by Clear', async () => {
    let resolveChat: (v: unknown) => void = () => {}
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === 'string' ? input : input.toString()
        if (url.includes('/api/v1/me/available-models')) {
          return { ok: true, status: 200, json: () => Promise.resolve({ models: CHAT_MODELS }) }
        }
        if ((init?.method ?? 'GET') === 'POST') {
          return new Promise((resolve) => {
            resolveChat = resolve
          })
        }
        return { ok: true, status: 200, json: () => Promise.resolve({}) }
      }),
    )
    await ready()
    await send('hello')
    await userEvent.click(screen.getByRole('button', { name: 'Clear' }))
    resolveChat({ ok: false, status: 500, text: () => Promise.resolve('boom') })
    await new Promise((r) => setTimeout(r, 20))
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.getByPlaceholderText('Type your message...')).toBeEnabled()
  })
})

describe('PlaygroundPage - pattern entries', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  const PATTERN_MODELS: MockAvailableModel[] = [{ name: 'claude-*', type: 'chat', pattern: true }]

  async function setupPattern() {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        availableModelsEntry(PATTERN_MODELS),
        {
          matcher: (u) => u.includes('/api/v1/playground/chat/completions'),
          method: 'POST',
          response: {
            choices: [{ message: { content: 'ok' } }],
            usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 },
          },
        },
      ],
      capturedBodies,
    )
    renderPlaygroundPage()
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('claude-*'))
    await userEvent.click(screen.getByRole('switch', { name: 'Stream response' }))
    return capturedBodies
  }

  it('requires a concrete model id and sends it as the model', async () => {
    const capturedBodies = await setupPattern()
    const idInput = screen.getByRole('textbox', { name: /model id/i })
    expect(idInput).toHaveAttribute('placeholder', 'claude-...')

    await userEvent.type(screen.getByPlaceholderText('Type your message...'), 'Hi')
    expect(screen.getByRole('button', { name: /send message/i })).toBeDisabled()

    await userEvent.type(idInput, 'gpt-4')
    expect(screen.getByText(/must start with 'claude-'/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /send message/i })).toBeDisabled()

    await userEvent.clear(idInput)
    await userEvent.type(idInput, 'claude-haiku-4-5')
    await userEvent.click(screen.getByRole('button', { name: /send message/i }))

    await waitFor(() =>
      expect(capturedBodies.has('POST:/api/v1/playground/chat/completions')).toBe(true),
    )
    const body = JSON.parse(capturedBodies.get('POST:/api/v1/playground/chat/completions') ?? '{}')
    expect(body.model).toBe('claude-haiku-4-5')
  })

  it('rejects ids with disallowed characters', async () => {
    await setupPattern()
    await userEvent.type(screen.getByRole('textbox', { name: /model id/i }), 'claude-a b')
    expect(screen.getByText(/letters, digits/i)).toBeInTheDocument()
  })

  it('prefills the first example and offers suggestions', async () => {
    setupFetchMock([
      availableModelsEntry([
        { name: 'claude-*', type: 'chat', pattern: true, examples: ['claude-opus-5-5', 'claude-sonnet-5-5'] },
      ]),
    ])
    renderPlaygroundPage()
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('claude-*'))
    const idInput = screen.getByRole('textbox', { name: /model id/i })
    await waitFor(() => expect(idInput).toHaveValue('claude-opus-5-5'))
    await userEvent.click(screen.getByRole('button', { name: 'claude-sonnet-5-5' }))
    expect(idInput).toHaveValue('claude-sonnet-5-5')
    await userEvent.clear(idInput)
    await userEvent.type(idInput, 'gpt-4')
    expect(screen.getByText(/must start with 'claude-'/i)).toBeInTheDocument()
  })

  it('resets the concrete id when switching tabs', async () => {
    setupFetchMock([
      availableModelsEntry([
        { name: 'claude-*', type: 'chat', pattern: true, examples: ['claude-opus-5-5'] },
        { name: 'embed-*', type: 'embedding', pattern: true, examples: ['embed-large'] },
      ]),
    ])
    renderPlaygroundPage()
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('claude-*'))
    expect(screen.getByRole('textbox', { name: /model id/i })).toHaveValue('claude-opus-5-5')
    await userEvent.click(screen.getByRole('tab', { name: /embedding/i }))
    await waitFor(() => expect(screen.getByRole('textbox', { name: /model id/i })).toHaveValue('embed-large'))
  })

  it('does not show the model id input for exact entries', async () => {
    setupFetchMock([availableModelsEntry(CHAT_MODELS)])
    renderPlaygroundPage()
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-alpha'))
    expect(screen.queryByRole('textbox', { name: /model id/i })).toBeNull()
  })
})

describe('PlaygroundPage session binding', () => {
  async function send(apiKey?: string) {
    setupFetchMock([
      { matcher: (url) => url.includes('/me/available-models'), response: { models: CHAT_MODELS } },
    ])
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_mine')
    sessionToken()
    renderPlaygroundPage()
    if (apiKey) await userEvent.type(screen.getByPlaceholderText('Session key (default)'), apiKey)
    await userEvent.type(screen.getByPlaceholderText('Type your message...'), 'private text')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Send message' })).toBeEnabled())
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_other')
    await userEvent.click(screen.getByRole('button', { name: 'Send message' }))
    return vi.mocked(fetch).mock.calls.filter((c) => String(c[0]).includes('/chat/completions'))
  }

  it('does not send the chat with the token of another session', async () => {
    expect(await send()).toHaveLength(0)
    localStorage.clear()
  })

  it('still sends with an API key typed by hand', async () => {
    const calls = await send('vl_uk_typed')
    expect(calls).toHaveLength(1)
    expect((calls[0][1]?.headers as Record<string, string>).Authorization).toBe('Bearer vl_uk_typed')
    localStorage.clear()
  })
})

describe('PlaygroundPage - focus after an answer', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
  })

  /** Sends a message and holds the answer back until release() is called. */
  async function sendAndHold() {
    setupFetchMock([
      availableModelsEntry(CHAT_MODELS),
      {
        matcher: (u) => u.includes('/api/v1/playground/chat/completions'),
        method: 'POST',
        response: { choices: [{ message: { content: 'real answer' } }] },
      },
    ])
    const respond = vi.mocked(fetch).getMockImplementation()!
    let release = () => {}
    const held = new Promise<void>((resolve) => {
      release = resolve
    })
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      if (String(input).includes('/chat/completions')) await held
      return respond(input, init)
    })
    renderPlaygroundPage()
    await waitFor(() => expect(getModelSelect()).toHaveTextContent('chat-alpha'))
    await userEvent.click(screen.getByRole('switch', { name: 'Stream response' }))
    const box = screen.getByPlaceholderText('Type your message...')
    await userEvent.type(box, 'hello')
    await userEvent.click(screen.getByRole('button', { name: /send message/i }))
    expect(box).toBeDisabled()
    return { box, release }
  }

  async function arrive(release: () => void) {
    release()
    await screen.findByText('real answer')
    await waitFor(() => expect(screen.getByPlaceholderText('Type your message...')).toBeEnabled())
  }

  it('gives the focus back to the message box', async () => {
    const { box, release } = await sendAndHold()
    await arrive(release)
    await waitFor(() => expect(box).toHaveFocus())
  })

  it('takes the focus back when the browser dropped it on the body', async () => {
    const { box, release } = await sendAndHold()
    // jsdom is in no hurry to blur a disabled control, so go by way of another.
    const other = screen.getByLabelText('API key override')
    await userEvent.click(other)
    act(() => other.blur())
    expect(document.body).toHaveFocus()
    await arrive(release)
    await waitFor(() => expect(box).toHaveFocus())
  })

  it('leaves the focus on a field the user went to meanwhile', async () => {
    const { release } = await sendAndHold()
    const other = screen.getByLabelText('API key override')
    await userEvent.click(other)
    // Without a credential change, which would cancel the request.
    await arrive(release)
    expect(other).toHaveFocus()
  })
})
