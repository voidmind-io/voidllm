import React from 'react'
import { render, screen, waitFor, within, fireEvent } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { describe, it, expect, vi, beforeEach, onTestFinished } from 'vitest'
import { ToastProvider } from '../hooks/useToast'
import KeysPage from './KeysPage'
import { stubCopyCommand } from '../test/insecureContext'

// ---------------------------------------------------------------------------
// Types used in mocks (mirror the production types)
// ---------------------------------------------------------------------------

interface MockAPIKey {
  id: string
  key?: string
  key_hint: string
  key_type: string
  name: string
  org_id: string
  team_id: string | null
  user_id: string | null
  service_account_id: string | null
  daily_token_limit: number
  monthly_token_limit: number
  requests_per_minute: number
  tokens_per_minute: number
  requests_per_day: number
  expires_at: string | null
  last_used_at: string | null
  created_by: string
  created_at: string
  updated_at: string
}

// ---------------------------------------------------------------------------
// Test fixtures
// ---------------------------------------------------------------------------

function makeKey(overrides: Partial<MockAPIKey> = {}): MockAPIKey {
  return {
    id: 'key-1',
    key_hint: 'sk-...abcd',
    key_type: 'user_key',
    name: 'Prod Key',
    org_id: 'org-1',
    team_id: null,
    user_id: 'user-1',
    service_account_id: null,
    daily_token_limit: 1000,
    monthly_token_limit: 0,
    requests_per_minute: 60,
    tokens_per_minute: 9000,
    requests_per_day: 0,
    expires_at: null,
    last_used_at: null,
    created_by: 'user-1',
    created_at: '2024-01-01T00:00:00Z',
    updated_at: '2024-01-01T00:00:00Z',
    ...overrides,
  }
}

const KEY_WITH_LIMITS = makeKey({ id: 'key-1', name: 'Prod Key' })

const MOCK_ME_ORG_ADMIN = {
  id: 'user-admin',
  email: 'admin@example.com',
  display_name: 'Admin',
  role: 'org_admin',
  org_id: 'org-1',
  is_system_admin: false,
}

const MOCK_ME_MEMBER = {
  id: 'user-1',
  email: 'alice@example.com',
  display_name: 'Alice',
  role: 'member',
  org_id: 'org-1',
  is_system_admin: false,
}

// ---------------------------------------------------------------------------
// Render helpers
// ---------------------------------------------------------------------------

function makeWrapper() {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  function Wrapper({ children }: { children: React.ReactNode }) {
    return (
      <QueryClientProvider client={queryClient}>
        <ToastProvider>{children}</ToastProvider>
      </QueryClientProvider>
    )
  }
  return { queryClient, Wrapper }
}

function renderKeysPage() {
  const { Wrapper } = makeWrapper()
  return render(<KeysPage />, { wrapper: Wrapper })
}

// ---------------------------------------------------------------------------
// Fetch mock helpers
// ---------------------------------------------------------------------------

type FetchMockEntry = {
  matcher: (url: string) => boolean
  response: unknown
  method?: string
}

function setupFetchMock(entries: FetchMockEntry[], capturedBodies?: Map<string, string>) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input.toString()
    const method = (init?.method ?? 'GET').toUpperCase()

    const entry = entries.find(
      (e) => e.matcher(url) && (!e.method || e.method.toUpperCase() === method),
    )

    if (entry) {
      if (capturedBodies && init?.body) {
        capturedBodies.set(`${method}:${url}`, init.body as string)
      }
      return {
        ok: true,
        status: 200,
        json: () => Promise.resolve(entry.response),
      }
    }

    return {
      ok: true,
      status: 200,
      json: () => Promise.resolve({}),
    }
  }))
}

function defaultEntries(me: unknown, keys: MockAPIKey[] = [KEY_WITH_LIMITS]): FetchMockEntry[] {
  return [
    {
      matcher: (u) => u.includes('/api/v1/license'),
      method: 'GET',
      response: { edition: 'pro', valid: true, features: ['cost_reports'] },
    },
    {
      matcher: (u) => u.includes('/api/v1/me') && !u.includes('available-models'),
      method: 'GET',
      response: me,
    },
    {
      matcher: (u) => u.includes('/api/v1/me/available-models'),
      method: 'GET',
      response: { models: [] },
    },
    {
      matcher: (u) => u.includes('/api/v1/orgs/org-1/keys'),
      method: 'GET',
      response: { data: keys, has_more: false },
    },
    {
      matcher: (u) => u.includes('/api/v1/orgs/org-1/teams'),
      method: 'GET',
      response: { data: [], has_more: false },
    },
    {
      matcher: (u) => u.includes('/api/v1/orgs/org-1/service-accounts'),
      method: 'GET',
      response: { data: [], has_more: false },
    },
  ]
}

// ---------------------------------------------------------------------------
// Dialog helpers
// ---------------------------------------------------------------------------

function getDialog(titleText: string | RegExp): HTMLElement {
  const heading = screen.getByRole('heading', { name: titleText })
  const dialog = heading.closest('[role="dialog"]')
  if (!dialog) throw new Error(`Could not find dialog with title matching ${String(titleText)}`)
  return dialog as HTMLElement
}

// Dialog moves focus to its first focusable element (the Close button) on the
// next animation frame after opening. Typing before that lands would see focus
// jump to Close mid-input, and a space typed there activates it and closes the
// dialog.
async function waitForDialogFocus(dialog: HTMLElement) {
  await waitFor(() => expect(within(dialog).getByRole('button', { name: /close/i })).toHaveFocus())
}

async function openCreateDialog(): Promise<HTMLElement> {
  await userEvent.click(screen.getByRole('button', { name: 'Create Key' }))
  await waitFor(() => expect(screen.getByRole('heading', { name: /create api key/i })).toBeInTheDocument())
  const dialog = getDialog(/create api key/i)
  await waitForDialogFocus(dialog)
  return dialog
}

async function openEditDialogForKey(keyName: string): Promise<HTMLElement> {
  const nameCell = await screen.findByText(keyName)
  const row = nameCell.closest('tr')
  if (!row) throw new Error(`Could not find table row for key "${keyName}"`)
  await userEvent.click(within(row as HTMLElement).getByTitle('Edit key'))
  await waitFor(() => expect(screen.getByRole('heading', { name: /edit api key/i })).toBeInTheDocument())
  const dialog = getDialog(/edit api key/i)
  await waitForDialogFocus(dialog)
  return dialog
}

/** Reads a ReadOnlyLimit's displayed value by its label text. */
function getReadOnlyValue(dialog: HTMLElement, label: string): string | null | undefined {
  const labelEl = within(dialog).getByText(label)
  return labelEl.nextElementSibling?.textContent
}

// ---------------------------------------------------------------------------
// Tests: CreateKeyDialog — limits section visibility
// ---------------------------------------------------------------------------

describe('KeysPage — CreateKeyDialog limits section visibility', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('shows the "Rate & Token Limits" section for org admins', async () => {
    setupFetchMock(defaultEntries(MOCK_ME_ORG_ADMIN))
    renderKeysPage()

    const dialog = await openCreateDialog()
    expect(within(dialog).getByText(/rate & token limits/i)).toBeInTheDocument()
  })

  it('hides the "Rate & Token Limits" section for members', async () => {
    setupFetchMock(defaultEntries(MOCK_ME_MEMBER))
    renderKeysPage()

    const dialog = await openCreateDialog()
    expect(within(dialog).queryByText(/rate & token limits/i)).not.toBeInTheDocument()
  })
})

// ---------------------------------------------------------------------------
// Tests: CreateKeyDialog — payload
// ---------------------------------------------------------------------------

describe('KeysPage — CreateKeyDialog payload', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('member payload contains no limit keys', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/keys') && !u.includes('/model-access'),
          method: 'POST',
          response: makeKey({ id: 'new-key', name: 'My New Key', key: 'vl_uk_secret' }),
        },
        ...defaultEntries(MOCK_ME_MEMBER),
      ],
      capturedBodies,
    )
    renderKeysPage()

    const dialog = await openCreateDialog()
    await userEvent.type(within(dialog).getByLabelText(/^name$/i), 'My New Key')
    await userEvent.click(within(dialog).getByRole('button', { name: /create key/i }))

    await waitFor(() => expect(capturedBodies.has('POST:/api/v1/orgs/org-1/keys')).toBe(true))
    const body = JSON.parse(capturedBodies.get('POST:/api/v1/orgs/org-1/keys')!)
    expect(body).not.toHaveProperty('daily_token_limit')
    expect(body).not.toHaveProperty('monthly_token_limit')
    expect(body).not.toHaveProperty('requests_per_minute')
    expect(body).not.toHaveProperty('requests_per_day')
  })

  it('org admin payload contains only the limit field that was touched', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/keys') && !u.includes('/model-access'),
          method: 'POST',
          response: makeKey({ id: 'new-key-2', name: 'Admin Key', key: 'vl_uk_secret2' }),
        },
        ...defaultEntries(MOCK_ME_ORG_ADMIN),
      ],
      capturedBodies,
    )
    renderKeysPage()

    const dialog = await openCreateDialog()
    await userEvent.type(within(dialog).getByLabelText(/^name$/i), 'Admin Key')

    // Expand the collapsible limits section and set only the daily token limit.
    await userEvent.click(within(dialog).getByText(/rate & token limits/i))
    await userEvent.type(await within(dialog).findByLabelText(/daily token limit/i), '2000')

    await userEvent.click(within(dialog).getByRole('button', { name: /create key/i }))

    await waitFor(() => expect(capturedBodies.has('POST:/api/v1/orgs/org-1/keys')).toBe(true))
    const body = JSON.parse(capturedBodies.get('POST:/api/v1/orgs/org-1/keys')!)
    expect(body.daily_token_limit).toBe(2000)
    expect(body).not.toHaveProperty('monthly_token_limit')
    expect(body).not.toHaveProperty('requests_per_minute')
    expect(body).not.toHaveProperty('requests_per_day')
  })

  it('shows an inline error and disables Create when a negative limit is entered, and sends no POST', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/keys') && !u.includes('/model-access'),
          method: 'POST',
          response: makeKey({ id: 'new-key-3', name: 'Invalid Limit Key' }),
        },
        ...defaultEntries(MOCK_ME_ORG_ADMIN),
      ],
      capturedBodies,
    )
    renderKeysPage()

    const dialog = await openCreateDialog()
    await userEvent.type(within(dialog).getByLabelText(/^name$/i), 'Invalid Limit Key')

    await userEvent.click(within(dialog).getByText(/rate & token limits/i))
    await userEvent.type(await within(dialog).findByLabelText(/daily token limit/i), '-1')

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(/whole number of 0 or greater/i)
    expect(within(dialog).getByRole('button', { name: /create key/i })).toBeDisabled()

    await userEvent.click(within(dialog).getByRole('button', { name: /create key/i }))
    expect(capturedBodies.has('POST:/api/v1/orgs/org-1/keys')).toBe(false)
  })
})

// ---------------------------------------------------------------------------
// Tests: EditKeyDialog — member (read-only limits)
// ---------------------------------------------------------------------------

describe('KeysPage — cost limit payloads', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('create sends only the cost field that was filled', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/keys') && !u.includes('/model-access'),
          method: 'POST',
          response: makeKey({ id: 'new-key-3', name: 'Cost Key', key: 'vl_uk_secret3' }),
        },
        ...defaultEntries(MOCK_ME_ORG_ADMIN),
      ],
      capturedBodies,
    )
    renderKeysPage()

    const dialog = await openCreateDialog()
    await userEvent.type(within(dialog).getByLabelText(/^name$/i), 'Cost Key')
    await userEvent.click(within(dialog).getByText(/rate & token limits/i))
    const daily = await within(dialog).findByLabelText(/daily cost limit/i)
    await waitFor(() => expect(daily).toBeEnabled())
    await userEvent.type(daily, '7.5')
    await userEvent.click(within(dialog).getByRole('button', { name: /create key/i }))

    await waitFor(() => expect(capturedBodies.has('POST:/api/v1/orgs/org-1/keys')).toBe(true))
    const body = JSON.parse(capturedBodies.get('POST:/api/v1/orgs/org-1/keys')!)
    expect(body.daily_cost_limit).toBe('7.5')
    expect(body).not.toHaveProperty('monthly_cost_limit')
  })

  it('edit sends only the changed cost field and "0" when cleared', async () => {
    const capturedBodies = new Map<string, string>()
    const key = { ...KEY_WITH_LIMITS, daily_cost_limit: '5.00', monthly_cost_limit: '20.00' }
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/keys/key-1'),
          method: 'PATCH',
          response: key,
        },
        ...defaultEntries(MOCK_ME_ORG_ADMIN, [key]),
      ],
      capturedBodies,
    )
    renderKeysPage()

    const dialog = await openEditDialogForKey('Prod Key')
    const daily = within(dialog).getByLabelText(/daily cost limit/i)
    await waitFor(() => expect(daily).toBeEnabled())
    await userEvent.clear(daily)
    await userEvent.click(within(dialog).getByRole('button', { name: /save changes/i }))

    await waitFor(() =>
      expect(capturedBodies.has('PATCH:/api/v1/orgs/org-1/keys/key-1')).toBe(true),
    )
    expect(JSON.parse(capturedBodies.get('PATCH:/api/v1/orgs/org-1/keys/key-1')!)).toEqual({
      daily_cost_limit: '0',
    })
  })
})

describe('KeysPage — EditKeyDialog for members', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('shows read-only limit values and a note that only org admins can change them', async () => {
    setupFetchMock(defaultEntries(MOCK_ME_MEMBER, [KEY_WITH_LIMITS]))
    renderKeysPage()

    const dialog = await openEditDialogForKey('Prod Key')

    expect(getReadOnlyValue(dialog, 'Daily Token Limit')).toBe('1,000')
    expect(getReadOnlyValue(dialog, 'Monthly Token Limit')).toBe('Unlimited')
    expect(getReadOnlyValue(dialog, 'Requests per Minute')).toBe('60')
    expect(getReadOnlyValue(dialog, 'Tokens / minute')).toBe('9,000')
    expect(getReadOnlyValue(dialog, 'Requests per Day')).toBe('Unlimited')

    expect(
      within(dialog).getByText(/only organization admins can change key limits/i),
    ).toBeInTheDocument()

    // No editable number inputs for limits should be present.
    expect(within(dialog).queryAllByRole('spinbutton')).toHaveLength(0)
  })

  it('rename payload contains no limit keys', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/keys/key-1'),
          method: 'PATCH',
          response: { ...KEY_WITH_LIMITS, name: 'Renamed Key' },
        },
        ...defaultEntries(MOCK_ME_MEMBER, [KEY_WITH_LIMITS]),
      ],
      capturedBodies,
    )
    renderKeysPage()

    const dialog = await openEditDialogForKey('Prod Key')
    const nameInput = within(dialog).getByLabelText(/^name$/i)
    await userEvent.clear(nameInput)
    await userEvent.type(nameInput, 'Renamed Key')

    await userEvent.click(within(dialog).getByRole('button', { name: /save changes/i }))

    await waitFor(() =>
      expect(capturedBodies.has('PATCH:/api/v1/orgs/org-1/keys/key-1')).toBe(true),
    )
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/orgs/org-1/keys/key-1')!)
    expect(body).toEqual({ name: 'Renamed Key' })
  })
})

// ---------------------------------------------------------------------------
// Tests: EditKeyDialog — org admin (editable limits)
// ---------------------------------------------------------------------------

describe('KeysPage — EditKeyDialog for org admins', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('sends only the changed limit field on submit', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/keys/key-1'),
          method: 'PATCH',
          response: { ...KEY_WITH_LIMITS, requests_per_minute: 120 },
        },
        ...defaultEntries(MOCK_ME_ORG_ADMIN, [KEY_WITH_LIMITS]),
      ],
      capturedBodies,
    )
    renderKeysPage()

    const dialog = await openEditDialogForKey('Prod Key')

    const rpmInput = within(dialog).getByLabelText(/requests per minute/i)
    await userEvent.clear(rpmInput)
    await userEvent.type(rpmInput, '120')

    await userEvent.click(within(dialog).getByRole('button', { name: /save changes/i }))

    await waitFor(() =>
      expect(capturedBodies.has('PATCH:/api/v1/orgs/org-1/keys/key-1')).toBe(true),
    )
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/orgs/org-1/keys/key-1')!)
    expect(body).toEqual({ requests_per_minute: 120 })
  })

  it('sends tokens_per_minute when it is changed', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/keys/key-1'),
          method: 'PATCH',
          response: { ...KEY_WITH_LIMITS, tokens_per_minute: 5000 },
        },
        ...defaultEntries(MOCK_ME_ORG_ADMIN, [KEY_WITH_LIMITS]),
      ],
      capturedBodies,
    )
    renderKeysPage()

    const dialog = await openEditDialogForKey('Prod Key')
    const tpmInput = within(dialog).getByLabelText(/tokens \/ minute/i)
    expect(tpmInput).toHaveValue(9000)
    await userEvent.clear(tpmInput)
    await userEvent.type(tpmInput, '5000')
    await userEvent.click(within(dialog).getByRole('button', { name: /save changes/i }))

    await waitFor(() =>
      expect(capturedBodies.has('PATCH:/api/v1/orgs/org-1/keys/key-1')).toBe(true),
    )
    const body = JSON.parse(capturedBodies.get('PATCH:/api/v1/orgs/org-1/keys/key-1')!)
    expect(body).toEqual({ tokens_per_minute: 5000 })
  })

  it('rejects a negative tokens_per_minute inline and sends no PATCH', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/keys/key-1'),
          method: 'PATCH',
          response: KEY_WITH_LIMITS,
        },
        ...defaultEntries(MOCK_ME_ORG_ADMIN, [KEY_WITH_LIMITS]),
      ],
      capturedBodies,
    )
    renderKeysPage()

    const dialog = await openEditDialogForKey('Prod Key')
    const tpmInput = within(dialog).getByLabelText(/tokens \/ minute/i)
    await userEvent.clear(tpmInput)
    await userEvent.type(tpmInput, '-1')

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(/whole number of 0 or greater/i)
    expect(within(dialog).getByRole('button', { name: /save changes/i })).toBeDisabled()
    expect(capturedBodies.has('PATCH:/api/v1/orgs/org-1/keys/key-1')).toBe(false)
  })

  it('shows an inline error and disables Save when a negative limit is entered, and sends no PATCH', async () => {
    const capturedBodies = new Map<string, string>()
    setupFetchMock(
      [
        {
          matcher: (u) => u.includes('/api/v1/orgs/org-1/keys/key-1'),
          method: 'PATCH',
          response: KEY_WITH_LIMITS,
        },
        ...defaultEntries(MOCK_ME_ORG_ADMIN, [KEY_WITH_LIMITS]),
      ],
      capturedBodies,
    )
    renderKeysPage()

    const dialog = await openEditDialogForKey('Prod Key')

    const rpmInput = within(dialog).getByLabelText(/requests per minute/i)
    await userEvent.clear(rpmInput)
    await userEvent.type(rpmInput, '-1')

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(/whole number of 0 or greater/i)
    expect(within(dialog).getByRole('button', { name: /save changes/i })).toBeDisabled()

    await userEvent.click(within(dialog).getByRole('button', { name: /save changes/i }))
    expect(capturedBodies.has('PATCH:/api/v1/orgs/org-1/keys/key-1')).toBe(false)
  })
})

describe('KeysPage - the key that is shown once', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('stays on screen after Escape and closes with Done', async () => {
    setupFetchMock([
      {
        matcher: (u) => u.includes('/api/v1/orgs/org-1/keys') && !u.includes('/model-access'),
        method: 'POST',
        response: makeKey({ id: 'new-key', name: 'Once', key: 'vl_uk_secret' }),
      },
      ...defaultEntries(MOCK_ME_MEMBER),
    ])
    renderKeysPage()

    const dialog = await openCreateDialog()
    await userEvent.type(within(dialog).getByLabelText(/^name$/i), 'Once')
    await userEvent.click(within(dialog).getByRole('button', { name: /create key/i }))
    expect(await screen.findByText('vl_uk_secret')).toBeInTheDocument()

    await userEvent.keyboard('{Escape}')
    expect(screen.getByText('vl_uk_secret')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Done' }))
    expect(screen.queryByText('vl_uk_secret')).not.toBeInTheDocument()
  })
})

describe('KeysPage - copying the new key without navigator.clipboard (plain HTTP)', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  async function createKey() {
    setupFetchMock([
      {
        matcher: (u) => u.includes('/api/v1/orgs/org-1/keys') && !u.includes('/model-access'),
        method: 'POST',
        response: makeKey({ id: 'new-key', name: 'Once', key: 'vl_uk_secret' }),
      },
      ...defaultEntries(MOCK_ME_MEMBER),
    ])
    renderKeysPage()
    const dialog = await openCreateDialog()
    await userEvent.type(within(dialog).getByLabelText(/^name$/i), 'Once')
    await userEvent.click(within(dialog).getByRole('button', { name: /create key/i }))
    await screen.findByText('vl_uk_secret')
    const created = getDialog(/key created/i)
    await waitForDialogFocus(created)
    // userEvent installs its own clipboard, so it is removed after the typing.
    vi.stubGlobal('navigator', {})
    onTestFinished(() => void vi.unstubAllGlobals())
    const button = within(created).getByRole('button', { name: 'Copy Key' })
    button.focus()
    return { created, button }
  }

  it('copies the key and keeps the focus on the button in the dialog', async () => {
    const { button } = await createKey()
    const command = stubCopyCommand()
    // A browser may move the focus while it runs the command.
    const run = document.execCommand.bind(document)
    document.execCommand = (name: string) => {
      ;(document.activeElement as HTMLElement).blur()
      return run(name)
    }
    fireEvent.click(button)
    expect(await screen.findByText('Copied!')).toBeInTheDocument()
    expect(command.copied).toEqual(['vl_uk_secret'])
    expect(button).toHaveFocus()
  })

  it('keeps a key selected by hand when copying fails', async () => {
    const { created, button } = await createKey()
    stubCopyCommand(false)
    window.getSelection()?.selectAllChildren(within(created).getByText('vl_uk_secret'))
    fireEvent.click(button)
    expect(await within(created).findByText('Copy failed, copy manually')).toBeInTheDocument()
    expect(String(window.getSelection())).toBe('vl_uk_secret')
  })
})

describe('KeysPage - rotating a key', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('shows the new key from the rotate response', async () => {
    setupFetchMock([
      {
        matcher: (u) => u.endsWith('/api/v1/orgs/org-1/keys/key-1/rotate'),
        method: 'POST',
        response: { new_key: { id: 'key-2', key: 'vl_uk_rotated', hint: 'vl_uk_...ated' }, old_key: { id: 'key-1' } },
      },
      ...defaultEntries(MOCK_ME_MEMBER),
    ])
    renderKeysPage()

    await userEvent.click(await screen.findByRole('button', { name: 'Rotate key' }))
    await userEvent.click(within(getDialog(/rotate api key/i)).getByRole('button', { name: 'Rotate' }))

    expect(await screen.findByText('vl_uk_rotated')).toBeInTheDocument()
  })
})
