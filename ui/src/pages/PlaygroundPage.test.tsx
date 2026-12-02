import React from 'react'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import PlaygroundPage from './PlaygroundPage'

// ---------------------------------------------------------------------------
// Types used in mocks (mirror the production types)
// ---------------------------------------------------------------------------

interface MockAvailableModel {
  name: string
  type: string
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
    // jsdom does not implement scrollIntoView; PlaygroundPage calls it on
    // every chat history update.
    Element.prototype.scrollIntoView = vi.fn()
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
    expect(body.max_tokens).toBeDefined()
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
    naturalWidth = 64
    naturalHeight = 64
    set src(_v: string) {
      queueMicrotask(() => this.onload?.())
    }
  }

  beforeEach(() => {
    vi.restoreAllMocks()
    Element.prototype.scrollIntoView = vi.fn()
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
    fireEvent.paste(textarea, { clipboardData: { files: [png()] } })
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
})
