import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { modelQueryKey, type ModelResponse } from '../../hooks/useModels'
import { LOCAL_STORAGE_KEY } from '../../lib/constants'
import { balanced, baseUrlBox, deployment, loaded, model, nameBox, question, saveButton, serve } from './testServer'
import { flush, renderModels } from './testHarness'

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

  it('is cleared, with a reason, when the server changes the endpoint of the model', async () => {
    const server = serve({ models: [model()] })
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(keyBox(), 'sk-typed')
    server.models = [model({ base_url: 'https://elsewhere.example' })]
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    await waitFor(() => expect(baseUrlBox()).toHaveValue('https://elsewhere.example'))
    expect(keyBox()).toHaveValue('')
    expect(screen.getByText(/the entered key was cleared/i)).toBeInTheDocument()
  })

  it('is cleared, with a reason, when the server changes the endpoint of a deployment', async () => {
    const server = serve({ models: [balanced()] })
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(keyBox(await editStoredCard()), 'sk-typed')
    server.models = [{ ...balanced(), deployments: [{ ...deployment, base_url: 'https://elsewhere.example' }] }]
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    const open = card('Edit Deployment')
    await waitFor(() =>
      expect(within(open).getByRole('textbox', { name: /base url/i })).toHaveValue('https://elsewhere.example'),
    )
    expect(keyBox(open)).toHaveValue('')
    expect(within(open).getByText(/the entered key was cleared/i)).toBeInTheDocument()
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

  it('unlocks the model save when the saving card was moved by a refetch', async () => {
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

describe('5: an older save response', () => {
  it('does not replace a newer refetch in the cache', async () => {
    const saving = gate()
    const server = serve({ models: [model()] })
    let holdReads = false
    server.hold = (method) => {
      if (method === 'PATCH') return saving.promise
      return holdReads ? gate().promise : undefined
    }
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    await userEvent.click(saveButton()!)
    // Something else changes the model after the save was answered, and a refetch sees it.
    server.models = [model({ name: 'gpt-4ox', is_active: false })]
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    holdReads = true
    saving.release()
    expect(await screen.findByText('Model updated')).toBeInTheDocument()
    expect(queryClient.getQueryData<ModelResponse>(modelQueryKey('m1'))?.is_active).toBe(false)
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
