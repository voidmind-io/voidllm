/** The team of a user key: chosen while creating, shown afterwards. */
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { MeTeam } from '../../hooks/useMe'
import { createForm, keyPage, renderKeys } from './testHarness'
import { makeKey, MEMBER, ORG_ADMIN, serve, type FakeServer } from './testServer'

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

const HINT = 'The model rules and limits of this team apply to the key.'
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
const submit = () => userEvent.click(screen.getByRole('button', { name: 'Create Key' }))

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
    server.intercept = (r) => {
      if (r.method !== 'POST' || server.sent('POST').length > 1) return undefined
      server.me = inTeams(...teams)
      return { status: 400, body: { error: { message: 'user is not a member of the specified team' } } }
    }
  }

  it('is said at the team field, keeps the input and takes no other team unasked', async () => {
    const server = serve({ me: inTeams(ONE, TWO) })
    endMembership(server, ONE, THREE)
    await openForm()
    await choose(/^team$/i, 'Two')
    await submit()
    expect(await screen.findByText('You are no longer a member of Two. Choose another team.')).toBeInTheDocument()
    expect(screen.getByText('user is not a member of the specified team')).toBeInTheDocument()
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
    await userEvent.click(screen.getByRole('button', { name: 'Continue without a team' }))
    await submit()
    expect(await sentBody(server, 1)).toEqual(BASE)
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
    expect(await screen.findByText('0190aaaa…')).toBeInTheDocument()
  })
})
