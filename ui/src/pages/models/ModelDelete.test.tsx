import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ModelResponse } from '../../hooks/useModels'
import { IN_CONFIG_FILE_REASON } from './deleteRule'
import { loaded, model, serve } from './testServer'
import { flush, renderModels } from './testHarness'

beforeEach(() => vi.restoreAllMocks())

const locked: [string, Partial<ModelResponse>][] = [
  ['is in the config file', { source: 'yaml', in_config_file: true }],
  ['comes from a server that does not say', { source: 'yaml' }],
]
const deletable: [string, Partial<ModelResponse>][] = [
  ['was created through the API', { source: 'api', in_config_file: false }],
  ['has left the config file', { source: 'yaml', in_config_file: false }],
]

const places = [
  { place: 'list', path: '/models', buttonName: 'Delete model' },
  { place: 'page', path: '/models/m1', buttonName: 'Delete' },
]

async function show(path: string, buttonName: string, over: Partial<ModelResponse>) {
  const server = serve({ models: [model(over)] })
  const { queryClient } = renderModels(path)
  if (path === '/models') await screen.findByText('gpt-4o')
  else await loaded()
  return { server, queryClient, button: screen.getByRole('button', { name: buttonName }) }
}

describe.each(places)('deleting a model from the $place', ({ path, buttonName }) => {
  it.each(locked)('is locked with the reason when the model %s', async (_, over) => {
    const { server, button } = await show(path, buttonName, over)
    expect(button).toHaveAttribute('aria-disabled', 'true')
    expect(button).toHaveAccessibleDescription(IN_CONFIG_FILE_REASON)

    await userEvent.click(button)
    await flush()
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(server.writes).toHaveLength(0)
  })

  it('shows the reason to a keyboard user', async () => {
    const { button } = await show(path, buttonName, { source: 'yaml', in_config_file: true })
    const tip = screen.getByRole('tooltip', { hidden: true })
    expect(tip).toHaveClass('invisible')
    for (let i = 0; i < 40 && document.activeElement !== button; i++) await userEvent.tab()
    expect(button).toHaveFocus()
    expect(tip).toHaveClass('visible')
    await userEvent.keyboard('{Enter}')
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it.each(deletable)('works after the confirmation when the model %s', async (_, over) => {
    const { server, button } = await show(path, buttonName, over)
    expect(button).not.toHaveAttribute('aria-disabled')
    expect(screen.queryByText(IN_CONFIG_FILE_REASON)).toBeNull()

    await userEvent.click(button)
    const dialog = screen.getByRole('dialog', { name: 'Delete Model' })
    expect(dialog).toHaveTextContent('This action cannot be undone.')
    expect(dialog).not.toHaveTextContent(/config file/i)
    expect(server.writes).toHaveLength(0)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(server.writes.map((w) => `${w.method} ${w.url}`)).toEqual(['DELETE /api/v1/models/m1']))
  })

  it('sends nothing when the model is locked by the time of the confirmation', async () => {
    const { server, queryClient, button } = await show(path, buttonName, { source: 'yaml', in_config_file: false })
    await userEvent.click(button)
    const dialog = screen.getByRole('dialog', { name: 'Delete Model' })
    server.models = [model({ source: 'yaml', in_config_file: true })]
    await act(() => queryClient.refetchQueries())
    await screen.findByText(IN_CONFIG_FILE_REASON)

    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    await flush()
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(server.writes).toHaveLength(0)
  })
})

describe('other actions for a model that has left the config file', () => {
  const gone = { source: 'yaml', in_config_file: false, strategy: 'round-robin', deployments: [] }

  it('stay locked in the list', async () => {
    await show('/models', 'Delete model', gone)
    expect(screen.queryByRole('link', { name: 'Edit model' })).toBeNull()
    expect(screen.queryByRole('link', { name: 'Add deployment' })).toBeNull()
  })

  it('stay locked on the page', async () => {
    serve({ models: [model({ source: 'yaml', in_config_file: false })] })
    renderModels('/models/m1')
    expect(await loaded()).toBeDisabled()
    expect(screen.getByText(/comes from the configuration file/i)).toBeInTheDocument()
  })
})
