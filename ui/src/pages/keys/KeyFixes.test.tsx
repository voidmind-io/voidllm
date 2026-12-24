import { act, renderHook, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createElement, type ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  useCreateAPIKey,
  useDeleteAPIKey,
  useRotateAPIKey,
  useSetKeyModelAccess,
  useUpdateAPIKey,
} from '../../hooks/useAPIKeys'
import { SessionEndedError, storeSession } from '../../lib/session'
import { buildPatch, validateEdit, valuesFromKey } from './keyForm'
import { createForm, flush, keyPage, renderKeys } from './testHarness'
import {
  makeKey,
  MEMBER,
  ORG_ADMIN,
  PLAINTEXT,
  ROTATED,
  serve,
  TEAM_ADMIN,
  type FakeServer,
  type Reply,
} from './testServer'

const DAY = 86_400_000
const inDays = (days: number) => new Date(Date.now() + days * DAY).toISOString()

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  onlineManager.setOnline(true)
  localStorage.clear()
})

const nameBox = () => screen.getByRole('textbox', { name: /^name$/i })
const button = (name: RegExp | string) => screen.getByRole('button', { name })
const queryButton = (name: RegExp | string) => screen.queryByRole('button', { name })
const box = (name: RegExp) => screen.getByRole('checkbox', { name })
const dialog = (title: RegExp) => screen.getByRole('heading', { name: title }).closest<HTMLElement>('[role="dialog"]')!

async function shownOnce() {
  await screen.findByRole('heading', { name: /key created/i })
  return within(dialog(/key created/i))
}

/** A reply that is held until release is called. */
function held(server: FakeServer, matches: (method: string) => boolean, reply?: Reply) {
  let release = () => {}
  server.intercept = (r) =>
    matches(r.method) ? new Promise((resolve) => (release = () => resolve(reply))) : undefined
  return () => release()
}

async function openKey(setup: Parameters<typeof serve>[0] = {}) {
  const server = serve({ me: ORG_ADMIN, access: { 'key-1': ['gpt-test'] }, ...setup })
  const view = renderKeys('/keys/key-1')
  await keyPage()
  await screen.findByRole('checkbox', { name: /gpt-test/i })
  return { server, ...view }
}

async function createRestricted() {
  await createForm()
  await userEvent.type(nameBox(), 'Restricted')
  await userEvent.click(screen.getByRole('switch', { name: /restrict models/i }))
  await userEvent.click(await screen.findByRole('checkbox', { name: /gpt-test/i }))
  await userEvent.click(button('Create Key'))
}

function reloadPrevented(): boolean {
  const event = new Event('beforeunload', { cancelable: true })
  window.dispatchEvent(event)
  return event.defaultPrevented
}

describe('1: details and model access are saved on their own', () => {
  it('each save sends its own request only, and the other stays unsaved', async () => {
    const { server, router } = await openKey()
    await userEvent.type(nameBox(), '!')
    await userEvent.click(box(/gpt-test/i))
    await userEvent.click(button('Save Changes'))
    expect(await screen.findByText('API key updated')).toBeInTheDocument()
    expect(server.sent('PUT')).toHaveLength(0)
    expect(screen.getByText('Your selection is not saved yet.')).toBeInTheDocument()
    // The unsaved selection still holds the page.
    await router.navigate('/elsewhere')
    expect(await screen.findByRole('heading', { name: /discard changes/i })).toBeInTheDocument()
  })

  it('a refused limit does not take the access change with it', async () => {
    const { server } = await openKey()
    server.intercept = (r) => (r.method === 'PATCH' ? { status: 403, body: { error: { message: 'refused' } } } : undefined)
    await userEvent.type(screen.getByRole('spinbutton', { name: /requests per minute/i }), '0')
    await userEvent.click(box(/gpt-test/i))
    await userEvent.click(button('Save Changes'))
    expect(await screen.findByRole('alert')).toHaveTextContent('refused')
    expect(server.sent('PUT')).toHaveLength(0)
  })

  it.each([
    ['PATCH', 'Save Changes', 'Save model access'],
    ['PUT', 'Save model access', 'Save Changes'],
  ])('while the %s runs the other part is locked', async (method, running, locked) => {
    const { server } = await openKey()
    await userEvent.type(nameBox(), '!')
    await userEvent.click(box(/llama-test/i))
    const release = held(server, (m) => m === method)
    await userEvent.click(button(running))
    expect(button(locked)).toBeDisabled()
    expect(nameBox()).toBeDisabled()
    expect(box(/llama-test/i)).toBeDisabled()
    expect(reloadPrevented()).toBe(true)
    await act(async () => release())
    await waitFor(() => expect(button(locked)).toBeEnabled())
  })
})

describe('2: model access changed elsewhere', () => {
  it('sends nothing when the stored list is no longer the one the edit started from', async () => {
    const { server } = await openKey()
    await userEvent.click(box(/gpt-test/i))
    await userEvent.click(box(/llama-test/i))
    server.access['key-1'] = ['gpt-test', 'llama-test']
    await userEvent.click(button('Save model access'))
    expect(await screen.findByText(/changed elsewhere/i)).toBeInTheDocument()
    expect(server.sent('PUT')).toHaveLength(0)
    expect(box(/gpt-test/i)).toBeChecked()
    expect(box(/llama-test/i)).toBeChecked()
    expect(queryButton('Save model access')).not.toBeInTheDocument()
  })

  it('drops the selection when a refetch brings another list', async () => {
    const { server, queryClient } = await openKey()
    await userEvent.click(box(/llama-test/i))
    server.access['key-1'] = []
    await queryClient.refetchQueries({ queryKey: ['api-keys'] })
    expect(await screen.findByText(/changed elsewhere/i)).toBeInTheDocument()
    expect(box(/llama-test/i)).not.toBeChecked()
    expect(queryButton('Save model access')).not.toBeInTheDocument()
  })

  it('reads the list again after writing it', async () => {
    const { server } = await openKey()
    server.intercept = (r) => {
      if (r.method !== 'PUT') return undefined
      server.access['key-1'] = ['llama-test']
      return { body: { models: ['gpt-test', 'llama-test'] } }
    }
    await userEvent.click(box(/llama-test/i))
    await userEvent.click(button('Save model access'))
    expect(await screen.findByText('This key can use only these models: llama-test.')).toBeInTheDocument()
    expect(screen.getByText(/changed elsewhere/i)).toBeInTheDocument()
    expect(screen.queryByText('Model access saved')).not.toBeInTheDocument()
  })
})

describe('3: the text describes what is stored', () => {
  it('keeps the stored list in the text while the selection differs', async () => {
    await openKey()
    await userEvent.click(box(/gpt-test/i))
    expect(screen.getByText('This key can use only these models: gpt-test.')).toBeInTheDocument()
    expect(screen.getByText('Your selection is not saved yet.')).toBeInTheDocument()
  })
})

describe('4: a session that ends between two requests', () => {
  function hook<T>(use: () => T) {
    const client = new QueryClient()
    return renderHook(use, {
      wrapper: ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client }, children),
    })
  }

  it('sends no restriction under the next session', async () => {
    const server = serve({ me: ORG_ADMIN })
    storeSession('vl_sk_a')
    server.intercept = (r) =>
      r.method === 'POST'
        ? {
            body: {
              ...makeKey({ id: 'key-new' }),
              // Read after the request is over, before the next one starts.
              get key() {
                storeSession('vl_sk_b')
                return PLAINTEXT
              },
            },
          }
        : undefined
    const { result } = hook(() => useCreateAPIKey('org-1', () => {}))
    await act(() => result.current.mutateAsync({ params: { name: 'n', key_type: 'user_key' }, models: ['gpt-test'] }))
    expect(server.sent('PUT')).toHaveLength(0)
  })

  it('writes no allowlist under the next session', async () => {
    const server = serve({ me: ORG_ADMIN })
    storeSession('vl_sk_a')
    server.intercept = (r) =>
      r.method === 'GET'
        ? {
            body: {
              get models() {
                storeSession('vl_sk_b')
                return []
              },
            },
          }
        : undefined
    const { result } = hook(() => useSetKeyModelAccess('org-1'))
    await act(async () => {
      await expect(result.current.mutateAsync({ keyId: 'key-1', from: [], models: ['gpt-test'] })).rejects.toThrow(
        SessionEndedError,
      )
    })
    expect(server.sent('PUT')).toHaveLength(0)
  })
})

describe('5: the key is on screen before the restriction settles', () => {
  it('shows the key at once and lets Done wait', async () => {
    const server = serve({ me: ORG_ADMIN })
    const release = held(server, (m) => m === 'PUT')
    renderKeys('/keys/new')
    await createRestricted()
    const shown = await shownOnce()
    expect(shown.getByText(PLAINTEXT)).toBeInTheDocument()
    expect(shown.getByText(/restricting the key/i)).toBeInTheDocument()
    expect(shown.getByRole('button', { name: 'Done' })).toBeDisabled()
    await act(async () => release())
    expect(await shown.findByText('The key is restricted to the selected models.')).toBeInTheDocument()
    expect(shown.getByRole('button', { name: 'Done' })).toBeEnabled()
  })

  it('keeps the key and still warns on reload after the restriction was answered with 401', async () => {
    const server = serve({ me: ORG_ADMIN })
    server.intercept = (r) => (r.method === 'PUT' ? { status: 401, body: {} } : undefined)
    renderKeys('/keys/new')
    await createRestricted()
    const shown = await shownOnce()
    expect(await shown.findByRole('alert')).toHaveTextContent(/NOT restricted/)
    expect(shown.getByText(PLAINTEXT)).toBeInTheDocument()
    expect(localStorage.getItem('voidllm_session')).toBeNull()
    expect(reloadPrevented()).toBe(true)
  })

  it.each([
    ['create', '/keys/new', 'may have been created'],
    ['rotate', '/keys', 'may have been rotated'],
  ])('says after a lost answer to %s that it may have happened', async (action, path, text) => {
    const server = serve()
    server.intercept = (r) => {
      if (r.method === 'POST') throw new TypeError('Failed to fetch')
      return undefined
    }
    renderKeys(path)
    if (action === 'create') {
      await createForm()
      await userEvent.type(nameBox(), 'x')
      await userEvent.click(button('Create Key'))
    } else {
      await userEvent.click(await screen.findByRole('button', { name: 'Rotate key' }))
      await userEvent.click(within(dialog(/rotate api key/i)).getByRole('button', { name: 'Rotate' }))
    }
    expect(await screen.findByRole('alert')).toHaveTextContent(text)
  })
})

describe('6: the expiry is computed once', () => {
  it('checks and sends the timestamp it is given', () => {
    const key = makeKey({ expires_at: inDays(10) })
    const values = { ...valuesFromKey(key), expiresIn: '7d' }
    const later = inDays(11)
    expect(validateEdit(values, key, false, later).expiresIn).toMatch(/extend/i)
    expect(buildPatch(values, key, { orgAdmin: false, costOpen: true, expiresAt: later })).toEqual({ expires_at: later })
  })
})

describe('7: rotating', () => {
  it('promises no more than the old key has, and shows when the new one ends', async () => {
    const server = serve()
    const ends = inDays(2)
    server.intercept = (r) =>
      r.method === 'POST' ? { body: { new_key: { id: 'n', key: ROTATED, expires_at: ends } } } : undefined
    renderKeys()
    await userEvent.click(await screen.findByRole('button', { name: 'Rotate key' }))
    const confirm = within(dialog(/rotate api key/i))
    expect(confirm.getByText(/up to 24 hours, or until its own expiry if that is sooner/i)).toBeInTheDocument()
    await userEvent.click(confirm.getByRole('button', { name: 'Rotate' }))
    await screen.findByRole('heading', { name: /key created/i })
    expect(within(dialog(/key created/i)).getByText(`Expires ${new Date(ends).toLocaleString()}`)).toBeInTheDocument()
  })

  it('is not offered for an expired key', async () => {
    serve({ keys: [makeKey({ expires_at: inDays(-1) })] })
    renderKeys()
    await screen.findByRole('link', { name: 'Prod Key' })
    expect(await screen.findByText(/expired, cannot be rotated/i)).toBeInTheDocument()
    expect(queryButton('Rotate key')).not.toBeInTheDocument()
    expect(button('Revoke key')).toBeInTheDocument()
  })
})

describe('9: permissions', () => {
  it.each([
    ['member', MEMBER, ['User Key']],
    ['team admin', TEAM_ADMIN, ['User Key']],
    ['org admin', ORG_ADMIN, ['User Key', 'Team Key', 'Service Account']],
  ])('offers a %s the key types the API accepts', async (_role, me, types) => {
    serve({ me })
    renderKeys('/keys/new')
    await createForm()
    expect(screen.getAllByRole('tab').map((t) => t.textContent)).toEqual(types)
  })

  const demote = (server: FakeServer, method: string) => {
    server.intercept = (r) => {
      if (r.method !== method || server.me === MEMBER) return undefined
      server.me = MEMBER
      return { status: 403, body: { error: { message: 'only administrators can set key limits' } } }
    }
  }

  it('keeps the draft after a refused save and names what can no longer be saved', async () => {
    const { server } = await openKey({ keys: [makeKey({ user_id: 'user-admin' })] })
    server.keys = [makeKey({ user_id: 'user-1' })]
    demote(server, 'PATCH')
    await userEvent.type(nameBox(), '!')
    await userEvent.type(screen.getByRole('spinbutton', { name: /requests per day/i }), '5')
    await userEvent.click(box(/llama-test/i))
    await userEvent.click(button('Save Changes'))
    expect(await screen.findByRole('alert')).toHaveTextContent('only administrators can set key limits')
    expect(
      await screen.findByText(/no longer allows changing: Requests per Day, Model access/i),
    ).toBeInTheDocument()
    expect(nameBox()).toHaveValue('Prod Key!')

    await userEvent.click(button('Save Changes'))
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(2))
    expect(server.sent('PATCH')[1].body).toEqual({ name: 'Prod Key!' })
    expect(await screen.findByText('API key updated')).toBeInTheDocument()
    // Still named and still unsaved, until discarded.
    expect(screen.getByText(/no longer allows changing: Requests per Day, Model access/i)).toBeInTheDocument()
    expect(button('Save Changes')).toBeDisabled()
    await userEvent.click(button('Discard'))
    expect(screen.queryByText(/no longer allows/i)).not.toBeInTheDocument()
  })

  it('creates nothing with less restriction than asked for after the role dropped', async () => {
    const server = serve({ me: ORG_ADMIN })
    demote(server, 'POST')
    renderKeys('/keys/new')
    await createForm()
    await userEvent.type(nameBox(), 'Limited')
    await userEvent.type(screen.getByRole('spinbutton', { name: /requests per day/i }), '5')
    await userEvent.click(button('Create Key'))
    expect(await screen.findByText(/no longer allows: Limits/i)).toBeInTheDocument()
    expect(button('Create Key')).toBeDisabled()
    expect(server.sent('POST')).toHaveLength(1)
    await userEvent.click(button('Remove these settings'))
    await userEvent.click(button('Create Key'))
    await waitFor(() => expect(server.sent('POST')).toHaveLength(2))
    expect(server.sent('POST')[1].body).not.toHaveProperty('requests_per_day')
  })
})

describe('10: limits', () => {
  it('rejects more tokens per minute than the API accepts', async () => {
    const { server } = await openKey()
    const input = screen.getByRole('spinbutton', { name: /tokens \/ minute/i })
    await userEvent.clear(input)
    await userEvent.type(input, '1000000000001')
    expect(screen.getByRole('alert')).toHaveTextContent(/at most/i)
    expect(button('Save Changes')).toBeDisabled()
    await userEvent.clear(input)
    await userEvent.type(input, '1000000000000')
    await userEvent.click(button('Save Changes'))
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(1))
  })

  const unlicensed = (server: FakeServer) => {
    server.intercept = (r) => (r.path === '/license' ? { body: { valid: true, features: [] } } : undefined)
  }

  it('can remove a stored cost limit without a license', async () => {
    const server = serve({ me: ORG_ADMIN, keys: [makeKey({ daily_cost_limit: '5.00' })] })
    unlicensed(server)
    renderKeys('/keys/key-1')
    await keyPage()
    await userEvent.click(await screen.findByRole('button', { name: 'Remove daily cost limit' }))
    expect(queryButton('Remove monthly cost limit')).not.toBeInTheDocument()
    await userEvent.click(button('Save Changes'))
    await waitFor(() => expect(server.sent('PATCH')).toHaveLength(1))
    expect(server.sent('PATCH')[0].body).toEqual({ daily_cost_limit: '0' })
  })

  it('does not count a cost edit that the lapsed license keeps from being sent', async () => {
    const server = serve({ me: ORG_ADMIN })
    const { queryClient } = renderKeys('/keys/key-1')
    await keyPage()
    const daily = screen.getByRole('textbox', { name: /daily cost limit/i })
    await waitFor(() => expect(daily).toBeEnabled())
    await userEvent.type(daily, '9')
    expect(screen.getByText('Unsaved changes (1)')).toBeInTheDocument()
    unlicensed(server)
    await queryClient.refetchQueries({ queryKey: ['license'] })
    await flush()
    expect(queryButton('Save Changes')).not.toBeInTheDocument()
  })
})

describe('11: key requests', () => {
  it('encodes the id in every request and deletes while offline is reported', async () => {
    const server = serve()
    const client = new QueryClient()
    const { result } = renderHook(
      () => ({
        update: useUpdateAPIKey('org-1'),
        remove: useDeleteAPIKey('org-1'),
        rotate: useRotateAPIKey('org-1', () => {}),
      }),
      {
        wrapper: ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client }, children),
      },
    )
    onlineManager.setOnline(false)
    await act(async () => {
      await result.current.update.mutateAsync({ keyId: 'a/b', params: {} }).catch(() => {})
      await result.current.rotate.mutateAsync('a/b').catch(() => {})
      await result.current.remove.mutateAsync('a/b').catch(() => {})
    })
    expect(server.requests.map((r) => `${r.method} ${r.path}`)).toEqual([
      'PATCH /orgs/org-1/keys/a%2Fb',
      'POST /orgs/org-1/keys/a%2Fb/rotate',
      'DELETE /orgs/org-1/keys/a%2Fb',
    ])
  })
})

describe('12: a limit that would be left out of a new key', () => {
  it('blocks creating with a cost limit typed before the license lapsed', async () => {
    const server = serve({ me: ORG_ADMIN })
    const { queryClient } = renderKeys('/keys/new')
    await createForm()
    await userEvent.type(nameBox(), 'x')
    const daily = screen.getByRole('textbox', { name: /daily cost limit/i })
    await waitFor(() => expect(daily).toBeEnabled())
    await userEvent.type(daily, '9')
    server.intercept = (r) => (r.path === '/license' ? { body: { valid: true, features: [] } } : undefined)
    await queryClient.refetchQueries({ queryKey: ['license'] })
    expect(await screen.findByText(/remove this value to create the key/i)).toBeInTheDocument()
    expect(button('Create Key')).toBeDisabled()
    await userEvent.click(button('Remove daily cost limit'))
    await userEvent.click(button('Create Key'))
    await shownOnce()
    expect(server.sent('POST')[0].body).not.toHaveProperty('daily_cost_limit')
  })
})

describe('13: what is unsaved when a save ends', () => {
  async function leaveWhileSavingDetails() {
    const opened = await openKey()
    await userEvent.click(box(/llama-test/i))
    await userEvent.type(nameBox(), ' 2')
    const release = held(opened.server, (m) => m === 'PATCH')
    await userEvent.click(button('Save Changes'))
    await act(async () => void opened.router.navigate('/keys'))
    return { ...opened, release }
  }

  it('does not promise to leave while the other part is unsaved', async () => {
    const { release } = await leaveWhileSavingDetails()
    expect(dialog(/saving changes/i)).toHaveTextContent(/you will be asked again/i)
    expect(dialog(/saving changes/i)).not.toHaveTextContent(/taken on/i)
    await act(async () => release())
    expect(await screen.findByRole('heading', { name: /discard changes/i })).toBeInTheDocument()
  })

  it('leaves when the other part stopped being unsaved during the save', async () => {
    const { server, queryClient, router, release } = await leaveWhileSavingDetails()
    server.access['key-1'] = []
    await act(() => queryClient.refetchQueries({ queryKey: ['api-keys', 'org-1', 'model-access'] }))
    expect(await screen.findByText(/changed elsewhere/i)).toBeInTheDocument()
    await act(async () => release())
    await waitFor(() => expect(router.state.location.pathname).toBe('/keys'))
  })
})

describe('14: going offline during a save', () => {
  it('does not keep the page locked while the read after the write waits', async () => {
    const { server } = await openKey()
    await userEvent.type(nameBox(), ' 2')
    const release = held(server, (m) => m === 'PATCH')
    await userEvent.click(button('Save Changes'))
    const hold = server.intercept
    server.intercept = (r) => {
      if (r.method === 'GET') throw new TypeError('Failed to fetch')
      return hold(r)
    }
    onlineManager.setOnline(false)
    await act(async () => release())
    expect(await screen.findByText('API key updated')).toBeInTheDocument()
    expect(nameBox()).toBeEnabled()
  })
})

describe('15: a restriction without an answer', () => {
  it('does not claim that the key is unrestricted', async () => {
    const server = serve({ me: ORG_ADMIN })
    server.intercept = (r) => {
      if (r.method === 'PUT') throw new TypeError('Failed to fetch')
      return undefined
    }
    renderKeys('/keys/new')
    await createRestricted()
    const shown = await shownOnce()
    const alert = await shown.findByRole('alert')
    expect(alert).toHaveTextContent('may not be restricted to the selected models, check the key page')
    expect(alert).not.toHaveTextContent('NOT')
  })
})

describe('16: a refused model access write', () => {
  it('reads the key again, which then shows as gone', async () => {
    const { server } = await openKey()
    server.intercept = (r) => {
      if (r.method !== 'PUT') return undefined
      server.keys = []
      return { status: 404, body: { error: { message: 'api key not found' } } }
    }
    await userEvent.click(box(/llama-test/i))
    await userEvent.click(button('Save model access'))
    expect(await screen.findByText(/this key was revoked or is no longer visible/i)).toBeInTheDocument()
  })
})

describe('17: a key that expires while rotating is being confirmed', () => {
  it('sends nothing and says why', async () => {
    const server = serve({ keys: [makeKey({ expires_at: inDays(1) })] })
    renderKeys()
    await userEvent.click(await screen.findByRole('button', { name: 'Rotate key' }))
    vi.spyOn(Date, 'now').mockReturnValue(Date.parse(inDays(2)))
    await userEvent.click(within(dialog(/rotate api key/i)).getByRole('button', { name: 'Rotate' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/expired, cannot be rotated/i)
    expect(server.sent('POST')).toHaveLength(0)
  })
})

describe('18: an expiry choice that time takes away', () => {
  it('is reset to keeping the current expiry', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] })
    serve({ keys: [makeKey({ expires_at: inDays(100) })] })
    renderKeys('/keys/key-1')
    await keyPage()
    await userEvent.click(screen.getByRole('combobox', { name: /expires at/i }))
    await userEvent.click(screen.getByRole('option', { name: /90 days/i }))
    // Eleven days on, 90 days from now would extend the key.
    vi.setSystemTime(Date.now() + 11 * DAY)
    act(() => void vi.advanceTimersByTime(60_000))
    expect(screen.getByRole('combobox', { name: /expires at/i })).toHaveTextContent('Keep current')
    expect(screen.getByText(/so your choice was reset/i)).toBeInTheDocument()
    expect(queryButton('Save Changes')).not.toBeInTheDocument()
  })
})
