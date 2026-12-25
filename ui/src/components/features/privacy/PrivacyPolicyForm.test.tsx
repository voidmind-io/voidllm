// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import TeamPrivacyTab from '../../../pages/TeamPrivacyTab'
import OrgPrivacyTab from '../../../pages/OrgPrivacyTab'
import { ToastProvider } from '../../../hooks/useToast'
import { LOCAL_STORAGE_KEY, SESSION_EXPIRY_KEY } from '../../../lib/constants'
import type { PIIPolicy, PIIPolicyResponse, PIIPolicyView } from '../../../hooks/usePIIPolicy'
import { rebaseDraft, draftFromPolicy, describeChanges, sameTerm, sameWord } from './policyForm'

const view = (over: Partial<PIIPolicyView> = {}): PIIPolicyView => ({
  enabled: false,
  rules: { checksums: false, german_ids: false, names: false, ip_addresses: false },
  always_mask_count: 0,
  never_mask_count: 0,
  ner: { min_score: 0.5, common_word_min_score: 0.9, context_rule: true },
  ...over,
})

const response = (over: Partial<PIIPolicyResponse> = {}): PIIPolicyResponse => ({
  scope: 'org',
  org_id: 'org-1',
  active: true,
  configured: false,
  version: 0,
  revision: 'none',
  model_detection: true,
  policy: {},
  inherited: view(),
  effective: view(),
  locked_by: {},
  ...over,
})

const teamResponse = (over: Partial<PIIPolicyResponse> = {}) =>
  response({ scope: 'team', locked_by: { never_mask: 'org', 'ner.context_rule': 'org' }, ...over })

const stats = {
  from: '2026-12-01T00:00:00Z',
  to: '2026-12-03T12:00:00Z',
  group_by: 'type',
  total: 7,
  totals: [{ key: 'EMAIL', count: 7 }],
  daily: [{ day: '2026-12-02', type: 'EMAIL', count: 7 }],
}

interface Stub {
  role?: string
  teamRole?: 'team_admin' | 'member'
  policy?: PIIPolicyResponse
  /** Overrides the answer of a PUT. */
  put?: () => { status: number; body: unknown }
  /** Overrides the answer of a DELETE. */
  del?: () => { status: number; body: unknown }
  stats?: unknown
  statsReply?: () => { status: number; body: unknown }
  /** Holds back the answer of a PUT until resolved. */
  putGate?: Promise<void>
  licensed?: boolean
}

let requests: { method: string; url: string; body?: PIIPolicy; ifMatch?: string }[] = []
let current: PIIPolicyResponse
/** Makes reading the policy, or the organization lookup of a team page, fail. */
let failing: 'policy' | 'lookup' | undefined
/** Whether the organization policy of a team stub is the unreadable one. */
let orgUnreadable = false
/** What the license endpoint says about pii_governance. */
let licensed = true

function stubFetch({ role = 'member', teamRole = 'member', policy = response(), put, del, stats: s, statsReply, putGate, licensed: hasLicense = true }: Stub) {
  licensed = hasLicense
  orgUnreadable = false
  failing = undefined
  current = policy
  requests = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const ifMatch = (init?.headers as Record<string, string> | undefined)?.['If-Match']
      requests.push({ method, url, ifMatch, body: init?.body ? JSON.parse(String(init.body)) : undefined })
      let status = 200
      let body: unknown = {}
      if (url.endsWith('/me')) {
        body = {
          id: 'u1',
          role,
          org_id: 'org-1',
          is_system_admin: false,
          teams: [{ team_id: 't1', name: 'T', role: teamRole }],
        }
      } else if (url.endsWith('/license')) {
        body = { valid: licensed, features: licensed ? ['pii_governance'] : [] }
      } else if (url.includes('/pii/stats')) {
        if (statsReply) ({ status, body } = statsReply())
        else body = s ?? { ...stats, total: 0, totals: [], daily: [] }
      } else if (url.endsWith('/effective')) {
        const { active, unreadable, model_detection, effective } = current
        // A team answer also covers the organization; its own is asked for separately.
        const own = url.includes('/orgs/') && current.scope === 'team' ? orgUnreadable : unreadable
        body = { active, unreadable: own, model_detection, effective: own ? undefined : effective }
        if (failing === 'lookup' && url.includes('/orgs/')) status = 500
      } else if (url.endsWith('/pii-policy')) {
        if (method === 'PUT') {
          await putGate
          if (put) ({ status, body } = put())
          else {
            current = {
              ...current,
              configured: true,
              version: current.version + 1,
              revision: `p.${current.version + 1}`,
              policy: requests.at(-1)!.body!,
            }
            body = current
          }
        } else if (method === 'DELETE') {
          if (del) ({ status, body } = del())
          else if (ifMatch !== `"${current.revision}"`) {
            status = 409
            body = { error: { code: 'pii_policy_conflict', message: 'changed' } }
          } else {
            current = { ...current, configured: false, version: 0, revision: 'none', policy: {} }
            status = 204
          }
        } else {
          body = current.unreadable ? { ...current, effective: undefined } : current
          if (failing === 'policy') status = 500
        }
      } else if (url.includes('/teams')) {
        body = { data: [], has_more: false }
      }
      return { ok: status < 300, status, statusText: '', json: () => Promise.resolve(body) }
    }),
  )
}

let client: QueryClient

function renderAt(path: string, reuse?: QueryClient) {
  const queryClient = reuse ?? new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client = queryClient
  return render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <MemoryRouter initialEntries={[path]}>
          <Routes>
            <Route path="/teams/:teamId/privacy" element={<TeamPrivacyTab />} />
            <Route path="/org/privacy" element={<OrgPrivacyTab />} />
          </Routes>
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  )
}

const field = (name: string) => screen.getByRole('group', { name })
const option = (name: string, label: RegExp) => within(field(name)).getByRole('radio', { name: label })
const saveButton = () => screen.getByRole('button', { name: 'Save policy' })
const putBody = () => requests.find((r) => r.method === 'PUT')?.body
const loaded = () => screen.findByRole('button', { name: 'Save policy' })
const UPGRADE = 'This feature requires a Pro or Enterprise license'
/** The license changes while the page is open. */
async function setLicensed(value: boolean) {
  licensed = value
  await act(() => client.invalidateQueries({ queryKey: ['license'] }))
}
const sent = (method: string) => requests.filter((r) => r.method === method).map((r) => r.ifMatch)
/** Another writer stores a new version, and a background refetch brings it in. */
async function otherWriter(policy: PIIPolicy, version: number) {
  current = { ...current, configured: true, version, revision: `p.${version}`, policy }
  await act(() => client.invalidateQueries({ queryKey: ['pii-policy'] }))
}
function unload() {
  const event = new Event('beforeunload', { cancelable: true })
  window.dispatchEvent(event)
  return event.defaultPrevented
}

beforeEach(() => {
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_x')
  localStorage.setItem(SESSION_EXPIRY_KEY, '2099-01-01T00:00:00Z')
})

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

describe('organization policy form', () => {
  it('sends only what is set here and keeps false distinct from unset', async () => {
    stubFetch({ role: 'org_admin' })
    renderAt('/org/privacy')
    await loaded()
    expect(saveButton()).toBeDisabled()

    await userEvent.click(option('Names', /^Off$/))
    expect(screen.getByText('Unsaved changes')).toBeInTheDocument()
    await userEvent.click(saveButton())

    await waitFor(() => expect(putBody()).toEqual({ rules: { names: false } }))
  })

  it('resets a stored value to inherited by leaving it out', async () => {
    const policy = response({ configured: true, version: 1, policy: { enabled: true, rules: { names: false } } })
    stubFetch({ role: 'org_admin', policy })
    renderAt('/org/privacy')
    await loaded()
    expect(option('Names', /^Off$/)).toBeChecked()

    await userEvent.click(option('Names', /^Inherited/))
    await userEvent.click(saveButton())

    await waitFor(() => expect(putBody()).toEqual({ enabled: true }))
  })

  it('disables fields locked by the global configuration', async () => {
    const policy = response({ locked_by: { enabled: 'global', 'rules.names': 'global' } })
    stubFetch({ role: 'org_admin', policy })
    renderAt('/org/privacy')
    await loaded()
    expect(option('Names', /^Off$/)).toBeDisabled()
    expect(within(field('Names')).getByText('Set globally')).toBeInTheDocument()
    expect(option('Checksums', /^Off$/)).toBeEnabled()
  })

  it('adds and removes terms and can set never_mask', async () => {
    stubFetch({ role: 'org_admin' })
    renderAt('/org/privacy')
    await loaded()

    const term = screen.getByLabelText('Term to always mask')
    await userEvent.type(term, 'Acme')
    expect(saveButton()).toBeDisabled()
    await userEvent.type(term, '{Enter}')
    await userEvent.type(screen.getByLabelText('Word to never mask'), 'Sir{Enter}')
    await userEvent.type(screen.getByLabelText('Word to never mask'), 'sir{Enter}')
    expect(screen.getByText('This term is already in the list.')).toBeInTheDocument()
    await userEvent.clear(screen.getByLabelText('Word to never mask'))
    await userEvent.click(saveButton())

    await waitFor(() =>
      expect(putBody()).toEqual({ always_mask: [{ term: 'Acme', type: 'NAME' }], never_mask: ['Sir'] }),
    )
    expect(await screen.findByRole('button', { name: 'Remove Acme' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Remove Acme' }))
    expect(screen.queryByRole('button', { name: 'Remove Acme' })).not.toBeInTheDocument()
    expect(Object.values(localStorage).join()).not.toContain('Acme')
  })

  it('keeps edits after a 409 and saves on the reloaded revision', async () => {
    const policy = response({ configured: true, version: 1, revision: 'p.1', policy: { rules: { checksums: true } } })
    let reject = true
    stubFetch({
      role: 'org_admin',
      policy,
      put: () => {
        if (reject) {
          return { status: 409, body: { error: { code: 'pii_policy_conflict', message: 'changed' } } }
        }
        return { status: 200, body: current }
      },
    })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    current = { ...current, version: 2, revision: 'p.2', policy: { rules: { checksums: true, ip_addresses: true } } }
    await userEvent.click(saveButton())

    expect(await screen.findByText('Someone else saved this policy')).toBeInTheDocument()
    expect(option('Names', /^On$/)).toBeChecked()
    expect(sent('PUT')).toEqual(['"p.1"'])

    await userEvent.click(screen.getByRole('button', { name: 'Reload and keep my changes' }))
    expect(await screen.findByText('Changed by someone else: IP addresses.')).toBeInTheDocument()
    expect(option('IP addresses', /^On$/)).toBeChecked()
    expect(option('Names', /^On$/)).toBeChecked()
    expect(screen.queryByText('Someone else saved this policy')).not.toBeInTheDocument()

    reject = false
    await userEvent.click(saveButton())
    await waitFor(() => expect(sent('PUT')).toEqual(['"p.1"', '"p.2"']))
  })

  it('keeps the base revision when a refetch arrives during editing', async () => {
    const policy = response({ configured: true, version: 1, revision: 'p.1' })
    stubFetch({
      role: 'org_admin',
      policy,
      put: () => ({ status: 409, body: { error: { code: 'pii_policy_conflict', message: 'changed' } } }),
    })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    await otherWriter({ rules: { names: false } }, 2)

    expect(await screen.findByText('Someone else saved this policy')).toBeInTheDocument()
    await userEvent.click(saveButton())
    await waitFor(() => expect(sent('PUT')).toEqual(['"p.1"']))

    await userEvent.click(screen.getByRole('button', { name: 'Reload and keep my changes' }))
    expect(await screen.findByText(/Your value is kept for: Names\./)).toBeInTheDocument()
  })

  it('takes over a refetched policy while nothing is edited', async () => {
    stubFetch({ role: 'org_admin' })
    renderAt('/org/privacy')
    await loaded()
    await otherWriter({ rules: { names: true } }, 4)

    await waitFor(() => expect(option('Names', /^On$/)).toBeChecked())
    await userEvent.click(option('Checksums', /^On$/))
    await userEvent.click(saveButton())
    await waitFor(() => expect(sent('PUT')).toEqual(['"p.4"']))
  })

  it('warns about leaving only while there are unsaved changes', async () => {
    stubFetch({ role: 'org_admin' })
    renderAt('/org/privacy')
    await loaded()
    expect(unload()).toBe(false)
    await userEvent.click(option('Names', /^On$/))
    expect(unload()).toBe(true)
    await userEvent.click(saveButton())
    expect(await screen.findByText('Privacy policy saved')).toBeInTheDocument()
    expect(sent('PUT')).toEqual(['"none"'])
    expect(unload()).toBe(false)
  })

  it('does not hold up leaving once the session is over', async () => {
    stubFetch({ role: 'org_admin' })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    localStorage.removeItem(LOCAL_STORAGE_KEY)
    expect(unload()).toBe(false)
  })

  it('says when model detection is not set up', async () => {
    stubFetch({ role: 'org_admin', policy: response({ model_detection: false }) })
    renderAt('/org/privacy')
    await loaded()
    expect(screen.getByText('The name recognition settings currently have no effect.')).toBeInTheDocument()
  })

  it('says nothing about model detection when it is set up', async () => {
    stubFetch({ role: 'org_admin' })
    renderAt('/org/privacy')
    await loaded()
    expect(screen.queryByText(/have no effect/)).not.toBeInTheDocument()
  })

  it('explains a floor rejection', async () => {
    stubFetch({
      role: 'org_admin',
      put: () => ({ status: 400, body: { error: { code: 'pii_policy_floor', message: 'rules.names: is on' } } }),
    })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^Off$/))
    await userEvent.click(saveButton())
    expect(await screen.findByText(/below the global configuration/)).toBeInTheDocument()
  })

  it('disables the whole form while saving', async () => {
    let release = () => {}
    const putGate = new Promise<void>((resolve) => {
      release = resolve
    })
    stubFetch({ role: 'org_admin', putGate })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    await userEvent.click(saveButton())

    expect(screen.getByLabelText('Term to always mask')).toBeDisabled()
    expect(option('Checksums', /^On$/)).toBeDisabled()
    act(() => release())
    await waitFor(() => expect(screen.getByLabelText('Term to always mask')).toBeEnabled())
  })

  it('sends a stored value of a locked field unchanged and lets it be reset', async () => {
    const policy = response({
      configured: true,
      version: 1,
      revision: 'p.1',
      policy: { rules: { names: false } },
      locked_by: { 'rules.names': 'global' },
    })
    stubFetch({ role: 'org_admin', policy })
    renderAt('/org/privacy')
    await loaded()
    expect(within(field('Names')).getByText(/stored here \(Off\).*applies again if the lock is lifted/)).toBeInTheDocument()
    await userEvent.click(option('Checksums', /^On$/))
    await userEvent.click(saveButton())
    await waitFor(() => expect(putBody()).toEqual({ rules: { checksums: true, names: false } }))
    await screen.findByText('Privacy policy saved')

    requests = []
    await userEvent.click(screen.getByRole('button', { name: 'Reset Names to inherited' }))
    await userEvent.click(saveButton())
    await waitFor(() => expect(putBody()).toEqual({ rules: { checksums: true } }))
  })

  it('blocks saving a merged list above the limit and says how many to remove', async () => {
    const terms = (n: number) => Array.from({ length: n }, (_, i) => `w${i}`)
    stubFetch({
      role: 'org_admin',
      policy: response({ configured: true, version: 1, revision: 'p.1', policy: { never_mask: terms(498) } }),
    })
    renderAt('/org/privacy')
    // With 500 rows, queries by role or by label walk every row for every
    // candidate and take seconds. Elements are found by text or selector here.
    const button = (text: string) => screen.getByText(text, { selector: 'button, button *' }).closest('button')!
    await screen.findByText('Save policy')
    // Pasted, because every typed letter would render the whole list again.
    await userEvent.click(screen.getByText<HTMLLabelElement>('Word to never mask', { selector: 'label' }).control!)
    await userEvent.paste('mine')
    await userEvent.keyboard('{Enter}')
    await otherWriter({ never_mask: [...terms(498), 'theirs1', 'theirs2'] }, 2)
    await screen.findByText('Reload and keep my changes')
    await userEvent.click(button('Reload and keep my changes'))

    expect(await screen.findByText(/Remove 1 to save/)).toBeInTheDocument()
    expect(screen.getByText(/Combined with your changes: Never-mask words/)).toBeInTheDocument()
    expect(button('Save policy')).toBeDisabled()
    await userEvent.click(document.querySelector('button[aria-label="Remove mine"]')!)
    expect(screen.queryByText(/Remove 1 to save/)).not.toBeInTheDocument()
  })

  it('switches to the unlicensed view when a save says the feature is gone', async () => {
    stubFetch({
      role: 'org_admin',
      put: () => {
        licensed = false
        return { status: 403, body: { error: { code: 'feature_unavailable', message: 'no' } } }
      },
    })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    await userEvent.click(saveButton())
    expect(await screen.findByText('This feature requires a Pro or Enterprise license')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Save policy' })).not.toBeInTheDocument()
  })

  /** The global configuration starts to fix the field while it is being edited. */
  async function lockNames() {
    current = { ...current, locked_by: { 'rules.names': 'global' } }
    await act(() => client.invalidateQueries({ queryKey: ['pii-policy'] }))
  }

  it('says that an edit to Off cannot be saved once the field is locked', async () => {
    stubFetch({ role: 'org_admin' })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^Off$/))
    await lockNames()

    expect(await screen.findByText(/Your change to Off cannot be saved: this setting is now set globally/)).toBeInTheDocument()
    expect(screen.getByText('Cannot be saved: Names.')).toBeInTheDocument()
    expect(screen.queryByText(/value is stored here/)).not.toBeInTheDocument()
    expect(saveButton()).toBeDisabled()
    expect(unload()).toBe(true)
  })

  it('does not claim after a merge that a dropped edit was kept', async () => {
    stubFetch({ role: 'org_admin', policy: response({ configured: true, version: 1, revision: 'p.1' }) })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^Off$/))
    current = { ...current, locked_by: { 'rules.names': 'global' } }
    await otherWriter({ rules: { names: true } }, 2)
    await userEvent.click(await screen.findByRole('button', { name: 'Reload and keep my changes' }))

    expect(await screen.findByText(/Changed by someone else: Names\./)).toBeInTheDocument()
    expect(screen.queryByText(/Your value is kept for/)).not.toBeInTheDocument()
    expect(screen.getByText(/Your change to Off cannot be saved/)).toBeInTheDocument()
  })

  it('says that a stored On still protects if the level above is relaxed', async () => {
    const policy = response({ configured: true, version: 1, policy: { rules: { names: true } }, locked_by: { 'rules.names': 'global' } })
    stubFetch({ role: 'org_admin', policy })
    renderAt('/org/privacy')
    await loaded()
    expect(within(field('Names')).getByText(/keeps protecting if that level is relaxed later/)).toBeInTheDocument()
    expect(within(field('Names')).queryByText(/no effect/)).not.toBeInTheDocument()
  })

  it('keeps the draft while the license is gone and shows it again', async () => {
    stubFetch({
      role: 'org_admin',
      put: () => {
        licensed = false
        return { status: 403, body: { error: { code: 'feature_unavailable', message: 'no' } } }
      },
    })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    await userEvent.click(saveButton())
    expect(await screen.findByText('This feature requires a Pro or Enterprise license')).toBeInTheDocument()

    await setLicensed(true)
    await loaded()
    expect(option('Names', /^On$/)).toBeChecked()
    expect(screen.getByText('Unsaved changes')).toBeInTheDocument()
  })

  it('closes the type menu when the settings view is hidden', async () => {
    stubFetch({ role: 'org_admin' })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(screen.getByRole('combobox', { name: 'Type' }))
    expect(screen.getByRole('listbox')).toBeInTheDocument()
    // Keyboard activation: no mouse press outside the menu to close it.
    fireEvent.click(screen.getByRole('link', { name: 'Statistics' }))
    await screen.findByText('Nothing was replaced in this period.')
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
  })

  it('warns when the inherited and own never-mask words may exceed the limit', async () => {
    const policy = response({ inherited: view({ never_mask_count: 1000 }) })
    stubFetch({ role: 'org_admin', policy })
    renderAt('/org/privacy')
    await loaded()
    expect(screen.queryByText(/may exceed the limit/)).not.toBeInTheDocument()
    await userEvent.type(screen.getByLabelText('Word to never mask'), 'Sir{Enter}')
    expect(screen.getByText(/may exceed the limit of 1000.*count once/)).toBeInTheDocument()
    expect(saveButton()).toBeEnabled()
  })

  it('announces a conflict in the form, in view, without a toast', async () => {
    const scroll = vi.fn()
    Element.prototype.scrollIntoView = scroll
    stubFetch({
      role: 'org_admin',
      put: () => ({ status: 409, body: { error: { code: 'pii_policy_conflict', message: 'changed' } } }),
    })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    await userEvent.click(saveButton())

    expect(await screen.findByRole('alert')).toHaveTextContent('Someone else saved this policy')
    expect(screen.queryByRole('button', { name: 'Dismiss notification' })).not.toBeInTheDocument()
    expect(scroll).toHaveBeenCalledTimes(1)
    await userEvent.click(saveButton())
    await waitFor(() => expect(scroll).toHaveBeenCalledTimes(2))
    delete (Element.prototype as Partial<Element>).scrollIntoView
  })

  const rejected = () => ({
    status: 400,
    body: { error: { code: 'pii_policy_invalid', message: 'bad' } },
  })
  const errorToast = () => screen.queryByText(/The policy is not valid/)

  async function saveAndFail() {
    stubFetch({ role: 'org_admin', put: rejected })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    await userEvent.click(saveButton())
    expect(await screen.findByText(/The policy is not valid/)).toBeInTheDocument()
  }

  it('dismisses its error toast when the user edits again', async () => {
    await saveAndFail()
    await userEvent.click(option('Checksums', /^On$/))
    expect(errorToast()).not.toBeInTheDocument()
  })

  it('replaces its error toast on the next save', async () => {
    await saveAndFail()
    await userEvent.click(saveButton())
    await waitFor(() => expect(requests.filter((r) => r.method === 'PUT')).toHaveLength(2))
    expect(await screen.findAllByText(/The policy is not valid/)).toHaveLength(1)
  })

  it('dismisses its error toast on reload', async () => {
    await saveAndFail()
    await otherWriter({ rules: { ip_addresses: true } }, 2)
    await userEvent.click(await screen.findByRole('button', { name: 'Reload and keep my changes' }))
    await waitFor(() => expect(errorToast()).not.toBeInTheDocument())
  })

  it('discards edits', async () => {
    stubFetch({ role: 'org_admin' })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    await userEvent.click(screen.getByRole('button', { name: 'Discard' }))
    expect(option('Names', /^Inherited/)).toBeChecked()
    expect(saveButton()).toBeDisabled()
  })
})

describe('team policy form', () => {
  const stored = teamResponse({
    configured: true,
    version: 3,
    revision: 'p.3',
    policy: { rules: { names: true }, always_mask: [{ term: 'Falcon', type: 'CUSTOM' }], ner: { min_score: 0.4 } },
  })

  it('offers no way to turn things off and keeps stored protection for a team admin', async () => {
    stubFetch({ teamRole: 'team_admin', policy: stored })
    renderAt('/teams/t1/privacy')
    await loaded()

    expect(within(field('Checksums')).queryByRole('radio', { name: 'Off' })).not.toBeInTheDocument()
    expect(option('Names', /^Inherited/)).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Remove Falcon' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Remove team policy' })).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Word to never mask')).not.toBeInTheDocument()
    expect(option('Context rule', /^On$/)).toBeDisabled()

    const min = screen.getByLabelText('Minimum confidence (min_score)')
    await userEvent.clear(min)
    await userEvent.type(min, '0.45')
    expect(screen.getByText('Only an organization admin can raise this above 0.4.')).toBeInTheDocument()
    expect(saveButton()).toBeDisabled()
    await userEvent.clear(min)
    await userEvent.type(min, '0.3')
    await userEvent.click(saveButton())
    await waitFor(() =>
      expect(putBody()).toEqual({
        rules: { names: true },
        always_mask: [{ term: 'Falcon', type: 'CUSTOM' }],
        ner: { min_score: 0.3 },
      }),
    )
  })

  it('lets an org admin loosen and remove the team policy after confirming', async () => {
    stubFetch({ role: 'org_admin', policy: stored })
    renderAt('/teams/t1/privacy')
    await loaded()
    expect(option('Names', /^Inherited/)).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Remove Falcon' })).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: 'Remove team policy' }))
    expect(requests.some((r) => r.method === 'DELETE')).toBe(false)
    await userEvent.click(screen.getByRole('button', { name: 'Remove policy' }))

    await waitFor(() => expect(sent('DELETE')).toEqual(['"p.3"']))
    await waitFor(() =>
      expect(screen.queryByRole('button', { name: 'Remove Falcon' })).not.toBeInTheDocument(),
    )
  })

  it('does not bring the removal confirmation back after a license lapse', async () => {
    stubFetch({ role: 'org_admin', policy: stored })
    renderAt('/teams/t1/privacy')
    await loaded()
    await userEvent.click(screen.getByRole('button', { name: 'Remove team policy' }))

    await setLicensed(false)
    expect(await screen.findByText('This policy stays in force')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await setLicensed(true)
    await loaded()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('reloads instead of removing when the policy changed meanwhile', async () => {
    stubFetch({
      role: 'org_admin',
      policy: stored,
      del: () => ({ status: 409, body: { error: { code: 'pii_policy_conflict', message: 'changed' } } }),
    })
    renderAt('/teams/t1/privacy')
    await loaded()
    await userEvent.click(screen.getByRole('button', { name: 'Remove team policy' }))
    current = { ...current, version: 4, revision: 'p.4', policy: { rules: { names: true, checksums: true } } }
    await userEvent.click(screen.getByRole('button', { name: 'Remove policy' }))

    expect(await screen.findByText(/The team policy was not removed/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Dismiss notification' })).not.toBeInTheDocument()
    await waitFor(() => expect(option('Checksums', /^On$/)).toBeChecked())
    expect(screen.getByText(/Changed by someone else: Checksums/)).toBeInTheDocument()
  })

  it('accepts an unchanged team value that the organization has overtaken', async () => {
    const policy = teamResponse({
      configured: true,
      version: 1,
      revision: 'p.1',
      policy: { ner: { min_score: 0.7 } },
      inherited: view({ ner: { min_score: 0.4, common_word_min_score: 0.9, context_rule: true } }),
    })
    stubFetch({ teamRole: 'team_admin', policy })
    renderAt('/teams/t1/privacy')
    await loaded()
    expect(screen.getByText(/The stricter organization value 0.4 applies/)).toBeInTheDocument()
    await userEvent.click(option('Names', /^On$/))
    await userEvent.click(saveButton())
    await waitFor(() => expect(putBody()).toEqual({ rules: { names: true }, ner: { min_score: 0.7 } }))
  })

  it('lets a team admin remove their own unsaved terms only', async () => {
    stubFetch({ teamRole: 'team_admin', policy: stored })
    renderAt('/teams/t1/privacy')
    await loaded()
    await userEvent.type(screen.getByLabelText('Term to always mask'), 'Kestrel{Enter}')
    expect(screen.getByRole('button', { name: 'Remove Kestrel' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Remove Falcon' })).not.toBeInTheDocument()
  })

  it('marks fields set by the organization', async () => {
    const policy = teamResponse({
      inherited: view({ enabled: true }),
      locked_by: { enabled: 'org', never_mask: 'org', 'ner.context_rule': 'org' },
    })
    stubFetch({ teamRole: 'team_admin', policy })
    renderAt('/teams/t1/privacy')
    await loaded()
    expect(option('PII filter', /^On$/)).toBeDisabled()
    expect(within(field('PII filter')).getByText('Set by organization')).toBeInTheDocument()
  })
})

describe('read-only and unlicensed views', () => {
  it('shows a member the effective policy without forbidden requests', async () => {
    stubFetch({ policy: teamResponse({ effective: view({ enabled: true, always_mask_count: 4 }) }) })
    renderAt('/teams/t1/privacy')
    expect(await screen.findByText('Effective settings')).toBeInTheDocument()
    expect(screen.getByText('4')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Save policy' })).not.toBeInTheDocument()
    expect(requests.filter((r) => r.url.includes('pii')).map((r) => r.url)).toEqual([
      '/api/v1/teams/t1/pii-policy/effective',
    ])
  })

  it('keeps the upgrade prompt and the effective settings when nothing is stored', async () => {
    stubFetch({ role: 'org_admin', licensed: false })
    renderAt('/org/privacy')
    expect(await screen.findByText(UPGRADE)).toBeInTheDocument()
    expect(screen.getByText('Effective settings')).toBeInTheDocument()
    expect(screen.queryByText('This policy stays in force')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Remove|Save/ })).not.toBeInTheDocument()
  })
})

const storedOrg = response({
  configured: true,
  version: 2,
  revision: 'p.2',
  policy: { enabled: true, always_mask: [{ term: 'Falcon', type: 'CUSTOM' }], never_mask: ['Sir'] },
  effective: view({ enabled: true, always_mask_count: 1, never_mask_count: 1 }),
})

async function confirmRemoval(button: string) {
  await userEvent.click(await screen.findByRole('button', { name: button }))
  expect(requests.some((r) => r.method === 'DELETE')).toBe(false)
  const dialog = screen.getByRole('dialog')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Remove policy' }))
}

describe('a stored policy without a license', () => {
  it('is shown read-only and can be removed by an org admin', async () => {
    stubFetch({ role: 'org_admin', licensed: false, policy: storedOrg })
    renderAt('/org/privacy')
    expect(await screen.findByText('This policy stays in force')).toBeInTheDocument()
    expect(screen.getByText('It can be removed. Changing it needs a Pro license.')).toBeInTheDocument()
    expect(screen.getByText('Falcon')).toBeInTheDocument()
    expect(screen.getByText('Sir')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Remove Falcon' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Save policy' })).not.toBeInTheDocument()
    expect(screen.queryByRole('radio')).not.toBeInTheDocument()
    expect(screen.queryByText(UPGRADE)).not.toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: 'Remove organization policy' }))
    expect(screen.getByRole('dialog')).toHaveTextContent(
      'The organization then follows the global configuration. Team policies stay in place. Its always-mask terms are no longer masked. Creating a new policy needs a Pro license.',
    )
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove policy' }))

    expect(await screen.findByText('Organization policy removed')).toBeInTheDocument()
    expect(sent('DELETE')).toEqual(['"p.2"'])
    expect(screen.getByText(UPGRADE)).toBeInTheDocument()
    expect(screen.queryByText('This policy stays in force')).not.toBeInTheDocument()
  })

  it('offers a team admin no removal', async () => {
    stubFetch({ teamRole: 'team_admin', licensed: false, policy: teamResponse({ configured: true, version: 1 }) })
    renderAt('/teams/t1/privacy')
    expect(await screen.findByText(/Only an organization admin can remove it/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Remove/ })).not.toBeInTheDocument()
  })

  it('says when the policy changed before it could be removed', async () => {
    stubFetch({
      role: 'org_admin',
      licensed: false,
      policy: storedOrg,
      del: () => ({ status: 409, body: { error: { code: 'pii_policy_conflict', message: 'changed' } } }),
    })
    renderAt('/org/privacy')
    await confirmRemoval('Remove organization policy')
    expect(await screen.findByText(/The organization policy was not removed/)).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('drops the held edits when the policy is removed, and says so first', async () => {
    stubFetch({ role: 'org_admin', policy: storedOrg })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    await setLicensed(false)
    await screen.findByText('This policy stays in force')
    await userEvent.click(screen.getByRole('button', { name: 'Remove organization policy' }))
    expect(screen.getByRole('dialog')).toHaveTextContent('Unsaved changes are discarded.')
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove policy' }))
    await screen.findByText('Organization policy removed')

    await setLicensed(true)
    await loaded()
    expect(option('Names', /^Inherited/)).toBeChecked()
    expect(screen.queryByText('Someone else saved this policy')).not.toBeInTheDocument()
    expect(unload()).toBe(false)
  })
})

it('lets an org admin remove the organization policy with a license', async () => {
  stubFetch({ role: 'org_admin', policy: storedOrg })
  renderAt('/org/privacy')
  await loaded()
  await confirmRemoval('Remove organization policy')
  expect(await screen.findByText('Organization policy removed')).toBeInTheDocument()
  await waitFor(() => expect(screen.queryByRole('button', { name: 'Remove Falcon' })).not.toBeInTheDocument())
  expect(screen.queryByRole('button', { name: 'Remove organization policy' })).not.toBeInTheDocument()
})

describe('an unreadable policy', () => {
  const broken = response({ configured: true, version: 3, revision: 'p.3', unreadable: true })
  const brokenTeam = teamResponse({ org_id: 'org-1', configured: true, version: 3, revision: 'p.3', unreadable: true })
  const refused = /need protection by the PII filter are being refused/

  it('shows the error without a form, and can be replaced', async () => {
    stubFetch({
      role: 'org_admin',
      policy: broken,
      put: () => {
        current = { ...current, unreadable: false, version: 4, revision: 'p.4', policy: requests.at(-1)!.body! }
        return { status: 200, body: current }
      },
    })
    renderAt('/org/privacy')
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('The stored organization policy cannot be read')
    expect(alert).toHaveTextContent(refused)
    expect(alert).toHaveTextContent('Replace it with a new policy, or remove it.')
    expect(screen.queryByRole('radio')).not.toBeInTheDocument()
    expect(screen.queryByText('Effective settings')).not.toBeInTheDocument()

    await userEvent.click(await screen.findByRole('button', { name: 'Write a new policy' }))
    expect(screen.getByText(/does not show the stored settings/)).toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: 'Remove organization policy' })).toHaveLength(1)
    await userEvent.click(option('PII filter', /^On$/))
    await userEvent.click(saveButton())

    expect(await screen.findByText('Privacy policy saved')).toBeInTheDocument()
    expect(sent('PUT')).toEqual(['"p.3"'])
    expect(screen.queryByText(refused)).not.toBeInTheDocument()
    expect(option('PII filter', /^On$/)).toBeChecked()
    expect(screen.queryByText(/does not show the stored settings/)).not.toBeInTheDocument()
  })

  it('can be removed with a license', async () => {
    stubFetch({
      role: 'org_admin',
      policy: broken,
      del: () => {
        current = response()
        return { status: 204, body: undefined }
      },
    })
    renderAt('/org/privacy')
    await confirmRemoval('Remove organization policy')
    expect(await screen.findByText('Organization policy removed')).toBeInTheDocument()
    expect(screen.queryByText(refused)).not.toBeInTheDocument()
    await loaded()
  })

  it('can only be removed without a license', async () => {
    stubFetch({ role: 'org_admin', licensed: false, policy: broken })
    renderAt('/org/privacy')
    expect(await screen.findByRole('button', { name: 'Remove organization policy' })).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('It can be removed. Writing a new policy needs a Pro license.')
    expect(screen.queryByRole('button', { name: 'Write a new policy' })).not.toBeInTheDocument()
    expect(screen.queryByText('This policy stays in force')).not.toBeInTheDocument()
    expect(screen.queryByText('Effective settings')).not.toBeInTheDocument()
  })

  it('of a team leaves a team admin without actions', async () => {
    stubFetch({ teamRole: 'team_admin', policy: brokenTeam })
    renderAt('/teams/t1/privacy')
    expect(await screen.findByText('The stored team policy cannot be read')).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('Ask an organization admin to replace or remove it.')
    expect(screen.queryByRole('button', { name: /Remove|Write|Save/ })).not.toBeInTheDocument()
  })

  it('of a team can be replaced or removed by an org admin', async () => {
    stubFetch({ role: 'org_admin', policy: brokenTeam })
    renderAt('/teams/t1/privacy')
    expect(await screen.findByRole('button', { name: 'Write a new policy' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Remove team policy' })).toBeInTheDocument()
  })

  it('of the organization is named on the team page, where the team policy can still be removed', async () => {
    stubFetch({
      role: 'org_admin',
      policy: brokenTeam,
      del: () => {
        current = { ...current, configured: false, version: 0, revision: 'none', policy: {} }
        return { status: 204, body: undefined }
      },
    })
    orgUnreadable = true
    renderAt('/teams/t1/privacy')
    expect(await screen.findByText('The stored organization policy cannot be read')).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('in the Privacy tab of the organization')

    await userEvent.click(await screen.findByRole('button', { name: 'Remove team policy' }))
    expect(screen.queryByRole('button', { name: /Write|Save/ })).not.toBeInTheDocument()
    expect(screen.getByRole('dialog')).toHaveTextContent('The organization policy still has to be replaced or removed.')
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove policy' }))

    expect(await screen.findByText('Team policy removed')).toBeInTheDocument()
    expect(sent('DELETE')).toEqual(['"p.3"'])
    expect(screen.queryByRole('button', { name: 'Remove team policy' })).not.toBeInTheDocument()
  })

  it.each([
    ['org_admin', false],
    ['member', true],
  ])('of the organization offers no removal (%s, team policy: %s)', async (role, configured) => {
    stubFetch({ role, teamRole: 'team_admin', policy: { ...brokenTeam, configured } })
    orgUnreadable = true
    renderAt('/teams/t1/privacy')
    expect(await screen.findByText('The stored organization policy cannot be read')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Remove|Write|Save/ })).not.toBeInTheDocument()
  })

  it('of the organization refuses a team save and keeps the edits', async () => {
    stubFetch({
      teamRole: 'team_admin',
      policy: teamResponse(),
      put: () => {
        current = { ...current, unreadable: true }
        orgUnreadable = true
        return { status: 409, body: { error: { code: 'pii_policy_org_unreadable', message: 'no' } } }
      },
    })
    renderAt('/teams/t1/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    await userEvent.click(saveButton())

    expect(await screen.findByText(/The policy was not saved: the organization policy cannot be read/)).toBeInTheDocument()
    expect(await screen.findByText('The stored organization policy cannot be read')).toBeInTheDocument()
    expect(screen.queryByText('Someone else saved this policy')).not.toBeInTheDocument()
    expect(await screen.findByText(BLOCKED)).toBeInTheDocument()
    expect(option('Names', /^On$/)).toBeChecked()
    expect(saveButton()).toBeDisabled()

    current = { ...current, unreadable: false }
    orgUnreadable = false
    await act(() => client.invalidateQueries({ queryKey: ['pii-policy'] }))
    await waitFor(() => expect(saveButton()).toBeEnabled())
    expect(screen.queryByText(BLOCKED)).not.toBeInTheDocument()
    expect(option('Names', /^On$/)).toBeChecked()
    expect(screen.getByText('Unsaved changes')).toBeInTheDocument()
  })

  it('is announced to a member without effective values', async () => {
    stubFetch({ policy: brokenTeam })
    renderAt('/teams/t1/privacy')
    expect(await screen.findByRole('alert')).toHaveTextContent(refused)
    expect(screen.queryByText('Effective settings')).not.toBeInTheDocument()
  })
})

describe('settings that are not in force yet', () => {
  const notice = 'The stored settings are not in force on this instance yet'
  const toast = 'Change saved, but not in force yet'

  afterEach(() => {
    vi.useRealTimers()
  })

  const policyReads = () => requests.filter((r) => r.method === 'GET' && r.url.endsWith('/pii-policy')).length
  const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))

  it('are said on a plain visit and asked for again only until they apply', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    stubFetch({ role: 'org_admin', policy: response({ active: false }) })
    renderAt('/org/privacy')
    expect(await screen.findByText(notice)).toBeInTheDocument()
    expect(screen.queryByText(toast)).not.toBeInTheDocument()

    await pass(10_000)
    expect(policyReads()).toBe(2)
    current = { ...current, active: true }
    await pass(10_000)
    await waitFor(() => expect(screen.queryByText(notice)).not.toBeInTheDocument())
    await pass(60_000)
    expect(policyReads()).toBe(3)
  })

  it('are said to a member', async () => {
    stubFetch({ policy: teamResponse({ active: false }) })
    renderAt('/teams/t1/privacy')
    expect(await screen.findByText(notice)).toBeInTheDocument()
  })

  it('follow a 202 save with the message that it is saved', async () => {
    stubFetch({
      role: 'org_admin',
      put: () => {
        current = { ...current, active: false, configured: true, version: 1, revision: 'p.1', policy: requests.at(-1)!.body! }
        return { status: 202, body: current }
      },
    })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(option('Names', /^On$/))
    await userEvent.click(saveButton())

    expect(await screen.findByText(toast)).toBeInTheDocument()
    expect(screen.getByText(notice)).toBeInTheDocument()
    expect(screen.queryByText('Privacy policy saved')).not.toBeInTheDocument()
    expect(option('Names', /^On$/)).toBeChecked()
  })

  it.each([true, false])('follow a 202 removal (licensed: %s)', async (hasLicense) => {
    stubFetch({
      role: 'org_admin',
      licensed: hasLicense,
      policy: storedOrg,
      del: () => {
        current = response({ active: false })
        return { status: 202, body: undefined }
      },
    })
    renderAt('/org/privacy')
    await confirmRemoval('Remove organization policy')
    expect(await screen.findByText(toast)).toBeInTheDocument()
    expect(screen.getByText(notice)).toBeInTheDocument()
    expect(screen.queryByText('Organization policy removed')).not.toBeInTheDocument()
  })
})

const BLOCKED = 'Cannot be saved while the organization policy cannot be read. Your changes are kept.'

const refetchPolicies = () => act(() => client.invalidateQueries({ queryKey: ['pii-policy'] }))

describe('reload and keep my changes', () => {
  it('keeps a term of the other writer that only looks like the removed one', async () => {
    const mine = { term: 'A B', type: 'NAME' as const }
    const theirs = { term: 'A\ufeffB', type: 'NAME' as const }
    const policy = response({ configured: true, version: 1, revision: 'p.1', policy: { always_mask: [mine] } })
    stubFetch({ role: 'org_admin', policy })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(screen.getByRole('button', { name: 'Remove A B' }))
    await otherWriter({ always_mask: [mine, theirs] }, 2)
    await userEvent.click(await screen.findByRole('button', { name: 'Reload and keep my changes' }))
    await userEvent.click(saveButton())

    await waitFor(() => expect(putBody()).toEqual({ always_mask: [theirs] }))
  })
})

describe('removing what was confirmed', () => {
  it('does not delete a policy that arrived while the confirmation was open', async () => {
    stubFetch({ role: 'org_admin', policy: storedOrg })
    renderAt('/org/privacy')
    await loaded()
    await userEvent.click(screen.getByRole('button', { name: 'Remove organization policy' }))
    await otherWriter({ rules: { names: true } }, 7)
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove policy' }))

    expect(await screen.findByText(/The organization policy was not removed/)).toBeInTheDocument()
    expect(sent('DELETE')).toEqual(['"p.2"'])
    expect(current.configured).toBe(true)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    await confirmRemovalAgain('Remove organization policy')
    expect(await screen.findByText('Organization policy removed')).toBeInTheDocument()
    expect(sent('DELETE')).toEqual(['"p.2"', '"p.7"'])
  })
})

async function confirmRemovalAgain(button: string) {
  await userEvent.click(screen.getByRole('button', { name: button }))
  await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove policy' }))
}

describe('a removal whose reload fails', () => {
  const removedButUnread = 'The policy was removed, but the current state could not be loaded.'

  it.each([true, false])('shows no old policy and offers a retry (licensed: %s)', async (hasLicense) => {
    stubFetch({
      role: 'org_admin',
      licensed: hasLicense,
      policy: storedOrg,
      del: () => {
        current = response()
        failing = 'policy'
        return { status: 204, body: undefined }
      },
    })
    renderAt('/org/privacy')
    await confirmRemoval('Remove organization policy')

    expect(await screen.findByText(removedButUnread)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Remove|Save/ })).not.toBeInTheDocument()
    expect(screen.queryByText('Falcon')).not.toBeInTheDocument()
    expect(screen.queryByText('Effective settings')).not.toBeInTheDocument()
    expect(screen.queryByText('This policy stays in force')).not.toBeInTheDocument()

    failing = undefined
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(screen.queryByText(removedButUnread)).not.toBeInTheDocument())
    if (hasLicense) await loaded()
    else expect(screen.getByText(UPGRADE)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Remove/ })).not.toBeInTheDocument()
  })
})

describe('a removed policy', () => {
  it.each([true, false])('does not come back from the cache on the next visit (licensed: %s)', async (hasLicense) => {
    stubFetch({
      role: 'org_admin',
      licensed: hasLicense,
      policy: storedOrg,
      del: () => {
        current = response()
        failing = 'policy'
        return { status: 204, body: undefined }
      },
    })
    const first = renderAt('/org/privacy')
    await confirmRemoval('Remove organization policy')
    await screen.findByText('The policy was removed, but the current state could not be loaded.')
    first.unmount()

    renderAt('/org/privacy', client)
    expect(await screen.findByText('Failed to load the privacy policy.')).toBeInTheDocument()
    expect(screen.queryByText('Falcon')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Remove|Save/ })).not.toBeInTheDocument()
  })
})

describe('writing a new policy', () => {
  it('starts empty although the policy became unreadable at the same revision', async () => {
    stubFetch({ role: 'org_admin', policy: storedOrg })
    renderAt('/org/privacy')
    await loaded()
    expect(screen.getByRole('button', { name: 'Remove Falcon' })).toBeInTheDocument()
    current = { ...current, unreadable: true, policy: {} }
    await refetchPolicies()
    await userEvent.click(await screen.findByRole('button', { name: 'Write a new policy' }))

    expect(screen.queryByText('Falcon')).not.toBeInTheDocument()
    expect(screen.queryByText('Sir')).not.toBeInTheDocument()
    expect(option('PII filter', /^Inherited/)).toBeChecked()
    expect(saveButton()).toBeDisabled()
  })

  it('of a team cannot be saved once the organization policy is unreadable too', async () => {
    const broken = teamResponse({ configured: true, version: 3, revision: 'p.3', unreadable: true })
    stubFetch({ role: 'org_admin', policy: broken })
    renderAt('/teams/t1/privacy')
    await userEvent.click(await screen.findByRole('button', { name: 'Write a new policy' }))
    await userEvent.click(option('Names', /^On$/))
    orgUnreadable = true
    await refetchPolicies()

    expect(await screen.findByText(BLOCKED)).toBeInTheDocument()
    expect(saveButton()).toBeDisabled()
    expect(option('Names', /^On$/)).toBeChecked()
    expect(screen.queryByText(/Saving replaces the stored policy/)).not.toBeInTheDocument()
  })
})

describe('a team save refused while the form replaces an unreadable team policy', () => {
  it('asks the organization again and blocks saving', async () => {
    stubFetch({
      role: 'org_admin',
      policy: teamResponse({ configured: true, version: 3, revision: 'p.3', unreadable: true }),
      put: () => {
        // The organization policy broke since the page looked.
        orgUnreadable = true
        return { status: 409, body: { error: { code: 'pii_policy_org_unreadable', message: 'no' } } }
      },
    })
    renderAt('/teams/t1/privacy')
    await userEvent.click(await screen.findByRole('button', { name: 'Write a new policy' }))
    await userEvent.click(option('Names', /^On$/))
    await userEvent.click(saveButton())

    expect(await screen.findByText(BLOCKED)).toBeInTheDocument()
    expect(saveButton()).toBeDisabled()
    expect(option('Names', /^On$/)).toBeChecked()
  })
})

describe('removing a readable team policy without a license', () => {
  it('says that the organization policy applies afterwards, without asking about it', async () => {
    stubFetch({ role: 'org_admin', licensed: false, policy: teamResponse({ configured: true, version: 1, revision: 'p.1' }) })
    renderAt('/teams/t1/privacy')
    await userEvent.click(await screen.findByRole('button', { name: 'Remove team policy' }))
    expect(screen.getByRole('dialog')).toHaveTextContent(
      'The team then follows the organization policy only. Its always-mask terms are no longer masked. Creating a new policy needs a Pro license.',
    )
    expect(requests.some((r) => r.url.includes('/orgs/'))).toBe(false)
  })
})

describe('the team form while the settings are not in force', () => {
  it.each([true, false])('claims nothing applies only then (in force: %s)', async (active) => {
    const policy = teamResponse({
      active,
      configured: true,
      version: 1,
      revision: 'p.1',
      policy: { ner: { min_score: 0.7 } },
      inherited: view({ never_mask_count: 3, ner: { min_score: 0.4, common_word_min_score: 0.9, context_rule: true } }),
    })
    stubFetch({ teamRole: 'team_admin', policy })
    const { container } = renderAt('/teams/t1/privacy')
    await loaded()
    if (active) {
      expect(screen.getByText(/3 words apply to this team/)).toBeInTheDocument()
      expect(screen.getByText(/The stricter organization value 0.4 applies/)).toBeInTheDocument()
    } else {
      expect(screen.getByText(/The organization sets 3 words for this team/)).toBeInTheDocument()
      expect(screen.getByText(/The organization value 0.4 is stricter than this one/)).toBeInTheDocument()
      expect(container.querySelector('fieldset')!.textContent).not.toMatch(/\bappl(y|ies)\b/)
    }
  })
})

describe('no contradicting statements while not in force', () => {
  const notice = 'The stored settings are not in force on this instance yet'

  it('claims nothing about now for a stored policy without a license', async () => {
    stubFetch({ role: 'org_admin', licensed: false, policy: { ...storedOrg, active: false } })
    renderAt('/org/privacy')
    expect(await screen.findByText('Changing this policy needs a Pro license')).toBeInTheDocument()
    expect(screen.getByText(notice)).toBeInTheDocument()
    expect(screen.queryByText('This policy stays in force')).not.toBeInTheDocument()
    expect(screen.queryByText('What applies to requests right now.')).not.toBeInTheDocument()
    expect(screen.getByText('What applies to requests once the stored settings are in force.')).toBeInTheDocument()
  })

  it('claims nothing about now to a member', async () => {
    stubFetch({ policy: teamResponse({ active: false }) })
    renderAt('/teams/t1/privacy')
    expect(await screen.findByText(notice)).toBeInTheDocument()
    expect(screen.queryByText('What applies to requests right now.')).not.toBeInTheDocument()
  })

  it.each([
    ['admin', { role: 'org_admin' }],
    ['member', {}],
  ])('gives one notice for an unreadable policy that is not loaded yet (%s)', async (_, who) => {
    stubFetch({ ...who, policy: teamResponse({ configured: true, unreadable: true, active: false }) })
    renderAt('/teams/t1/privacy')
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('are refused once this instance has loaded the stored settings')
    expect(alert).not.toHaveTextContent('are being refused')
    expect(screen.queryByText(notice)).not.toBeInTheDocument()
  })
})

describe('the organization lookup of a team page', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  const brokenTeam = teamResponse({ configured: true, version: 3, revision: 'p.3', unreadable: true })

  it('does not stop the removal of the team policy when it fails', async () => {
    stubFetch({ role: 'org_admin', policy: brokenTeam })
    failing = 'lookup'
    renderAt('/teams/t1/privacy')
    await userEvent.click(await screen.findByRole('button', { name: 'Remove team policy' }))
    const dialog = screen.getByRole('dialog')
    expect(dialog).toHaveTextContent('The settings and terms of the team policy are deleted.')
    expect(dialog).not.toHaveTextContent('organization policy still')
    expect(screen.queryByRole('button', { name: 'Write a new policy' })).not.toBeInTheDocument()
    await userEvent.click(within(dialog).getByRole('button', { name: 'Remove policy' }))
    expect(await screen.findByText('Team policy removed')).toBeInTheDocument()
  })

  const loads = (path: string) => requests.filter((r) => r.url.endsWith(path)).length

  it.each([
    ['not in force', false],
    ['in force', true],
  ])('is asked with each load of the team policy and no more (%s)', async (_, active) => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    stubFetch({ role: 'org_admin', policy: { ...brokenTeam, active } })
    renderAt('/teams/t1/privacy')
    await screen.findByRole('button', { name: 'Write a new policy' })
    for (let i = 0; i < 3; i++) await act(() => vi.advanceTimersByTimeAsync(10_000))
    expect(loads('/teams/t1/pii-policy')).toBe(active ? 1 : 4)
    expect(loads('/orgs/org-1/pii-policy/effective')).toBe(loads('/teams/t1/pii-policy'))
  })

  const reloadTeam = () =>
    act(() => client.refetchQueries({ queryKey: ['pii-policy', 'team', 't1'], exact: true }))

  it('is asked again when the team policy is loaded again, so a repair shows', async () => {
    stubFetch({ role: 'org_admin', policy: brokenTeam })
    orgUnreadable = true
    renderAt('/teams/t1/privacy')
    expect(await screen.findByText('The stored organization policy cannot be read')).toBeInTheDocument()

    orgUnreadable = false
    await reloadTeam()
    expect(await screen.findByText('The stored team policy cannot be read')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Write a new policy' })).toBeInTheDocument()
  })

  it('is not believed once it failed', async () => {
    stubFetch({ role: 'org_admin', policy: brokenTeam })
    renderAt('/teams/t1/privacy')
    await screen.findByRole('button', { name: 'Write a new policy' })

    failing = 'lookup'
    await reloadTeam()
    expect(await screen.findByText('A stored policy cannot be read')).toBeInTheDocument()
    expect(screen.queryByText('The stored team policy cannot be read')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Write a new policy' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Remove team policy' })).toBeInTheDocument()
  })
})

describe('sameTerm', () => {
  const name = (term: string) => ({ term, type: 'NAME' as const })

  it.each([
    ['M\u00f6we', 'Mo\u0308we'],
    ['Jane Doe', '  jane \u00a0\t DOE '],
    ['Jane Doe', 'Jane\u2003\nDoe'],
  ])('takes %j and %j for one term', (a, b) => {
    expect(sameTerm(name(a), name(b))).toBe(true)
  })

  it.each([
    ['SAS', '\u017fas'],
    ['\u03a3', '\u03c2'],
    ['STRA\u1e9eE', 'stra\u00dfe'],
    ['A  B', 'a\u0085b'],
  ])('folds %j and %j like the server, for words too', (a, b) => {
    expect(sameTerm(name(a), name(b))).toBe(true)
    expect(sameWord(a, b)).toBe(true)
  })

  it.each([
    ['A B', 'A\ufeffB'],
    ['AB', 'AB\ufeff'],
    ['\u0130', 'i\u0307'],
    ['SS', '\u00df'],
    ['a.c', 'abc'],
  ])('keeps %j and %j apart, for words too', (a, b) => {
    expect(sameTerm(name(a), name(b))).toBe(false)
    expect(sameWord(a, b)).toBe(false)
  })

  it('keeps different words and types apart', () => {
    expect(sameTerm(name('Jane Doe'), name('JaneDoe'))).toBe(false)
    expect(sameTerm(name('Acme'), { term: 'Acme', type: 'ORG' })).toBe(false)
  })
})

describe('statistics', () => {
  it('shows an empty state', async () => {
    stubFetch({ role: 'org_admin' })
    renderAt('/org/privacy?view=statistics')
    expect(await screen.findByText('Nothing was replaced in this period.')).toBeInTheDocument()
    expect(screen.getByText(/never the detected values/)).toBeInTheDocument()
  })

  it('shows the upgrade hint, not a load error, without the license', async () => {
    stubFetch({ role: 'org_admin', licensed: false, policy: storedOrg })
    renderAt('/org/privacy?view=statistics')
    expect(await screen.findByText(UPGRADE)).toBeInTheDocument()
    expect(screen.queryByText('Failed to load statistics.')).not.toBeInTheDocument()
    expect(screen.queryByText('This policy stays in force')).not.toBeInTheDocument()
    expect(requests.some((r) => r.url.includes('/pii/stats'))).toBe(false)
  })

  it('shows the upgrade hint when the server refuses although the license names the feature', async () => {
    stubFetch({
      role: 'org_admin',
      statsReply: () => ({ status: 403, body: { error: { code: 'feature_unavailable', message: 'no' } } }),
    })
    renderAt('/org/privacy?view=statistics')
    expect(await screen.findByText(UPGRADE)).toBeInTheDocument()
    expect(screen.queryByText('Failed to load statistics.')).not.toBeInTheDocument()
  })

  it('shows totals and queries the chosen period', async () => {
    stubFetch({ role: 'org_admin', stats })
    renderAt('/org/privacy?view=statistics')
    expect(await screen.findByText('Values replaced')).toBeInTheDocument()
    expect(screen.getAllByText('Email addresses').length).toBeGreaterThan(0)
    await userEvent.click(screen.getByRole('button', { name: '7d' }))
    await waitFor(() => {
      const last = requests.filter((r) => r.url.includes('group_by=type')).at(-1)!
      const query = new URL(last.url, 'http://x').searchParams
      const days = (Date.parse(query.get('to')!) - Date.parse(query.get('from')!)) / 86_400_000
      expect(days).toBeCloseTo(7)
    })
  })

  it('shows totals without a daily chart for 24h', async () => {
    stubFetch({ role: 'org_admin', stats })
    const { container } = renderAt('/org/privacy?view=statistics')
    await screen.findByText('Values replaced')
    expect(container.querySelector('.recharts-responsive-container')).not.toBeNull()
    await userEvent.click(screen.getByRole('button', { name: '24h' }))
    await screen.findByText('Values replaced')
    expect(container.querySelector('.recharts-responsive-container')).toBeNull()
  })

  it('switches to the unlicensed view when the server says the feature is gone', async () => {
    stubFetch({
      role: 'org_admin',
      statsReply: () => {
        licensed = false
        return { status: 403, body: { error: { code: 'feature_unavailable', message: 'no' } } }
      },
    })
    renderAt('/org/privacy?view=statistics')
    expect(await screen.findByText('This feature requires a Pro or Enterprise license')).toBeInTheDocument()
  })
})

describe('sub-views', () => {
  it('starts on settings and keeps edits across a visit to statistics', async () => {
    stubFetch({ role: 'org_admin' })
    renderAt('/org/privacy')
    await loaded()
    const nav = screen.getByRole('navigation', { name: 'Privacy views' })
    expect(within(nav).getByRole('link', { name: 'Settings' })).toHaveAttribute('aria-current', 'page')
    expect(requests.some((r) => r.url.includes('/pii/stats'))).toBe(false)

    await userEvent.click(option('Names', /^On$/))
    await userEvent.click(within(nav).getByRole('link', { name: 'Statistics' }))
    expect(await screen.findByText('Nothing was replaced in this period.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Save policy' })).not.toBeInTheDocument()
    expect(unload()).toBe(true)

    await userEvent.click(within(nav).getByRole('link', { name: 'Settings' }))
    expect(option('Names', /^On$/)).toBeChecked()
  })

  it('offers a member no switcher', async () => {
    stubFetch({ policy: teamResponse() })
    renderAt('/teams/t1/privacy?view=statistics')
    expect(await screen.findByText('Effective settings')).toBeInTheDocument()
    expect(screen.queryByRole('navigation', { name: 'Privacy views' })).not.toBeInTheDocument()
    expect(requests.some((r) => r.url.includes('/pii/stats'))).toBe(false)
  })

  it('shows the upgrade prompt on the unlicensed statistics view', async () => {
    stubFetch({ role: 'org_admin', licensed: false })
    renderAt('/org/privacy?view=statistics')
    expect(await screen.findByText('This feature requires a Pro or Enterprise license')).toBeInTheDocument()
    expect(screen.queryByText('Effective settings')).not.toBeInTheDocument()
  })
})

describe('rebaseDraft', () => {
  it('keeps my edits and takes their untouched changes', () => {
    const before = draftFromPolicy({ always_mask: [{ term: 'a', type: 'ORG' }, { term: 'b', type: 'ORG' }] })
    const mine = { ...before, alwaysMask: [{ term: 'b', type: 'ORG' as const }, { term: 'c', type: 'ORG' as const }] }
    const theirs = draftFromPolicy({
      enabled: true,
      always_mask: [{ term: 'a', type: 'ORG' }, { term: 'b', type: 'ORG' }, { term: 'd', type: 'ORG' }],
    })
    const merged = rebaseDraft(before, mine, theirs)
    expect(merged.enabled).toBe(true)
    expect(merged.alwaysMask.map((t) => t.term)).toEqual(['b', 'd', 'c'])
  })
})

describe('score formatting', () => {
  const draft = (minScore: string) => ({ ...draftFromPolicy({}), minScore })

  it('treats 0,50 and 0.5 as the same value in a merge', () => {
    const before = draft('0.5')
    const mine = draft('0,50')
    const theirs = draft('0.3')
    expect(rebaseDraft(before, mine, theirs).minScore).toBe('0.3')
    expect(describeChanges(before, mine, theirs).overridden).toEqual([])
  })
})
