import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { onlineManager } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { modelQueryKey } from '../../hooks/useModels'
import { balanced, baseUrlBox, loaded, model, nameBox, question, saveButton, serve } from './testServer'
import { flush, renderModels } from './testHarness'

beforeEach(() => vi.restoreAllMocks())
afterEach(() => onlineManager.setOnline(true))

describe('loading one model', () => {
  it('says that an unknown id does not exist and links back', async () => {
    serve({ models: [] })
    renderModels('/models/nope')
    expect(await screen.findByText(/model not found/i)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /back to models/i })).toHaveAttribute('href', '/models')
  })

  it('says when permission is missing', async () => {
    serve({ models: [model()], getStatus: 403 })
    renderModels('/models/m1')
    expect(await screen.findByText(/do not have permission to view/i)).toBeInTheDocument()
  })

  it('offers a retry after a server error', async () => {
    const server = serve({ models: [model()], getStatus: 500 })
    renderModels('/models/m1')
    const retry = await screen.findByRole('button', { name: /retry/i })
    server.getStatus = undefined
    await userEvent.click(retry)
    expect(await loaded()).toHaveValue('gpt-4o')
  })

  it('keeps the draft and blocks saving when the model is deleted while open', async () => {
    const server = serve({ models: [model()] })
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(baseUrlBox(), '/x')
    server.models = []
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    expect(await screen.findByText(/no longer exists/i)).toBeInTheDocument()
    expect(baseUrlBox()).toHaveValue('https://api.openai.com/v1/x')
    expect(saveButton()).toBeDisabled()
  })

  it('takes over server changes and keeps the edited fields', async () => {
    const server = serve({ models: [model({ has_api_key: false })] })
    const { queryClient } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(baseUrlBox(), '/x')
    server.models = [model({ name: 'renamed', base_url: 'https://api.openai.com/v2', has_api_key: false })]
    await act(() => queryClient.refetchQueries({ queryKey: modelQueryKey('m1') }))
    await waitFor(() => expect(nameBox()).toHaveValue('renamed'))
    expect(baseUrlBox()).toHaveValue('https://api.openai.com/v1/x')
    await userEvent.click(saveButton()!)
    await waitFor(() => expect(server.writes).toHaveLength(1))
    expect(server.writes[0].body).toEqual({ base_url: 'https://api.openai.com/v1/x' })
  })

  it('shows a model from the config file read-only', async () => {
    serve({ models: [model({ source: 'yaml' })] })
    renderModels('/models/m1')
    expect(await loaded()).toBeDisabled()
    expect(screen.getByText(/comes from the configuration file/i)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^delete$/i })).toBeNull()
    expect(screen.getByRole('button', { name: /duplicate/i })).toBeEnabled()
  })
})

describe('saving', () => {
  it('shows the save bar only while something differs, and discards', async () => {
    serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    expect(saveButton()).toBeNull()
    await userEvent.type(nameBox(), 'x')
    expect(screen.getByText('Unsaved changes (1)')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /discard/i }))
    expect(nameBox()).toHaveValue('gpt-4o')
    expect(saveButton()).toBeNull()
  })

  it('saves strategy and max retries of a load-balanced model', async () => {
    const server = serve({ models: [balanced()] })
    renderModels('/models/m1')
    await loaded()
    const retries = screen.getByRole('spinbutton', { name: /max retries/i })
    await userEvent.clear(retries)
    await userEvent.type(retries, '4')
    await userEvent.click(screen.getByRole('combobox', { name: /strategy/i }))
    await userEvent.click(screen.getByRole('option', { name: /weighted/i }))
    await userEvent.click(saveButton()!)
    expect(await screen.findByText('Model updated')).toBeInTheDocument()
    expect(server.writes[0].body).toEqual({ strategy: 'weighted', max_retries: 4 })
    await waitFor(() => expect(saveButton()).toBeNull())
  })

  it('sends the save while offline instead of waiting', async () => {
    const server = serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    onlineManager.setOnline(false)
    await userEvent.click(saveButton()!)
    await waitFor(() => expect(server.writes).toHaveLength(1))
  })

  it('requires a name and jumps to the field', async () => {
    const server = serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    await userEvent.clear(nameBox())
    await userEvent.click(saveButton()!)
    expect(await screen.findByText('Name is required')).toBeInTheDocument()
    await waitFor(() => expect(nameBox()).toHaveFocus())
    const nav = screen.getByRole('navigation', { name: /sections/i })
    expect(within(nav).getByRole('link', { name: /general/i })).toHaveTextContent('1')
    expect(server.writes).toHaveLength(0)
  })

  it('tests the connection with a typed key only', async () => {
    const server = serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    expect(screen.getByText(/stored api key is not used by this test/i)).toBeInTheDocument()
    await userEvent.type(screen.getByLabelText(/^api key/i), 'sk-typed')
    await userEvent.click(screen.getByRole('button', { name: /test connection/i }))
    expect(await screen.findByText(/Connected/)).toBeInTheDocument()
    expect(server.writes[0].body).toEqual({
      provider: 'openai',
      base_url: 'https://api.openai.com/v1',
      api_key: 'sk-typed',
      model_name: 'gpt-4o',
    })
  })
})

describe('sections', () => {
  it('links each section by hash without asking about unsaved changes', async () => {
    serve({ models: [balanced()] })
    const { router } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    const nav = screen.getByRole('navigation', { name: /sections/i })
    expect(within(nav).getAllByRole('link').map((l) => l.getAttribute('href'))).toEqual(
      ['general', 'upstream', 'deployments', 'limits', 'privacy', 'health'].map((id) => `/models/m1#${id}`),
    )
    await userEvent.click(within(nav).getByRole('link', { name: /privacy/i }))
    expect(router.state.location.hash).toBe('#privacy')
    expect(question()).toBeNull()
  })

  it('has no deployments section for a single endpoint', async () => {
    serve({ models: [model()] })
    renderModels('/models/m1')
    await loaded()
    expect(screen.queryByRole('link', { name: /deployments/i })).toBeNull()
  })
})

describe('deployment cards and the guard', () => {
  it('opens a card from the list and keeps the form draft when the card is saved', async () => {
    const server = serve({ models: [balanced()] })
    renderModels('/models')
    await userEvent.click(await screen.findByRole('button', { name: 'Expand row' }))
    await userEvent.click(screen.getByRole('link', { name: '+ Add Deployment' }))
    const card = await screen.findByRole('group', { name: 'New Deployment' })
    await userEvent.type(screen.getAllByRole('textbox', { name: /^name$/i })[0], 'x')
    await userEvent.type(within(card).getByRole('textbox', { name: /^name$/i }), 'second')
    await userEvent.type(within(card).getByRole('textbox', { name: /base url/i }), 'https://b.example/v1')
    await userEvent.click(within(card).getByRole('button', { name: 'Add Deployment' }))
    expect(await screen.findByText('Deployment added')).toBeInTheDocument()
    expect(screen.queryByRole('group', { name: 'New Deployment' })).toBeNull()
    await waitFor(() => expect(nameBox()).toHaveValue('gpt-4ox'))
    expect(server.writes.map((w) => `${w.method} ${w.url}`)).toEqual(['POST /api/v1/models/m1/deployments'])
  })

  it.each([
    ['the form', async () => userEvent.type(nameBox(), 'x')],
    [
      'a deployment card',
      async () => {
        await userEvent.click(screen.getByRole('button', { name: /add deployment/i }))
        const card = screen.getByRole('group', { name: 'New Deployment' })
        await userEvent.type(within(card).getByRole('textbox', { name: /^name$/i }), 'x')
      },
    ],
  ])('asks before leaving with an edit in %s', async (_, edit) => {
    serve({ models: [balanced()] })
    const { router } = renderModels('/models/m1')
    await loaded()
    await edit()
    await act(() => router.navigate('/models'))
    expect(question()).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/models/m1')
  })

  it('keeps asking after the model is saved while a card is still edited', async () => {
    serve({ models: [balanced()] })
    const { router } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    await userEvent.click(screen.getByRole('button', { name: /add deployment/i }))
    const card = screen.getByRole('group', { name: 'New Deployment' })
    await userEvent.type(within(card).getByRole('textbox', { name: /^name$/i }), 'second')
    await userEvent.click(saveButton()!)
    expect(await screen.findByText('Model updated')).toBeInTheDocument()
    await act(() => router.navigate('/models'))
    expect(question()).toBeInTheDocument()
  })

  it('leaves without asking after deleting an edited model', async () => {
    serve({ models: [model()] })
    const { router } = renderModels('/models/m1')
    await loaded()
    await userEvent.type(nameBox(), 'x')
    await userEvent.click(screen.getByRole('button', { name: /^delete$/i }))
    const confirm = screen.getByRole('dialog', { name: 'Delete Model' })
    await userEvent.click(within(confirm).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/models'))
    expect(question()).toBeNull()
  })
})

describe('creating and duplicating', () => {
  it('opens the new model without the unsaved question and offers a fallback for a single endpoint', async () => {
    const server = serve({ models: [model()], features: ['fallback_chains'] })
    const { router } = renderModels('/models/new')
    await userEvent.type(await loaded(), 'llama')
    await userEvent.type(baseUrlBox(), 'https://c.example/v1')
    const fallback = screen.getByRole('combobox', { name: /fallback model/i })
    await waitFor(() => expect(fallback).toBeEnabled())
    await userEvent.click(fallback)
    await userEvent.click(await screen.findByRole('option', { name: 'gpt-4o' }))
    await userEvent.click(screen.getByRole('button', { name: /add model/i }))
    expect(await screen.findByText('Model added')).toBeInTheDocument()
    expect(question()).toBeNull()
    expect(server.writes[0].body.fallback_model_name).toBe('gpt-4o')
    expect(await screen.findByRole('heading', { name: 'llama' })).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/models/m2')
  })

  it('asks before leaving a filled create form', async () => {
    serve({ models: [] })
    const { router } = renderModels('/models/new')
    await userEvent.type(await loaded(), 'llama')
    await act(() => router.navigate('/models'))
    expect(question()).toBeInTheDocument()
  })

  it('starts load balanced from the address', async () => {
    serve({ models: [] })
    renderModels('/models/new?mode=loadbalanced')
    await loaded()
    expect(screen.getByRole('tab', { name: /load balanced/i })).toHaveAttribute('aria-selected', 'true')
  })

  it('copies settings but no secrets, name or aliases', async () => {
    const server = serve({
      models: [
        model({
          provider: 'azure',
          base_url: 'https://user:pass@x.openai.azure.com',
          azure_deployment: 'dep',
          aliases: ['fast'],
          input_price_per_1m: 2,
        }),
      ],
    })
    renderModels('/models/new?from=m1')
    expect(await loaded()).toHaveValue('')
    expect(screen.getByText(/api keys are not copied/i)).toBeInTheDocument()
    expect(baseUrlBox()).toHaveValue('https://x.openai.azure.com')
    expect(screen.getByLabelText(/^api key/i)).toHaveValue('')
    expect(screen.getByRole('textbox', { name: /aliases/i })).toHaveValue('')
    expect(screen.getByRole('spinbutton', { name: /^input price/i })).toHaveValue(2)
    await flush()
    expect(server.writes).toHaveLength(0)
  })
})
