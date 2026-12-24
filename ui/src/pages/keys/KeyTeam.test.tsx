/** The team of a user key: chosen while creating, shown afterwards. */
import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { MeTeam } from '../../hooks/useMe'
import { createForm, flush, keyPage, renderKeys } from './testHarness'
import { makeKey, MEMBER, ORG_ADMIN, PLAINTEXT, serve, SYSTEM_ADMIN, type FakeServer } from './testServer'

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

const HINT =
  'The model rules and limits of this team apply to the key. The key stops working when you leave the team or the team is deleted.'
const CHANGED = 'Your teams have changed. Check the team and click Create Key again.'
const BLOCKS = "The team's model rules can block models selected here."
const createButton = () => screen.getByRole('button', { name: /create key$/i })
const ONE: MeTeam = { team_id: 'team-1', name: 'One', role: 'member' }
const TWO: MeTeam = { team_id: 'team-2', name: 'Two', role: 'team_admin' }
const THREE: MeTeam = { team_id: 'team-3', name: 'Three', role: 'member' }
const VISIBLE = [
  { id: 'team-1', name: 'One' },
  { id: 'team-2', name: 'Two' },
  { id: 'team-3', name: 'Three' },
]

const inTeams = (...teams: MeTeam[]) => ({ ...MEMBER, teams })
const picker = () => screen.queryByRole('combobox', { name: /^team$/i })
const submit = () => userEvent.click(createButton())
const noTeamShown = () => {
  expect(picker()).not.toBeInTheDocument()
  expect(screen.queryByText('Team')).not.toBeInTheDocument()
  expect(screen.queryByText(HINT)).not.toBeInTheDocument()
}
/** A reply that waits until the test sends it. */
function held() {
  let send: () => void = () => undefined
  const sent = new Promise<undefined>((resolve) => {
    send = () => resolve(undefined)
  })
  return { sent, send }
}

async function choose(select: RegExp, option: string) {
  await userEvent.click(screen.getByRole('combobox', { name: select }))
  await userEvent.click(screen.getByRole('option', { name: option }))
}

async function optionsOfPicker(): Promise<string[]> {
  await userEvent.click(screen.getByRole('combobox', { name: /^team$/i }))
  const names = screen.getAllByRole('option').map((o) => o.textContent ?? '')
  await userEvent.keyboard('{Escape}')
  return names
}

/** Opens the form and fills in everything but the team. */
async function openForm() {
  renderKeys('/keys/new')
  await createForm()
  await userEvent.type(screen.getByRole('textbox', { name: /^name$/i }), 'Mine')
  await choose(/expires in/i, 'Never')
}

async function sentBody(server: FakeServer, index = 0): Promise<unknown> {
  await waitFor(() => expect(server.sent('POST')).toHaveLength(index + 1))
  return server.sent('POST')[index].body
}

const BASE = { name: 'Mine', key_type: 'user_key', user_id: 'user-1' }

describe('the team of a new user key', () => {
  it('has to be chosen among the own teams and is sent', async () => {
    const server = serve({ me: inTeams(ONE, TWO), teams: VISIBLE })
    await openForm()
    expect(screen.getByText(HINT)).toBeInTheDocument()
    expect(await optionsOfPicker()).toEqual(['One', 'Two'])
    await submit()
    expect(screen.getByText('Select a team for this key')).toBeInTheDocument()
    expect(server.sent('POST')).toHaveLength(0)
    await choose(/^team$/i, 'Two')
    await submit()
    expect(await sentBody(server)).toEqual({ ...BASE, team_id: 'team-2' })
  })

  it('is shown as fixed and sent when there is only one', async () => {
    const server = serve({ me: inTeams(TWO) })
    await openForm()
    expect(screen.getByText('Team')).toBeInTheDocument()
    expect(screen.getByText('Two')).toBeInTheDocument()
    expect(screen.getByText(HINT)).toBeInTheDocument()
    expect(picker()).not.toBeInTheDocument()
    await submit()
    expect(await sentBody(server)).toEqual({ ...BASE, team_id: 'team-2' })
  })

  it('is neither shown nor sent without a team', async () => {
    const server = serve()
    await openForm()
    expect(screen.queryByText('Team')).not.toBeInTheDocument()
    expect(screen.queryByText(HINT)).not.toBeInTheDocument()
    await submit()
    expect(await sentBody(server)).toEqual(BASE)
  })

  it('is not one an org admin can see but does not belong to', async () => {
    const server = serve({ me: ORG_ADMIN, teams: VISIBLE })
    await openForm()
    expect(picker()).not.toBeInTheDocument()
    expect(screen.queryByText(HINT)).not.toBeInTheDocument()
    await submit()
    expect(await sentBody(server)).toEqual({ ...BASE, user_id: 'user-admin' })
  })

  it('offers an org admin only own teams, while a team key offers every team', async () => {
    serve({ me: { ...ORG_ADMIN, teams: [ONE, TWO] }, teams: VISIBLE })
    await openForm()
    expect(await optionsOfPicker()).toEqual(['One', 'Two'])
    await userEvent.click(screen.getByRole('tab', { name: 'Team Key' }))
    expect(await optionsOfPicker()).toEqual(['One', 'Two', 'Three'])
  })

  it('does not claim that a key without a team inherits from one', async () => {
    serve({ me: ORG_ADMIN })
    await openForm()
    expect(
      screen.getByText('The key follows the model access of the organization and, if it has one, of its team.'),
    ).toBeInTheDocument()
  })
})

describe('a membership that ends before saving', () => {
  /** Refuses the first creation, after the caller's teams have become these. */
  function endMembership(server: FakeServer, ...teams: MeTeam[]) {
    refuseOnce(server, 403, REFUSAL, inTeams(...teams))
  }

  const REFUSAL = 'you are not a member of the specified team'

  /** The membership ends between the check of the account and the creation. */
  function refuseOnce(server: FakeServer, status: number, message: string, after: FakeServer['me']) {
    server.intercept = (r) => {
      if (r.method !== 'POST' || server.sent('POST').length > 1) return undefined
      server.me = after
      return { status, body: { error: { message } } }
    }
  }

  it('is said at the team field, keeps the input and takes no other team unasked', async () => {
    const server = serve({ me: inTeams(ONE, TWO) })
    endMembership(server, ONE, THREE)
    await openForm()
    await choose(/^team$/i, 'Two')
    await submit()
    expect(await screen.findByText('You are no longer a member of Two. Choose another team.')).toBeInTheDocument()
    expect(screen.getByText(REFUSAL)).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: /^name$/i })).toHaveValue('Mine')
    expect(picker()).toHaveTextContent('Select a team...')
    await submit()
    expect(server.sent('POST')).toHaveLength(1)
    await choose(/^team$/i, 'Three')
    await submit()
    expect(await sentBody(server, 1)).toEqual({ ...BASE, team_id: 'team-3' })
  })

  it('does not replace the only team by the one that is left', async () => {
    const server = serve({ me: inTeams(ONE) })
    endMembership(server, TWO)
    await openForm()
    await submit()
    expect(await screen.findByText('You are no longer a member of One. Choose another team.')).toBeInTheDocument()
    await submit()
    expect(server.sent('POST')).toHaveLength(1)
    await choose(/^team$/i, 'Two')
    await submit()
    expect(await sentBody(server, 1)).toEqual({ ...BASE, team_id: 'team-2' })
  })

  it('does not drop the last team unasked', async () => {
    const server = serve({ me: inTeams(ONE) })
    endMembership(server)
    await openForm()
    await submit()
    expect(await screen.findByText('You are no longer a member of One.')).toBeInTheDocument()
    await submit()
    expect(server.sent('POST')).toHaveLength(1)
    expect(screen.getByText('Without a team, its model rules and limits do not apply to the key.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Continue without a team' }))
    await flush()
    expect(server.sent('POST')).toHaveLength(1)
    noTeamShown()
    expect(screen.queryByRole('button', { name: 'Continue without a team' })).not.toBeInTheDocument()
    await submit()
    expect(await sentBody(server, 1)).toEqual(BASE)
  })

  it.each([
    ['not being a member, as an org admin', 400, 'user is not a member of the specified team'],
    ['a deleted team', 400, 'team not found'],
  ])('is handled the same after a refusal for %s', async (_, status, message) => {
    const admin = { ...ORG_ADMIN, teams: [ONE] }
    const server = serve({ me: admin })
    refuseOnce(server, status, message, ORG_ADMIN)
    await openForm()
    await submit()
    expect(await screen.findByText('You are no longer a member of One.')).toBeInTheDocument()
    expect(screen.getByText(message)).toBeInTheDocument()
    await submit()
    expect(server.sent('POST')).toHaveLength(1)
  })

  it('keeps Create blocked until the account has been read again', async () => {
    const server = serve({ me: inTeams(ONE) })
    const reply = held()
    server.intercept = (r) => {
      if (r.path === '/me' && server.sent('POST').length === 1) return reply.sent
      if (r.method !== 'POST') return undefined
      server.me = inTeams()
      return { status: 403, body: { error: { message: REFUSAL } } }
    }
    await openForm()
    await submit()
    expect(await screen.findByText(REFUSAL)).toBeInTheDocument()
    expect(createButton()).toBeDisabled()
    await submit()
    expect(server.sent('POST')).toHaveLength(1)
    reply.send()
    expect(await screen.findByText('You are no longer a member of One.')).toBeInTheDocument()
    expect(createButton()).toBeEnabled()
  })

  it('never takes a team again after continuing without one', async () => {
    const server = serve({ me: inTeams(ONE) })
    endMembership(server)
    await openForm()
    await submit()
    await userEvent.click(await screen.findByRole('button', { name: 'Continue without a team' }))
    server.me = inTeams(TWO)
    await submit()
    expect(await screen.findByText(/will be created without a team unless you choose one/)).toBeInTheDocument()
    expect(picker()).toHaveTextContent('No team')
    expect(screen.queryByText(HINT)).not.toBeInTheDocument()
    await submit()
    expect(await sentBody(server, 1)).toEqual(BASE)
  })
})

describe('the check before a user key is created', () => {
  it.each([
    ['joined the first team', [], [ONE], { team_id: 'team-1' }],
    ['joined a second team', [ONE], [ONE, TWO], { team_id: 'team-1' }],
    ['left one of two teams', [ONE, TWO], [TWO], { team_id: 'team-2' }],
  ])('waits for another click after the caller %s', async (_, before, after, team) => {
    const server = serve({ me: inTeams(...before) })
    await openForm()
    if (before.length > 1) await choose(/^team$/i, 'Two')
    server.me = inTeams(...after)
    await submit()
    expect(await screen.findByText(CHANGED)).toBeInTheDocument()
    expect(screen.getByText(HINT)).toBeInTheDocument()
    expect(server.sent('POST')).toHaveLength(0)
    await submit()
    expect(await sentBody(server)).toEqual({ ...BASE, ...team })
  })

  it('has a team chosen when there are suddenly several', async () => {
    const server = serve()
    await openForm()
    server.me = inTeams(ONE, TWO)
    await submit()
    expect(await screen.findByText(CHANGED)).toBeInTheDocument()
    expect(screen.getByText('Select a team for this key')).toBeInTheDocument()
    await submit()
    expect(server.sent('POST')).toHaveLength(0)
    await choose(/^team$/i, 'One')
    await submit()
    expect(await sentBody(server)).toEqual({ ...BASE, team_id: 'team-1' })
  })

  it('locks the form and sends one request for two clicks', async () => {
    const server = serve({ me: inTeams(ONE) })
    await openForm()
    const reply = held()
    server.intercept = (r) => (r.path === '/me' ? reply.sent : undefined)
    const before = server.sent('GET', '/me').length
    await userEvent.dblClick(createButton())
    expect(createButton()).toBeDisabled()
    expect(screen.getByRole('textbox', { name: /^name$/i })).toBeDisabled()
    expect(server.sent('POST')).toHaveLength(0)
    reply.send()
    expect(await sentBody(server)).toEqual({ ...BASE, team_id: 'team-1' })
    await flush()
    expect(server.sent('POST')).toHaveLength(1)
    expect(server.sent('GET', '/me')).toHaveLength(before + 1)
  })

  it('creates nothing when the role has changed, and says so', async () => {
    const server = serve({ me: ORG_ADMIN })
    await openForm()
    server.me = { ...MEMBER, id: 'user-admin' }
    await submit()
    expect(await screen.findByText(/your role has changed/)).toBeInTheDocument()
    expect(server.sent('POST')).toHaveLength(0)
  })

  it('creates nothing when the account cannot be read, and keeps the input', async () => {
    const server = serve({ me: inTeams(ONE) })
    await openForm()
    server.intercept = (r) =>
      r.path === '/me' ? { status: 500, body: { error: { message: 'database is down' } } } : undefined
    await submit()
    expect(
      await screen.findByText('The key was not created: your account could not be checked. database is down'),
    ).toBeInTheDocument()
    expect(server.sent('POST')).toHaveLength(0)
    expect(screen.getByRole('textbox', { name: /^name$/i })).toHaveValue('Mine')
    server.intercept = () => undefined
    await submit()
    expect(await sentBody(server)).toEqual({ ...BASE, team_id: 'team-1' })
  })

  it('shows a cached account at once, and reads it again for the new team name', async () => {
    const server = serve({ me: inTeams(ONE) })
    const reply = held()
    server.intercept = (r) => (r.path === '/me' ? reply.sent : undefined)
    renderKeys('/keys/new', [], inTeams({ ...ONE, name: 'Old name' }))
    await createForm()
    expect(screen.getByText('Old name')).toBeInTheDocument()
    reply.send()
    expect(await screen.findByText('One')).toBeInTheDocument()
  })

  it('leaves the team list to org admins', async () => {
    const server = serve({ me: inTeams(ONE, TWO) })
    await openForm()
    await flush()
    expect(server.sent('GET', '/orgs/org-1/teams')).toHaveLength(0)
  })

  it('shows a system admin without teams none and sends none', async () => {
    const server = serve({ me: SYSTEM_ADMIN, teams: VISIBLE })
    await openForm()
    noTeamShown()
    await submit()
    expect(await sentBody(server)).toEqual({ ...BASE, user_id: 'user-root' })
  })
})

describe('restricting the models of a key with a team', () => {
  it('says that the team can block them, once a team is chosen', async () => {
    serve({ me: { ...ORG_ADMIN, teams: [ONE, TWO] }, teams: VISIBLE })
    await openForm()
    await userEvent.click(screen.getByRole('switch', { name: /restrict models/i }))
    expect(screen.queryByText(BLOCKS)).not.toBeInTheDocument()
    await choose(/^team$/i, 'One')
    expect(screen.getByText(BLOCKS)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: 'Team Key' }))
    expect(screen.queryByText(BLOCKS)).not.toBeInTheDocument()
    await choose(/^team$/i, 'Three')
    expect(screen.getByText(BLOCKS)).toBeInTheDocument()
  })
})

describe('the team of an existing key', () => {
  const keys = [
    makeKey({ id: 'bound', name: 'Bound key', team_id: 'team-1' }),
    makeKey({ id: 'free', name: 'Free key' }),
  ]

  it('is named in the list', async () => {
    serve({ keys, teams: VISIBLE })
    renderKeys()
    const bound = (await screen.findByRole('link', { name: 'Bound key' })).closest('tr')!
    expect(await within(bound).findByText('One')).toBeInTheDocument()
    const free = screen.getByRole('link', { name: 'Free key' }).closest('tr')!
    expect(within(free).getByText('-')).toBeInTheDocument()
  })

  it('is named on the page of a user key and cannot be changed', async () => {
    serve({ keys, teams: VISIBLE })
    renderKeys('/keys/bound')
    await keyPage('Bound key')
    expect(await screen.findByText('One')).toBeInTheDocument()
    expect(screen.getByText('Team')).toBeInTheDocument()
    expect(picker()).not.toBeInTheDocument()
  })

  it('is shown by its shortened id when the caller cannot list it', async () => {
    serve({ keys: [makeKey({ team_id: '0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee' })] })
    renderKeys('/keys/key-1')
    await keyPage()
    const label = await screen.findByText('0190aaaa… (not available to you)')
    expect(label).toHaveAttribute('title', '0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee')
  })

  it('says so when the names cannot be loaded', async () => {
    const server = serve({ keys })
    server.intercept = (r) => (r.path === '/orgs/org-1/teams' ? { status: 500 } : undefined)
    renderKeys()
    expect(await screen.findByText('team-1 (name not loaded)')).toHaveAttribute('title', 'team-1')
  })

  it('is found beyond the first page of teams', async () => {
    const teams = Array.from({ length: 101 }, (_, i) => ({ id: `t-${i}`, name: `Team number ${i}` }))
    serve({ keys: [makeKey({ team_id: 't-100' })], teams })
    renderKeys()
    expect(await screen.findByText('Team number 100')).toHaveAttribute('title', 'Team number 100')
  })
})

const REFUSED = 'you are not a member of the specified team'
const DOWN = { status: 500, body: { error: { message: 'database is down' } } }

describe('after a refused creation', () => {
  /** Refuses the first creation. The reads of the account after it fail while down. */
  function refuse(server: FakeServer, status: number, message: string) {
    const state = { down: true }
    server.intercept = (r) => {
      if (r.method === 'POST' && server.sent('POST').length === 1) return { status, body: { error: { message } } }
      return r.path === '/me' && state.down && server.sent('POST').length === 1 ? DOWN : undefined
    }
    return state
  }

  it('stays blocked while the account cannot be read, until Try again succeeds', async () => {
    const server = serve({ me: inTeams(ONE) })
    await openForm()
    const account = refuse(server, 403, REFUSED)
    await submit()
    const message = await screen.findByText(/your account could not be read: database is down/i)
    expect(message.closest('[tabindex="-1"]')).toHaveFocus()
    expect(createButton()).toBeDisabled()
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await flush()
    expect(createButton()).toBeDisabled()
    account.down = false
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(createButton()).toBeEnabled())
    expect(createButton()).toHaveFocus()
    expect(screen.queryByRole('button', { name: 'Try again' })).not.toBeInTheDocument()
  })

  it('is unlocked by a read that somebody else asked for', async () => {
    const server = serve({ me: inTeams(ONE) })
    const { queryClient } = renderKeys('/keys/new')
    await createForm()
    await userEvent.type(screen.getByRole('textbox', { name: /^name$/i }), 'Mine')
    const account = refuse(server, 403, REFUSED)
    await submit()
    await screen.findByRole('button', { name: 'Try again' })
    account.down = false
    await act(() => queryClient.invalidateQueries({ queryKey: ['me'] }))
    await waitFor(() => expect(createButton()).toBeEnabled())
  })

  it.each([
    ['a validation error', 400, 'team not found'],
    ['a server error', 500, 'failed to create api key'],
  ])('does not lock a team key for %s', async (_, status, message) => {
    const server = serve({ me: ORG_ADMIN, teams: VISIBLE })
    await openForm()
    await userEvent.click(screen.getByRole('tab', { name: 'Team Key' }))
    await choose(/^team$/i, 'One')
    refuse(server, status, message)
    await submit()
    expect(await screen.findByText(message)).toBeInTheDocument()
    await waitFor(() => expect(createButton()).toHaveFocus())
    expect(screen.queryByRole('button', { name: 'Try again' })).not.toBeInTheDocument()
    await submit()
    await sentBody(server, 1)
  })
})

describe('an account that moves while the form is open', () => {
  const elsewhere = { ...MEMBER, org_id: 'org-2' }
  const nowhere = { ...MEMBER, org_id: '' }
  const MOVED = /no longer in the organization this key was started in/

  it.each([
    ['another organization', elsewhere],
    ['no organization', nowhere],
  ])('keeps the draft and sends nothing with %s', async (_, account) => {
    const server = serve()
    await openForm()
    server.me = account
    await submit()
    expect(await screen.findByText(MOVED)).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: /^name$/i })).toHaveValue('Mine')
    expect(createButton()).toBeDisabled()
    expect(server.sent('POST')).toHaveLength(0)
  })

  it.each([
    ['another organization', elsewhere],
    ['no organization', nowhere],
  ])('keeps a shown key until it is closed, with %s', async (_, account) => {
    const server = serve()
    const { queryClient, router } = renderKeys('/keys/new')
    await createForm()
    await userEvent.type(screen.getByRole('textbox', { name: /^name$/i }), 'Mine')
    await submit()
    expect(await screen.findByText(PLAINTEXT)).toBeInTheDocument()
    server.me = account
    await act(() => queryClient.invalidateQueries({ queryKey: ['me'] }))
    await flush()
    expect(screen.getByText(PLAINTEXT)).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/keys/new')
    await userEvent.click(screen.getByRole('button', { name: /copied|done|close/i }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/keys'))
  })
})

describe('while the account is checked', () => {
  async function checking(server: FakeServer) {
    const reply = held()
    server.intercept = (r) => (r.path === '/me' ? reply.sent : undefined)
    await submit()
    return reply
  }

  it('locks the key type and says what is going on', async () => {
    const server = serve({ me: ORG_ADMIN })
    const { router } = renderKeys('/keys/new')
    await createForm()
    await userEvent.type(screen.getByRole('textbox', { name: /^name$/i }), 'Mine')
    const reply = await checking(server)
    for (const tab of screen.getAllByRole('tab')) expect(tab).toBeDisabled()
    expect(screen.getByText('Checking your account...')).toHaveAttribute('role', 'status')
    await act(() => router.navigate('/keys'))
    const dialog = screen.getByRole('dialog', { name: 'Checking your account' })
    expect(dialog).toHaveTextContent('Your account is being checked before the key is created.')
    expect(dialog).not.toHaveTextContent(/being created\./)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Stay on this page' }))
    reply.send()
    await sentBody(server)
  })

  it('locks "Remove these settings"', async () => {
    const server = serve({ me: ORG_ADMIN })
    const { queryClient } = renderKeys('/keys/new')
    await createForm()
    await userEvent.type(screen.getByRole('textbox', { name: /^name$/i }), 'Mine')
    await userEvent.type(screen.getByRole('spinbutton', { name: /daily token/i }), '5')
    const reply = await checking(server)
    // The role drops through another read while the check is under way.
    act(() => void queryClient.setQueryData(['me'], { ...MEMBER, id: 'user-admin' }))
    expect(await screen.findByRole('button', { name: 'Remove these settings' })).toBeDisabled()
    reply.send()
  })

  it('returns the focus to Create when the check fails', async () => {
    const server = serve()
    await openForm()
    const reply = held()
    server.intercept = (r) => (r.path === '/me' ? reply.sent.then(() => DOWN) : undefined)
    await submit()
    // A browser takes the focus from a button that is disabled.
    act(() => (document.activeElement as HTMLElement).blur())
    reply.send()
    await waitFor(() => expect(createButton()).toHaveFocus())
  })
})

describe('having continued without a team', () => {
  async function decline(server: FakeServer) {
    server.intercept = (r) => {
      if (r.method !== 'POST' || server.sent('POST').length > 1) return undefined
      server.me = inTeams()
      return { status: 403, body: { error: { message: REFUSED } } }
    }
    await openForm()
    await submit()
    await userEvent.click(await screen.findByRole('button', { name: 'Continue without a team' }))
  }

  it('announces that and moves the focus there', async () => {
    await decline(serve({ me: inTeams(ONE) }))
    const status = screen.getByText('The key will be created without a team.')
    expect(status).toHaveAttribute('role', 'status')
    expect(status).toHaveFocus()
  })

  it('does not ask to check a team when the teams change', async () => {
    const server = serve({ me: inTeams(ONE) })
    await decline(server)
    server.me = inTeams(TWO)
    await submit()
    expect(
      await screen.findByText(
        'Your teams have changed. The key will be created without a team unless you choose one. Click Create Key again.',
      ),
    ).toBeInTheDocument()
    expect(screen.queryByText(CHANGED)).not.toBeInTheDocument()
  })
})
