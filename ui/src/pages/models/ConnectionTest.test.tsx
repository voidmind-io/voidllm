/** "Test Connection" with the stored key of a saved model. */
import { fireEvent, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { baseUrlBox, loaded, model, saveButton, serve } from './testServer'
import { openCreatePage, renderModels } from './testHarness'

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

  it('changes nothing in the form, and the stored key works again at the saved address', async () => {
    const server = await open()
    setUrl(OTHER)
    await runTest()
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
