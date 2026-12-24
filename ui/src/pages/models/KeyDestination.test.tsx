import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { destinationOf, KEY_AGAIN_ERROR } from './keyDestination'
import { balanced, baseUrlBox, deployment, loaded, model, saveButton, serve, type Server } from './testServer'
import { flush, renderModels } from './testHarness'

beforeEach(() => vi.restoreAllMocks())

const URL_A = 'https://api.openai.com/v1'
const OTHER = 'https://other.example/v1'
const type = (element: HTMLElement, value: string) => fireEvent.change(element, { target: { value } })
const keyBox = (scope: HTMLElement = document.body) => within(scope).getByLabelText(/^api key/i)
const removeOption = () => screen.queryByRole('switch', { name: 'Save without a key' })
const message = () => screen.queryByText(KEY_AGAIN_ERROR)
const save = () => userEvent.click(saveButton()!)

async function choose(name: RegExp, option: RegExp, scope: HTMLElement = document.body) {
  await userEvent.click(within(scope).getByRole('combobox', { name }))
  await userEvent.click(screen.getByRole('option', { name: option }))
}

async function open(over: Parameters<typeof model>[0] = {}): Promise<Server> {
  const server = serve({ models: [model(over)] })
  renderModels('/models/m1')
  await loaded()
  return server
}

const bedrock = {
  provider: 'bedrock',
  base_url: '',
  region: 'eu-central-1',
  bedrock_model_id: 'x.model-v1:0',
  bedrock_auth: 'api_key' as const,
}

const required = { status: 400, code: 'api_key_required', message: 'the api_key has to be entered again' }
const changed = { status: 409, code: 'conflict', message: 'server destination changed, retry' }

// The cases of TestNewDestination in internal/provider/destination_test.go.
describe('destinationOf', () => {
  type Target = [provider: string, baseUrl: string, region?: string]
  const region = 'eu-central-1'
  const openai = (url: string): Target => ['openai', url]
  const bedrockAt = (url: string, at: string = region): Target => ['bedrock', url, at]
  const of = ([provider, url, at = '']: Target) => destinationOf(provider, url, at)
  const api = 'https://api.example.com'
  const bare = 'api.example.com/v1'

  it.each<[string, Target, Target]>([
    ['identical', openai(`${api}/v1`), openai(`${api}/v1`)],
    ['path', openai(`${api}/v1`), openai(`${api}/v2/x`)],
    ['query and fragment', openai(api), openai(`${api}?a=1#f`)],
    ['trailing slash', openai(`${api}/v1`), openai(`${api}/v1/`)],
    ['host case', openai(api), openai('https://API.Example.COM')],
    ['scheme case', openai(api), openai('HTTPS://api.example.com')],
    ['default https port', openai(api), openai(`${api}:443`)],
    ['default http port', openai('http://api.example.com'), openai('http://api.example.com:80')],
    ['empty port', openai(api), openai(`${api}:`)],
    ['ipv6 default port', openai('https://[::1]'), openai('https://[::1]:443')],
    ['leading zeros', openai(api), openai(`${api}:0443`)],
    ['leading zeros on another port', openai('http://api.example.com:8000'), openai('http://api.example.com:008000')],
    ['port zero', openai(`${api}:0`), openai(`${api}:000`)],
    ['ipv6 address case', openai('https://[FE80::1%25en0]'), openai('https://[fe80::1%25en0]')],
    ['no scheme unchanged', openai(bare), openai(bare)],
    ['bedrock region with base url', bedrockAt(OTHER), bedrockAt(OTHER, 'us-east-1')],
    ['bedrock regional default spelled out', bedrockAt(''), bedrockAt(`https://bedrock-runtime.${region}.amazonaws.com`)],
    ['region of another provider', ['openai', api, region], openai(api)],
  ])('%s is one server', (_, a, b) => expect(of(a)).toBe(of(b)))

  it.each<[string, Target, Target]>([
    ['port zero is not the default', openai(api), openai(`${api}:0`)],
    ['ipv6 zone case', openai('https://[fe80::1%25En0]'), openai('https://[fe80::1%25en0]')],
    ['provider', openai(api), ['vllm', api]],
    ['scheme', openai(api), openai('http://api.example.com')],
    ['scheme with same port', openai(`${api}:8000`), openai('http://api.example.com:8000')],
    ['host', openai(api), openai('https://api.example.org')],
    ['subdomain', openai(api), openai('https://eu.api.example.com')],
    ['port', openai(api), openai(`${api}:8443`)],
    ['userinfo does not name the host', openai(api), openai(`${api}@other.example`)],
    ['non ascii look alike', openai('https://k.example.com'), openai('https://\u212a.example.com')],
    ['no scheme', openai('api.example.com'), openai('other.example.com')],
    ['empty to url', openai(''), openai(api)],
    ['no scheme other path', openai(bare), openai('api.example.com/v2')],
    ['no scheme gets one', openai(bare), openai(`${api}/v1`)],
    ['no scheme with port', openai('localhost:8000/v1'), openai('http://localhost:8000/v1')],
    ['bedrock region without base url', bedrockAt(''), bedrockAt('', 'us-east-1')],
    ['bedrock base url removed', bedrockAt(OTHER), bedrockAt('')],
  ])('%s is another server', (_, a, b) => expect(of(a)).not.toBe(of(b)))
})

describe('model page', () => {
  it('blocks a host change until the key is entered again, and focuses the field', async () => {
    const server = await open()
    type(baseUrlBox(), OTHER)
    expect(keyBox()).toHaveAccessibleDescription(KEY_AGAIN_ERROR)
    expect(message()).toBeInTheDocument()
    expect(keyBox()).toHaveAttribute('aria-invalid', 'true')
    await save()
    await waitFor(() => expect(keyBox()).toHaveFocus())
    expect(server.writes).toHaveLength(0)
  })

  it('asks after a provider change', async () => {
    const server = await open()
    await choose(/provider/i, /vllm/i)
    expect(message()).toBeInTheDocument()
    await save()
    expect(server.writes).toHaveLength(0)
  })

  it('saves a change of the path alone', async () => {
    const server = await open()
    type(baseUrlBox(), 'https://API.openai.com:443/v2')
    expect(message()).toBeNull()
    expect(removeOption()).toBeNull()
    await save()
    await waitFor(() => expect(server.writes).toHaveLength(1))
    expect(server.writes[0].body).toEqual({ base_url: 'https://API.openai.com:443/v2' })
  })

  it('drops the message when the server is changed back', async () => {
    await open()
    type(baseUrlBox(), OTHER)
    type(baseUrlBox(), `${URL_A}/x`)
    expect(message()).toBeNull()
    expect(removeOption()).toBeNull()
  })

  it('sends a new key with the new server', async () => {
    const server = await open()
    type(baseUrlBox(), OTHER)
    type(keyBox(), 'sk-new')
    expect(message()).toBeNull()
    await save()
    await waitFor(() => expect(server.writes).toHaveLength(1))
    expect(server.writes[0].body).toEqual({ provider: 'openai', base_url: OTHER, api_key: 'sk-new' })
  })

  it('removes the key when asked to, for that server only', async () => {
    const server = await open()
    type(baseUrlBox(), OTHER)
    await userEvent.click(removeOption()!)
    expect(message()).toBeNull()
    type(baseUrlBox(), 'https://third.example')
    expect(removeOption()).not.toBeChecked()
    expect(message()).toBeInTheDocument()
    await userEvent.click(removeOption()!)
    await save()
    await waitFor(() => expect(server.writes).toHaveLength(1))
    expect(server.writes[0].body).toEqual({ base_url: 'https://third.example', api_key: '' })
  })

  it('shows a refusal of the server at the field and keeps the input', async () => {
    const server = await open()
    server.fail = () => required
    type(baseUrlBox(), `${URL_A}/x`)
    await save()
    expect(await screen.findByText(KEY_AGAIN_ERROR)).toBeInTheDocument()
    await waitFor(() => expect(keyBox()).toHaveFocus())
    expect(baseUrlBox()).toHaveValue(`${URL_A}/x`)
    expect(screen.queryByText(required.message)).toBeNull()
    expect(removeOption()).toBeInTheDocument()
  })

  it('offers a reload after a conflict and keeps the input', async () => {
    const server = await open()
    server.fail = () => changed
    type(baseUrlBox(), `${URL_A}/x`)
    await save()
    const reload = await screen.findByRole('button', { name: 'Reload' })
    expect(screen.getByText('This entry was changed meanwhile.')).toBeInTheDocument()
    server.models = [model({ name: 'renamed' })]
    await userEvent.click(reload)
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Reload' })).toBeNull())
    expect(screen.getByRole('textbox', { name: /^name$/i })).toHaveValue('renamed')
    expect(baseUrlBox()).toHaveValue(`${URL_A}/x`)
  })

  it('does not offer a reload for another conflict', async () => {
    const server = await open()
    server.fail = () => ({ status: 409, message: 'model name already exists' })
    type(screen.getByRole('textbox', { name: /^name$/i }), 'taken')
    await save()
    expect(await screen.findByText('model name already exists')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Reload' })).toBeNull()
  })

  it('never asks an entry without a key', async () => {
    const server = await open({ provider: 'vllm', base_url: 'http://localhost:8000/v1', has_api_key: false })
    type(baseUrlBox(), OTHER)
    expect(message()).toBeNull()
    expect(removeOption()).toBeNull()
    expect(keyBox()).toHaveAccessibleDescription('No key stored. Encrypted at rest, never shown again')
    expect(keyBox()).toHaveAttribute('placeholder', 'sk-...')
    expect(screen.queryByText(/stored api key is not used/i)).toBeNull()
    await save()
    await waitFor(() => expect(server.writes).toHaveLength(1))
    expect(server.writes[0].body).toEqual({ base_url: OTHER })
  })

  it('says that a key is stored without showing any of it', async () => {
    await open()
    expect(keyBox()).toHaveValue('')
    expect(keyBox()).toHaveAttribute('placeholder', 'Leave empty to keep current key')
    expect(screen.getByText(/stored api key is not used/i)).toBeInTheDocument()
  })

  it('asks when the server reports a key that was stored meanwhile', async () => {
    const server = await open({ has_api_key: false })
    server.fail = () => required
    type(baseUrlBox(), OTHER)
    await save()
    expect(await screen.findByText(KEY_AGAIN_ERROR)).toBeInTheDocument()
    expect(baseUrlBox()).toHaveValue(OTHER)
    expect(removeOption()).toBeInTheDocument()
  })

  it('requires a key for a Bedrock entry that has none', async () => {
    const server = await open({ ...bedrock, has_api_key: false })
    type(screen.getByRole('textbox', { name: /bedrock model id/i }), 'y.model-v1:0')
    await save()
    expect(await screen.findByText(/api key is required when authentication/i)).toBeInTheDocument()
    expect(server.writes).toHaveLength(0)
  })

  it('does not ask an IAM entry about its region', async () => {
    const server = await open({ ...bedrock, bedrock_auth: 'iam', has_api_key: false })
    type(screen.getByRole('textbox', { name: /aws region/i }), 'us-east-1')
    expect(message()).toBeNull()
    await save()
    await waitFor(() => expect(server.writes).toHaveLength(1))
  })

  it('asks for a Bedrock key when the region moves the endpoint', async () => {
    const server = await open(bedrock)
    type(screen.getByRole('textbox', { name: /aws region/i }), 'us-east-1')
    expect(message()).toBeInTheDocument()
    expect(removeOption()).toBeNull()
    await save()
    expect(server.writes).toHaveLength(0)
    type(screen.getByRole('textbox', { name: /aws region/i }), 'EU-central-1')
    expect(message()).toBeNull()
  })

  it('does not ask for a Bedrock region change behind a base URL', async () => {
    await open({ ...bedrock, base_url: 'https://proxy.example' })
    type(screen.getByRole('textbox', { name: /aws region/i }), 'us-east-1')
    expect(message()).toBeNull()
  })
})

describe('deployment card', () => {
  async function openCard(over: Partial<typeof deployment> & Record<string, unknown> = {}) {
    const stored = { ...deployment, ...over }
    const server = serve({ models: [model({ ...balanced(), deployments: [stored] })] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.click(screen.getByRole('button', { name: /edit deployment/i }))
    const card = screen.getByRole('group', { name: 'Edit Deployment' })
    const url = within(card).getByRole('textbox', { name: /base url/i })
    const submit = () => userEvent.click(within(card).getByRole('button', { name: 'Save Deployment' }))
    return { server, card, url, submit }
  }

  it('blocks a host change and focuses the key field', async () => {
    const { server, card, url, submit } = await openCard()
    type(url, OTHER)
    expect(message()).toBeInTheDocument()
    await submit()
    await waitFor(() => expect(keyBox(card)).toHaveFocus())
    expect(server.writes).toHaveLength(0)
  })

  it('asks after a provider change', async () => {
    const { server, card, submit } = await openCard()
    await choose(/provider/i, /vllm/i, card)
    expect(message()).toBeInTheDocument()
    await submit()
    expect(server.writes).toHaveLength(0)
  })

  it('saves a change of the path alone', async () => {
    const { server, url, submit } = await openCard()
    type(url, 'https://a.example/v2')
    expect(message()).toBeNull()
    await submit()
    await waitFor(() => expect(server.writes).toHaveLength(1))
    expect(server.writes[0].body).toEqual({ base_url: 'https://a.example/v2' })
  })

  it('drops the message when changed back or emptied', async () => {
    const { url } = await openCard()
    type(url, OTHER)
    type(url, '')
    expect(message()).toBeNull()
    type(url, OTHER)
    type(url, 'https://a.example/v1')
    expect(message()).toBeNull()
  })

  it('sends a new key with the new server', async () => {
    const { server, card, url, submit } = await openCard()
    type(url, OTHER)
    type(keyBox(card), 'sk-new')
    await submit()
    await waitFor(() => expect(server.writes).toHaveLength(1))
    expect(server.writes[0].body).toEqual({ provider: 'openai', base_url: OTHER, api_key: 'sk-new' })
  })

  it('removes the key when asked to', async () => {
    const { server, url, submit } = await openCard()
    type(url, OTHER)
    await userEvent.click(removeOption()!)
    expect(message()).toBeNull()
    await submit()
    await waitFor(() => expect(server.writes).toHaveLength(1))
    expect(server.writes[0].body).toEqual({ base_url: OTHER, api_key: '' })
  })

  it('shows a refusal of the server at the field and keeps the input', async () => {
    const { server, card, url, submit } = await openCard()
    server.fail = () => required
    type(url, 'https://a.example/v2')
    await submit()
    expect(await screen.findByText(KEY_AGAIN_ERROR)).toBeInTheDocument()
    await waitFor(() => expect(keyBox(card)).toHaveFocus())
    expect(url).toHaveValue('https://a.example/v2')
    expect(screen.queryByText(required.message)).toBeNull()
  })

  it('reloads after a conflict, keeps the input and compares with the fresh entry', async () => {
    const { server, url, submit } = await openCard()
    server.fail = () => changed
    type(url, 'https://a.example/v2')
    await submit()
    const reload = await screen.findByRole('button', { name: 'Reload' })
    server.models = [
      model({ ...balanced(), deployments: [{ ...deployment, base_url: 'https://moved.example/v1' }] }),
    ]
    await userEvent.click(reload)
    expect(await screen.findByText(KEY_AGAIN_ERROR)).toBeInTheDocument()
    expect(url).toHaveValue('https://a.example/v2')
    expect(screen.queryByRole('button', { name: 'Reload' })).toBeNull()
  })

  it('does not ask when no key can be stored', async () => {
    const { card } = await openCard({ ...bedrock, bedrock_auth: 'iam' })
    type(within(card).getByRole('textbox', { name: /aws region/i }), 'us-east-1')
    expect(message()).toBeNull()
  })

  it('never asks a deployment without a key', async () => {
    const { server, card, url, submit } = await openCard({ has_api_key: false })
    type(url, OTHER)
    expect(message()).toBeNull()
    expect(removeOption()).toBeNull()
    expect(keyBox(card)).toHaveAccessibleDescription('No key stored. Encrypted at rest, never shown again')
    await submit()
    await waitFor(() => expect(server.writes).toHaveLength(1))
    expect(server.writes[0].body).toEqual({ base_url: OTHER })
  })

  it('says that a key is stored without showing any of it', async () => {
    const { card } = await openCard()
    expect(keyBox(card)).toHaveValue('')
    expect(keyBox(card)).toHaveAccessibleDescription('Leave empty to keep current key')
  })

  it('asks when the server reports a key that was stored meanwhile', async () => {
    const { server, url, submit } = await openCard({ has_api_key: false })
    server.fail = () => required
    type(url, OTHER)
    await submit()
    expect(await screen.findByText(KEY_AGAIN_ERROR)).toBeInTheDocument()
    expect(url).toHaveValue(OTHER)
    expect(removeOption()).toBeInTheDocument()
  })

  it('treats a conflict when adding as a name conflict', async () => {
    const server = serve({ models: [balanced()] })
    renderModels('/models/m1')
    await loaded()
    server.fail = () => ({ status: 409, message: 'deployment name already exists' })
    await userEvent.click(screen.getByRole('button', { name: /add deployment/i }))
    const card = screen.getByRole('group', { name: 'New Deployment' })
    type(within(card).getByRole('textbox', { name: /^name$/i }), 'primary')
    type(within(card).getByRole('textbox', { name: /base url/i }), OTHER)
    await userEvent.click(within(card).getByRole('button', { name: 'Add Deployment' }))
    expect(await screen.findByText('deployment name already exists')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Reload' })).toBeNull()
  })

  it('asks for a Bedrock key when the region moves the endpoint', async () => {
    const { server, card, submit } = await openCard(bedrock)
    type(within(card).getByRole('textbox', { name: /aws region/i }), 'us-east-1')
    expect(message()).toBeInTheDocument()
    expect(removeOption()).toBeNull()
    await submit()
    expect(server.writes).toHaveLength(0)
  })
})

describe('create page', () => {
  it('treats a conflict as a name conflict', async () => {
    const server = serve({ models: [] })
    server.fail = () => ({ status: 409, message: 'model name already exists' })
    renderModels('/models/new')
    type(await loaded(), 'taken')
    type(baseUrlBox(), URL_A)
    await userEvent.click(screen.getByRole('button', { name: /add model/i }))
    expect(await screen.findByText('model name already exists')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Reload' })).toBeNull()
    expect(screen.getByRole('textbox', { name: /^name$/i })).toHaveValue('taken')
  })

  it('never asks, in either mode or for a draft deployment', async () => {
    serve({ models: [] })
    renderModels('/models/new')
    await loaded()
    type(baseUrlBox(), URL_A)
    type(keyBox(), 'sk-x')
    await choose(/provider/i, /vllm/i)
    await userEvent.click(screen.getByRole('tab', { name: /load balanced/i }))
    await userEvent.click(screen.getByRole('button', { name: /add deployment/i }))
    const card = screen.getByRole('group', { name: 'New Deployment' })
    type(within(card).getByRole('textbox', { name: /base url/i }), OTHER)
    await choose(/provider/i, /vllm/i, card)
    await userEvent.click(screen.getByRole('tab', { name: /single endpoint/i }))
    await flush()
    expect(message()).toBeNull()
    expect(removeOption()).toBeNull()
  })
})
