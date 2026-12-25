import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { modelQueryKey, type ModelResponse } from '../../hooks/useModels'
import { LOCAL_STORAGE_KEY } from '../../lib/constants'
import { balanced, baseUrlBox, deployment, loaded, model, nameBox, question, saveButton, serve } from './testServer'
import { SERVER_CHANGED_ERROR } from './keyDestination'
import { flush, renderModels } from './testHarness'
import * as localIds from '../../lib/localId'

interface NodeProcess {
  listeners: (event: string) => ((reason: unknown) => void)[]
  removeAllListeners: (event: string) => void
  on: (event: string, listener: (reason: unknown) => void) => void
}

/** Collects unhandled rejections, which the test runner would otherwise fail on by itself. */
function catchRejections() {
  const node = (globalThis as unknown as { process: NodeProcess }).process
  const listeners = node.listeners('unhandledRejection')
  node.removeAllListeners('unhandledRejection')
  const caught = vi.fn()
  node.on('unhandledRejection', caught)
  return {
    caught,
    restore() {
      node.removeAllListeners('unhandledRejection')
      for (const listener of listeners) node.on('unhandledRejection', listener)
    },
  }
}

function gate() {
  let release: () => void = () => {}
  const promise = new Promise<void>((resolve) => {
    release = resolve
  })
  return { promise, release: () => release() }
}

const keyBox = (within_: HTMLElement = document.body) => within(within_).getByLabelText(/^api key/i)
const nav = (router: { navigate: (to: string) => Promise<void> }, to: string) => act(() => router.navigate(to))
const card = (name: 'New Deployment' | 'Edit Deployment' = 'New Deployment') => screen.getByRole('group', { name })

async function pick(container: HTMLElement, label: RegExp, option: string | RegExp) {
  await userEvent.click(within(container).getByRole('combobox', { name: label }))
  await userEvent.click(await screen.findByRole('option', { name: option }))
}

async function editStoredCard() {
  await userEvent.click(screen.getByRole('button', { name: 'Edit deployment' }))
  return card('Edit Deployment')
}

/** Fills the open draft card of the create page and adds it. */
async function addDraft(name: string, provider?: string) {
  await userEvent.click(screen.getByRole('button', { name: '+ Add Deployment' }))
  if (provider) await pick(card(), /provider/i, provider)
  await userEvent.type(within(card()).getByRole('textbox', { name: /^name$/i }), name)
  await userEvent.type(within(card()).getByRole('textbox', { name: /base url/i }), `https://${name}.example/v1`)
  await userEvent.click(within(card()).getByRole('button', { name: 'Add' }))
}

/** Two clicks before React has a chance to disable the button. */
const doubleClick = (button: HTMLElement) =>
  act(async () => {
    button.click()
    button.click()
  })

beforeEach(() => vi.restoreAllMocks())
afterEach(() => vi.unstubAllGlobals())

describe('1: a typed key stays with its endpoint', () => {
  it('is cleared by a provider change in the model form', async () => {
    serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.type(keyBox(), 'sk-typed')
    await pick(document.body, /^provider/i, 'Anthropic')
    expect(keyBox()).toHaveValue('')
  })

  it('is cleared with the URL by a provider change in a new deployment card', async () => {
    serve({ models: [balanced()] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.click(screen.getByRole('button', { name: '+ Add Deployment' }))
    await userEvent.type(within(card()).getByRole('textbox', { name: /base url/i }), 'https://a.example')
    await userEvent.type(keyBox(card()), 'sk-typed')
    await pick(card(), /provider/i, 'Anthropic')
    expect(keyBox(card())).toHaveValue('')
    expect(within(card()).getByRole('textbox', { name: /base url/i })).toHaveValue('')
  })

})

describe('1: a typed key is saved with the endpoint on the screen', () => {
  it('sends provider and URL of the model with the key', async () => {
    const server = serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.type(keyBox(), 'sk-typed')
    expect(screen.getByText('Unsaved changes (1)')).toBeInTheDocument()
    await userEvent.click(saveButton()!)
    await waitFor(() =>
      expect(server.writes[0]?.body).toEqual({
        api_key: 'sk-typed',
        provider: 'openai',
        base_url: 'https://api.openai.com/v1',
      }),
    )
  })

  it('keeps the key over a refetch of the same server and sends the URL that the form then shows', async () => {
    const server = serve({ models: [model()] })
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(keyBox(), 'sk-typed')
    server.models = [model({ base_url: 'https://api.openai.com/v1/' })]
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    await waitFor(() => expect(baseUrlBox()).toHaveValue('https://api.openai.com/v1/'))
    expect(keyBox()).toHaveValue('sk-typed')
    await userEvent.click(saveButton()!)
    await waitFor(() => expect(server.writes[0]?.body).toMatchObject({ base_url: 'https://api.openai.com/v1/' }))
  })

  it('drops the key when a refetch moves the server', async () => {
    const server = serve({ models: [model()] })
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(keyBox(), 'sk-typed')
    server.models = [model({ base_url: 'https://elsewhere.example' })]
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    await waitFor(() => expect(baseUrlBox()).toHaveValue('https://elsewhere.example'))
    expect(keyBox()).toHaveValue('')
    expect(screen.getByText(SERVER_CHANGED_ERROR)).toBeInTheDocument()
  })

  it('drops the key when a refetch moves the path alone', async () => {
    const server = serve({ models: [model()] })
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(keyBox(), 'sk-typed')
    server.models = [model({ base_url: 'https://api.openai.com/v2' })]
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    await waitFor(() => expect(baseUrlBox()).toHaveValue('https://api.openai.com/v2'))
    expect(keyBox()).toHaveValue('')
    expect(screen.getByText(SERVER_CHANGED_ERROR)).toBeInTheDocument()
  })

  it('sends every Bedrock endpoint field with the key, an empty URL included', async () => {
    const stored = model({ provider: 'bedrock', base_url: '', region: 'eu-central-1', bedrock_model_id: 'id' })
    const server = serve({ models: [stored] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.type(keyBox(), 'abwk')
    await userEvent.click(saveButton()!)
    await waitFor(() =>
      expect(server.writes[0]?.body).toEqual({
        api_key: 'abwk',
        provider: 'bedrock',
        base_url: '',
        region: 'eu-central-1',
        bedrock_model_id: 'id',
        bedrock_auth: 'api_key',
        bedrock_role_arn: '',
      }),
    )
  })

  it('sends the endpoint of an open card, not one that arrived behind it', async () => {
    const azure = { ...deployment, provider: 'azure', azure_deployment: 'd', azure_api_version: 'v' }
    const server = serve({ models: [{ ...balanced(), deployments: [azure] }] })
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    const open = await editStoredCard()
    await userEvent.type(keyBox(open), 'sk-typed')
    server.models = [{ ...balanced(), deployments: [{ ...azure, base_url: 'https://elsewhere.example' }] }]
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    await userEvent.click(within(open).getByRole('button', { name: /save deployment/i }))
    await waitFor(() =>
      expect(server.writes[0]?.body).toEqual({
        api_key: 'sk-typed',
        provider: 'azure',
        base_url: 'https://a.example/v1',
        azure_deployment: 'd',
        azure_api_version: 'v',
      }),
    )
  })
})

describe('2: one open draft card', () => {
  it('does not let another card be opened over an open one', async () => {
    serve({ models: [] })
    renderModels('/models/new?mode=loadbalanced')
    await loaded()
    await addDraft('one')
    await addDraft('two')
    const edits = () => screen.getAllByRole('button', { name: 'Edit deployment' })
    await userEvent.click(edits()[0])
    expect(edits()).toHaveLength(1)
    expect(edits()[0]).toBeDisabled()
  })
})

describe('3: another copy or mode on the create page', () => {
  it.each(['/models/new?from=m1', '/models/new?mode=loadbalanced'])('asks before a filled form goes to %s', async (to) => {
    serve({ models: [model()] })
    const { router } = renderModels('/models/new')
    await userEvent.type(await loaded(), 'llama')
    await nav(router, to)
    expect(question()).toBeInTheDocument()
    expect(router.state.location.search).toBe('')
    await userEvent.click(screen.getByRole('button', { name: 'Discard changes' }))
    await waitFor(() => expect(nameBox()).toHaveValue(''))
    expect(`${router.state.location.pathname}${router.state.location.search}`).toBe(to)
  })

  it('does not ask when only the mode changes beside a ?from, which the page ignores', async () => {
    serve({ models: [model()] })
    const { router } = renderModels('/models/new?from=m1')
    await userEvent.type(await loaded(), 'copy')
    await nav(router, '/models/new?from=m1&mode=loadbalanced')
    expect(question()).toBeNull()
    expect(nameBox()).toHaveValue('copy')
  })

  it('does not navigate from a create whose form is gone', async () => {
    const posting = gate()
    const server = serve({ models: [model()] })
    server.hold = (method) => (method === 'POST' ? posting.promise : undefined)
    const { router } = renderModels('/models/new?mode=loadbalanced')
    await userEvent.type(await loaded(), 'pool')
    await addDraft('one')
    await userEvent.click(screen.getByRole('button', { name: 'Add Model' }))
    // Without a session the guard holds nothing back, so the form is replaced.
    localStorage.removeItem(LOCAL_STORAGE_KEY)
    await nav(router, '/models/new?from=m1')
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_test')
    posting.release()
    await waitFor(() => expect(server.writes).toHaveLength(2))
    await flush()
    expect(router.state.location.pathname).toBe('/models/new')
  })
})

describe('4: saves do not overlap', () => {
  async function editBoth() {
    renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    const open = await editStoredCard()
    await userEvent.type(within(open).getByRole('textbox', { name: /^name$/i }), 'y')
    return open
  }

  it('blocks the deployment save while the model is saving', async () => {
    const server = serve({ models: [balanced()] })
    server.hold = (method) => (method === 'PATCH' ? gate().promise : undefined)
    const open = await editBoth()
    await userEvent.click(saveButton()!)
    expect(within(open).getByRole('button', { name: /save deployment/i })).toBeDisabled()
  })

  it('blocks the model save while a deployment is saving', async () => {
    const server = serve({ models: [balanced()] })
    server.hold = (method) => (method === 'PATCH' ? gate().promise : undefined)
    const open = await editBoth()
    await userEvent.click(within(open).getByRole('button', { name: /save deployment/i }))
    expect(saveButton()).toBeDisabled()
  })

  it('waits for a running deployment save before leaving', async () => {
    const saving = gate()
    const server = serve({ models: [balanced()] })
    server.hold = (method) => (method === 'PATCH' ? saving.promise : undefined)
    const { router } = renderModels('/models/m1')
    await loaded()
    const open = await editStoredCard()
    await userEvent.type(within(open).getByRole('textbox', { name: /^name$/i }), 'y')
    await userEvent.click(within(open).getByRole('button', { name: /save deployment/i }))
    await nav(router, '/models')
    expect(screen.getByRole('dialog', { name: 'Saving changes' })).toBeInTheDocument()
    saving.release()
    await waitFor(() => expect(router.state.location.pathname).toBe('/models'))
  })

  it('keeps a card locked that a refetch moved while it saves', async () => {
    const saving = gate()
    const server = serve({ models: [balanced()] })
    server.hold = (method) => (method === 'PATCH' ? saving.promise : undefined)
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    const open = await editStoredCard()
    await userEvent.type(within(open).getByRole('textbox', { name: /^name$/i }), 'y')
    await userEvent.click(within(open).getByRole('button', { name: /save deployment/i }))
    server.models = [{ ...balanced(), deployments: [] }]
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    expect(await screen.findByText('0 deployments')).toBeInTheDocument()
    const moved = card('Edit Deployment')
    expect(within(moved).getByRole('textbox', { name: /^name$/i })).toBeDisabled()
    expect(within(moved).getByRole('button', { name: /cancel/i })).toBeDisabled()
    saving.release()
    await waitFor(() => expect(saveButton()).toBeEnabled())
  })

  it('creates a single endpoint once on a double click', async () => {
    const server = serve({ models: [] })
    renderModels('/models/new')
    await userEvent.type(await loaded(), 'llama')
    await userEvent.type(baseUrlBox(), 'https://c.example/v1')
    await doubleClick(screen.getByRole('button', { name: 'Add Model' }))
    await flush()
    expect(server.writes).toHaveLength(1)
  })

  it('saves the model once on a double click', async () => {
    const server = serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    await doubleClick(saveButton()!)
    await flush()
    expect(server.writes).toHaveLength(1)
  })

  it('saves a deployment once on a double click', async () => {
    const server = serve({ models: [balanced()] })
    renderModels('/models/m1')
    await loaded()
    const open = await editStoredCard()
    await userEvent.type(within(open).getByRole('textbox', { name: /^name$/i }), 'y')
    await doubleClick(within(open).getByRole('button', { name: /save deployment/i }))
    await flush()
    expect(server.writes).toHaveLength(1)
  })
})

describe('2: after a save the form and the cache show the same state', () => {
  async function saveAfterAForeignChange(after: (server: ReturnType<typeof serve>) => void) {
    const saving = gate()
    const server = serve({ models: [model()] })
    server.hold = (method) => (method === 'PATCH' ? saving.promise : undefined)
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    await userEvent.click(saveButton()!)
    // Someone else changes the URL after the save was answered, and a refetch sees it.
    server.models = [model({ name: 'gpt-4ox', base_url: 'https://newer.example' })]
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    after(server)
    saving.release()
    expect(await screen.findByText('Model updated')).toBeInTheDocument()
    await flush()
    return queryClient.getQueryData<ModelResponse>(modelQueryKey('m1'))
  }

  it('takes both from a fetch made after the save', async () => {
    const cached = await saveAfterAForeignChange(() => {})
    expect(cached?.base_url).toBe('https://newer.example')
    expect(baseUrlBox()).toHaveValue('https://newer.example')
    expect(saveButton()).toBeNull()
  })

  it('takes both from the save response when that fetch fails', async () => {
    const cached = await saveAfterAForeignChange((server) => {
      server.getStatus = 500
    })
    expect(cached?.base_url).toBe('https://api.openai.com/v1')
    expect(baseUrlBox()).toHaveValue('https://api.openai.com/v1')
  })

  it.each([
    [404, /this model no longer exists/i],
    [403, /no longer have permission/i],
  ])('keeps the error of a fetch answered with %i', async (status, message) => {
    await saveAfterAForeignChange((server) => {
      server.getStatus = status
    })
    expect(screen.getByText(message)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /^delete$/i })).toBeDisabled()
    expect(saveButton()).toBeNull()
  })

  it('locks every field while the save runs, the found model ids included', async () => {
    const server = serve({ models: [model()] })
    server.hold = (method, url) => (method === 'PATCH' && !url.includes('test') ? gate().promise : undefined)
    server.testModels = ['gpt-4o', 'gpt-5']
    renderModels('/models/m1')
    await loaded()
    await userEvent.type(keyBox(), 'sk')
    await userEvent.click(screen.getByRole('button', { name: /test connection/i }))
    await userEvent.click(await screen.findByRole('button', { name: /show 2 model ids/i }))
    await userEvent.click(saveButton()!)
    expect(screen.getByRole('button', { name: 'gpt-5' })).toBeDisabled()
    for (const role of ['textbox', 'spinbutton', 'combobox'] as const) {
      for (const field of screen.getAllByRole(role)) expect(field).toBeDisabled()
    }
    expect(screen.getByLabelText(/^api key/i)).toBeDisabled()
  })
})

describe('6: clearing sends a value the server clears on', () => {
  it('sends an empty timeout', async () => {
    const server = serve({ models: [model({ timeout: '30s' })] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.clear(screen.getByRole('textbox', { name: /timeout/i }))
    await userEvent.click(saveButton()!)
    await waitFor(() => expect(server.writes[0]?.body).toEqual({ timeout: '' }))
  })

  it('sends empty Azure fields and the default weight and priority of a deployment', async () => {
    const azure = {
      ...deployment,
      provider: 'azure',
      azure_deployment: 'd',
      azure_api_version: 'v',
      weight: 3,
      priority: 2,
    }
    const server = serve({ models: [{ ...balanced(), deployments: [azure] }] })
    renderModels('/models/m1')
    await loaded()
    const open = await editStoredCard()
    for (const label of [/azure deployment/i, /azure api version/i, /weight/i, /priority/i]) {
      await userEvent.clear(within(open).getByLabelText(label))
    }
    await userEvent.click(within(open).getByRole('button', { name: /save deployment/i }))
    await waitFor(() =>
      expect(server.writes[0]?.body).toEqual({ azure_deployment: '', azure_api_version: '', weight: 1, priority: 0 }),
    )
  })

  it.each([
    ['an unchanged', deployment],
    [
      'an unchanged Bedrock',
      { ...deployment, provider: 'bedrock', base_url: undefined as unknown as string, region: 'eu-central-1', bedrock_model_id: 'm' },
    ],
  ])('closes %s card without a request', async (_, stored) => {
    const server = serve({ models: [{ ...balanced(), deployments: [stored] }] })
    renderModels('/models/m1')
    await loaded()
    const open = await editStoredCard()
    await userEvent.click(within(open).getByRole('button', { name: /save deployment/i }))
    await flush()
    expect(screen.queryByRole('group', { name: 'Edit Deployment' })).toBeNull()
    expect(server.writes).toEqual([])
  })
})

describe('7: a copy keeps what has no field', () => {
  it('sends Google Cloud settings and the deployment PII filter, and says so', async () => {
    const vertex = {
      ...deployment,
      provider: 'vertex',
      gcp_project: 'proj',
      gcp_location: 'europe-west4',
      pii_filter: true,
    }
    const server = serve({ models: [{ ...balanced(), deployments: [vertex] }] })
    renderModels('/models/new?from=m1')
    await userEvent.type(await loaded(), 'copy')
    expect(screen.getByText(/PII filter on for deployment "primary"/)).toBeInTheDocument()
    expect(screen.getByText(/Google Cloud project proj, location europe-west4 for deployment "primary"/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Add Model' }))
    await waitFor(() => expect(server.writes).toHaveLength(2))
    expect(server.writes[1].body).toMatchObject({ gcp_project: 'proj', gcp_location: 'europe-west4', pii_filter: true })
  })

  it('sends Google Cloud settings of a single endpoint', async () => {
    const server = serve({ models: [model({ provider: 'vertex', gcp_project: 'proj', gcp_location: 'us-central1' })] })
    renderModels('/models/new?from=m1')
    await userEvent.type(await loaded(), 'copy')
    expect(screen.getByText(/Google Cloud project proj, location us-central1/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Add Model' }))
    await waitFor(() => expect(server.writes[0]?.body).toMatchObject({ gcp_project: 'proj', gcp_location: 'us-central1' }))
  })
})

describe('8: a pattern with deployments that cannot back it', () => {
  it.each([
    [['Azure'], /not available for azure/i],
    [['OpenAI', 'Anthropic'], /must use the same provider/i],
  ])('is rejected before any request: %s', async (providers, message) => {
    const server = serve({ models: [] })
    renderModels('/models/new?mode=loadbalanced')
    await userEvent.type(await loaded(), 'gpt-*')
    for (const [i, provider] of providers.entries()) await addDraft(`d${i}`, provider)
    await userEvent.click(screen.getByRole('button', { name: 'Add Model' }))
    await flush()
    expect(screen.getByRole('alert')).toHaveTextContent(message)
    expect(server.writes).toEqual([])
  })
})

describe('9: fallback', () => {
  const embed = model({ id: 'e', name: 'embedder', type: 'embedding' })

  /** The model page with a fallback set and a list of models that cannot be read. */
  async function openWithoutList() {
    serve({ models: [model({ fallback_model_name: 'other' })], features: ['fallback_chains'] })
    const answer = globalThis.fetch
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
        String(input).startsWith('/api/v1/models?')
          ? Promise.resolve({ ok: false, status: 500, statusText: 'status', json: () => Promise.resolve({}) })
          : answer(input, init),
      ),
    )
    renderModels('/models/m1')
    await screen.findByText(/models could not be loaded/i)
  }

  it('keeps the fallback when the same type is chosen while the models could not be loaded', async () => {
    await openWithoutList()
    await userEvent.click(screen.getByRole('combobox', { name: /^type$/i }))
    await userEvent.click(screen.getByRole('option', { name: /^chat/i }))
    expect(screen.queryByText(/fallback "other" was removed/i)).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /save changes/i })).not.toBeInTheDocument()
  })

  it('removes the fallback when another type is chosen while the models could not be loaded', async () => {
    await openWithoutList()
    await userEvent.click(screen.getByRole('combobox', { name: /^type$/i }))
    await userEvent.click(screen.getByRole('option', { name: /^embedding/i }))
    expect(screen.getByText(/fallback "other" was removed/i)).toBeInTheDocument()
  })

  it('is cleared with a note when the type no longer matches', async () => {
    const other = model({ id: 'o', name: 'other' })
    const server = serve({ models: [model({ fallback_model_name: 'other' }), other, embed], features: ['fallback_chains'] })
    renderModels('/models/m1')
    await loaded()
    await waitFor(() => expect(screen.getByRole('combobox', { name: /fallback model/i })).toHaveTextContent('other'))
    await pick(document.body, /^type/i, 'Embedding')
    expect(screen.getByText(/fallback "other" was removed/i)).toBeInTheDocument()
    await userEvent.click(saveButton()!)
    await waitFor(() => expect(server.writes[0]?.body).toEqual({ type: 'embedding', fallback_model_name: '' }))
  })

  it('is cleared when the target is not among the loaded models', async () => {
    const server = serve({ models: [model({ fallback_model_name: 'far-away' })], features: ['fallback_chains'] })
    renderModels('/models/m1')
    await loaded()
    await pick(document.body, /^type/i, 'Embedding')
    expect(screen.getByText(/fallback "far-away" was removed/i)).toBeInTheDocument()
    await userEvent.click(saveButton()!)
    await waitFor(() => expect(server.writes[0]?.body).toEqual({ type: 'embedding', fallback_model_name: '' }))
  })

  it('can be removed without the license', async () => {
    const server = serve({ models: [model({ fallback_model_name: 'other' }), model({ id: 'o', name: 'other' })] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.click(screen.getByRole('button', { name: 'Remove fallback' }))
    await userEvent.click(saveButton()!)
    await waitFor(() => expect(server.writes[0]?.body).toEqual({ fallback_model_name: '' }))
  })

  it('is named as not copied without the license', async () => {
    serve({ models: [model({ fallback_model_name: 'other' }), model({ id: 'o', name: 'other' })] })
    renderModels('/models/new?from=m1')
    await loaded()
    expect(screen.getByText(/fallback model "other": it needs an Enterprise license/i)).toBeInTheDocument()
  })
})

describe('10: switching to Bedrock with an API key', () => {
  it('requires the key for a model', async () => {
    const server = serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    await pick(document.body, /^provider/i, 'AWS Bedrock')
    await userEvent.type(screen.getByRole('textbox', { name: /aws region/i }), 'eu-central-1')
    await userEvent.type(screen.getByRole('textbox', { name: /bedrock model id/i }), 'm')
    await userEvent.clear(baseUrlBox())
    await userEvent.click(saveButton()!)
    await flush()
    expect(keyBox()).toHaveAttribute('aria-invalid', 'true')
    expect(server.writes).toEqual([])
  })

  it('requires the key for a deployment', async () => {
    const server = serve({ models: [balanced()] })
    renderModels('/models/m1')
    await loaded()
    const open = await editStoredCard()
    await pick(open, /provider/i, 'AWS Bedrock')
    await userEvent.type(within(open).getByRole('textbox', { name: /aws region/i }), 'eu-central-1')
    await userEvent.type(within(open).getByRole('textbox', { name: /bedrock model id/i }), 'm')
    await userEvent.clear(within(open).getByRole('textbox', { name: /base url/i }))
    await userEvent.click(within(open).getByRole('button', { name: /save deployment/i }))
    await flush()
    expect(keyBox(open)).toHaveAttribute('aria-invalid', 'true')
    expect(server.writes).toEqual([])
  })
})

describe('11: the height of the save bar', () => {
  it('follows the bar when it wraps', async () => {
    let resized: () => void = () => {}
    vi.stubGlobal(
      'ResizeObserver',
      class {
        constructor(callback: () => void) {
          resized = callback
        }
        observe() {}
        disconnect() {}
      },
    )
    let height = 60
    vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockImplementation(() => height)
    serve({ models: [] })
    renderModels('/models/new')
    await loaded()
    const read = () => document.documentElement.style.getPropertyValue('--bottom-bar-height')
    expect(read()).toBe('60px')
    height = 96
    act(() => resized())
    expect(read()).toBe('96px')
  })
})

describe('12: ids in addresses', () => {
  it('are encoded in the duplicate link and the deployment requests', async () => {
    const odd = { ...balanced(), id: 'a&b' }
    const server = serve({ models: [odd] })
    renderModels('/models/a&b')
    await loaded()
    await userEvent.click(screen.getByRole('button', { name: 'Delete deployment' }))
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(server.writes[0]?.url).toBe('/api/v1/models/a%26b/deployments/d1'))
    await userEvent.click(screen.getByRole('button', { name: 'Duplicate' }))
    expect(await screen.findByText(/copy of gpt-4o/i)).toBeInTheDocument()
  })
})

describe('6: a deployment save that ends after the page is gone', () => {
  it('does not resume an earlier navigation', async () => {
    const saving = gate()
    const server = serve({ models: [balanced()] })
    server.hold = (method) => (method === 'PATCH' ? saving.promise : undefined)
    const { router } = renderModels('/models/m1')
    await loaded()
    const open = await editStoredCard()
    await userEvent.type(within(open).getByRole('textbox', { name: /^name$/i }), 'y')
    await userEvent.click(within(open).getByRole('button', { name: /save deployment/i }))
    await nav(router, '/models')
    // The session ends, so the guard lets the next navigation through.
    localStorage.removeItem(LOCAL_STORAGE_KEY)
    await nav(router, '/elsewhere')
    localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_test')
    const rejections = catchRejections()
    try {
      saving.release()
      await flush()
      await flush()
      expect(rejections.caught).not.toHaveBeenCalled()
      expect(router.state.location.pathname).toBe('/elsewhere')
    } finally {
      rejections.restore()
    }
  })
})

describe('7: a success handler that throws', () => {
  it('still releases the save lock', async () => {
    const rejections = catchRejections()
    try {
      serve({ models: [balanced()] })
      renderModels('/models/m1')
      await loaded()
      await userEvent.type(nameBox(), 'x')
      const open = await editStoredCard()
      await userEvent.type(within(open).getByRole('textbox', { name: /^name$/i }), 'y')
      vi.spyOn(localIds, 'localId').mockImplementation(() => {
        throw new Error('toast failed')
      })
      await userEvent.click(within(open).getByRole('button', { name: /save deployment/i }))
      await waitFor(() => expect(saveButton()).toBeEnabled())
      await waitFor(() => expect(rejections.caught).toHaveBeenCalled())
    } finally {
      rejections.restore()
    }
  })
})
