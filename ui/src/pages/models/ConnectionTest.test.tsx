/** "Test Connection" with the stored key of a saved model. */
import { act, fireEvent, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { modelQueryKey } from '../../hooks/useModels'
import { baseUrlBox, loaded, model, saveButton, serve, STORED_KEY_ELSEWHERE, type Server } from './testServer'
import { flush, openCreatePage, renderModels } from './testHarness'

beforeEach(() => vi.restoreAllMocks())

const URL_A = 'https://api.openai.com/v1'
const OTHER = 'https://other.example/v1'
const HINT = /enter the api key above to test this provider and address/i

const testButton = () => screen.getByRole('button', { name: /test connection/i })
const keyBox = () => screen.getByLabelText(/^api key/i)
const setUrl = (value: string) => fireEvent.change(baseUrlBox(), { target: { value } })

async function open(over: Parameters<typeof model>[0] = {}) {
  const server = serve({ models: [model(over)] })
  renderModels('/models/m1')
  await loaded()
  return server
}

async function runTest(answer: RegExp = /Connected/) {
  await userEvent.click(testButton())
  await screen.findByText(answer)
}

describe('testing a saved model', () => {
  it('names the model and leaves the key out, so that the stored one is used', async () => {
    const server = await open()
    await runTest()
    expect(server.writes).toHaveLength(1)
    expect(server.writes[0].body).toEqual({ provider: 'openai', base_url: URL_A, model_name: 'gpt-4o', model_id: 'm1' })
    expect(saveButton()).toBeNull()
  })

  it('sends a typed key', async () => {
    const server = await open()
    fireEvent.change(keyBox(), { target: { value: ' sk-new ' } })
    await runTest()
    expect(server.writes[0].body).toMatchObject({ model_id: 'm1', api_key: 'sk-new' })
    expect(keyBox()).toHaveValue(' sk-new ')
  })

  it('asks for the key before the click when the address changed, and not after changing back', async () => {
    const server = await open()
    expect(screen.queryByText(HINT)).toBeNull()

    setUrl(OTHER)
    expect(screen.getByText(HINT)).toBeInTheDocument()
    expect(testButton()).toHaveAccessibleDescription(HINT)
    expect(server.writes).toHaveLength(0)

    setUrl(URL_A)
    expect(screen.queryByText(HINT)).toBeNull()
    expect(testButton()).not.toHaveAccessibleDescription()
    expect(keyBox()).toHaveAttribute('placeholder', 'Leave empty to keep current key')
  })

  it('drops the hint once a key is typed', async () => {
    await open()
    setUrl(OTHER)
    fireEvent.change(keyBox(), { target: { value: 'sk-new' } })
    expect(screen.queryByText(HINT)).toBeNull()
  })

  it('asks for the key when the provider changed', async () => {
    await open()
    await userEvent.click(screen.getByRole('combobox', { name: /provider/i }))
    await userEvent.click(screen.getByRole('option', { name: /anthropic/i }))
    expect(screen.getByText(HINT)).toBeInTheDocument()
  })

  it('still asks when the key is to be removed on save', async () => {
    await open()
    setUrl(OTHER)
    await userEvent.click(screen.getByRole('switch', { name: 'Save without a key' }))
    expect(screen.getByText(HINT)).toBeInTheDocument()
  })

  it('is refused at a changed address and works with the stored key again at the saved one', async () => {
    const server = await open()
    setUrl(OTHER)
    await runTest(new RegExp(STORED_KEY_ELSEWHERE))
    expect(baseUrlBox()).toHaveValue(OTHER)
    expect(keyBox()).toHaveValue('')
    expect(screen.getByText('Unsaved changes (1)')).toBeInTheDocument()
    expect(screen.getByRole('switch', { name: 'Save without a key' })).not.toBeChecked()

    setUrl(URL_A)
    await runTest()
    expect(server.writes.map((w) => [w.method, w.url])).toEqual([
      ['POST', '/api/v1/models/test-connection'],
      ['POST', '/api/v1/models/test-connection'],
    ])
    expect(server.writes[1].body).toEqual({ provider: 'openai', base_url: URL_A, model_name: 'gpt-4o', model_id: 'm1' })
    expect(saveButton()).toBeNull()
    expect(keyBox()).toHaveAttribute('placeholder', 'Leave empty to keep current key')
  })

  it('shows a failure the server answers', async () => {
    const server = await open()
    server.fail = () => ({ status: 400, message: 'no such model' })
    await runTest(/no such model/)
  })
})

describe('a test result and the saved values', () => {
  async function openWithQuery() {
    const server = serve({ models: [model()] })
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    const refetch = async (next: Parameters<typeof model>[0]) => {
      server.models = [model(next)]
      await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
      // The query tells the page in a later tick.
      await flush()
    }
    return { server, refetch }
  }

  /** Holds the answer of the test back until the returned function is called. */
  function holdTest(server: Server) {
    let release = () => {}
    const held = new Promise<void>((resolve) => {
      release = resolve
    })
    server.hold = (_, url) => (url.includes('/test-connection') ? held : undefined)
    return async () => {
      release()
      await flush()
    }
  }

  async function save() {
    await userEvent.click(saveButton()!)
    await screen.findByText('Model updated')
  }

  const noResult = () => {
    expect(screen.queryByText(/Connected/)).toBeNull()
    expect(testButton()).not.toHaveAttribute('aria-busy')
  }

  const changes = {
    'a new address': () => {
      setUrl(OTHER)
      fireEvent.change(keyBox(), { target: { value: 'sk-new' } })
    },
    'a replaced key': () => fireEvent.change(keyBox(), { target: { value: 'sk-new' } }),
  }

  it.each(Object.entries(changes))('drops a finished result when %s is saved', async (_, change) => {
    await openWithQuery()
    change()
    await runTest()
    await save()
    noResult()
  })

  it.each(Object.entries(changes))('drops a running test when %s is saved', async (_, change) => {
    const { server } = await openWithQuery()
    change()
    const answer = holdTest(server)
    await userEvent.click(testButton())
    await save()
    await answer()
    noResult()
  })

  it('drops a finished result when a refetch brings another address', async () => {
    const { refetch } = await openWithQuery()
    await runTest()
    await refetch({ base_url: OTHER })
    expect(baseUrlBox()).toHaveValue(OTHER)
    noResult()
  })

  it('drops a running test when a refetch brings another address', async () => {
    const { server, refetch } = await openWithQuery()
    const answer = holdTest(server)
    await userEvent.click(testButton())
    await refetch({ base_url: OTHER })
    await answer()
    noResult()
  })

  it('keeps a finished result over a refetch that changes nothing tested', async () => {
    const { refetch } = await openWithQuery()
    await runTest()
    await refetch({ updated_at: '2024-02-01T00:00:00Z', max_context_tokens: 1000 })
    expect(screen.getByText(/Connected/)).toBeInTheDocument()
  })

  it('keeps a running test over a refetch that changes nothing tested', async () => {
    const { server, refetch } = await openWithQuery()
    const answer = holdTest(server)
    await userEvent.click(testButton())
    await refetch({ updated_at: '2024-02-01T00:00:00Z' })
    expect(testButton()).toHaveAttribute('aria-busy', 'true')
    await answer()
    expect(screen.getByText(/Connected/)).toBeInTheDocument()
  })

  it('keeps the result when only a price is saved', async () => {
    await openWithQuery()
    await runTest()
    fireEvent.change(screen.getByRole('spinbutton', { name: /^input price/i }), { target: { value: '2' } })
    await save()
    expect(screen.getByText(/Connected/)).toBeInTheDocument()
  })
})

describe('testing a new model', () => {
  it('sends no model id', async () => {
    const server = serve({ models: [] })
    renderModels('/models')
    await screen.findByRole('button', { name: /add model/i })
    await openCreatePage()
    setUrl(URL_A)
    await runTest()
    expect(server.writes[0].body).toEqual({ provider: 'openai', base_url: URL_A, api_key: '' })
  })
})

describe('a refused Bedrock region', () => {
  const REGION_ERROR = 'AWS region is not valid (e.g. eu-central-1)'

  it('leaves once the region is corrected', async () => {
    const server = serve({ models: [] })
    renderModels('/models')
    await screen.findByRole('button', { name: /add model/i })
    await openCreatePage()
    await userEvent.click(screen.getByRole('combobox', { name: /provider/i }))
    await userEvent.click(screen.getByRole('option', { name: /bedrock/i }))
    const region = screen.getByRole('textbox', { name: /aws region/i })

    // The button needs a model id to be enabled.
    fireEvent.change(screen.getByRole('textbox', { name: /bedrock model id/i }), { target: { value: 'eu.model' } })
    fireEvent.change(region, { target: { value: 'nowhere' } })
    await userEvent.click(testButton())
    expect(screen.getByText(REGION_ERROR)).toBeInTheDocument()
    expect(server.writes).toHaveLength(0)

    fireEvent.change(region, { target: { value: 'eu-central-1' } })
    expect(screen.queryByText(REGION_ERROR)).not.toBeInTheDocument()
  })
})

describe('testing a saved pattern entry', () => {
  it('sends the probe model and drops the result once it changes', async () => {
    const server = await open({ name: 'gemini-*', provider: 'gemini', probe_model: 'gemini-2.5-flash', is_pattern: true })
    await runTest()
    expect(server.writes[0].body).toMatchObject({ model_id: 'm1', probe_model: 'gemini-2.5-flash' })

    fireEvent.change(screen.getByRole('textbox', { name: /probe model/i }), { target: { value: 'gemini-2.5-pro' } })
    expect(screen.queryByText(/Connected/)).not.toBeInTheDocument()
  })
})
