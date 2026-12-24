import { act, render, screen } from '@testing-library/react'
import { StrictMode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { LOCAL_STORAGE_KEY } from './lib/constants'
import type { queryClient as appQueryClient } from './lib/queryClient'

const { page, layout, broken } = vi.hoisted(() => {
  const broken = new Set<string>()
  return {
    broken,
    page: (name: string) => ({
      default: () => {
        if (broken.has(name)) throw new Error(`${name} failed`)
        return <div>[{name}]</div>
      },
    }),
    layout: async (name: string) => {
      const { Outlet } = await import('react-router-dom')
      return {
        default: () => (
          <div>
            [{name}]
            <Outlet />
          </div>
        ),
      }
    },
  }
})

vi.mock('./pages/auth/LoginPage', () => page('login'))
vi.mock('./pages/auth/CallbackPage', () => page('callback'))
vi.mock('./pages/AcceptInvitePage', () => page('invite'))
vi.mock('./pages/DashboardPage', () => page('dashboard'))
vi.mock('./pages/PlaygroundPage', () => page('playground'))
vi.mock('./pages/keys/KeysListPage', () => page('keys'))
vi.mock('./pages/keys/KeyCreatePage', () => page('key-create'))
vi.mock('./pages/keys/KeyPage', () => page('key'))
vi.mock('./pages/TeamsPage', () => page('teams'))
vi.mock('./pages/TeamMembersTab', () => page('team-members'))
vi.mock('./pages/TeamModelsTab', () => page('team-models'))
vi.mock('./pages/TeamMCPAccessTab', () => page('team-mcp'))
vi.mock('./pages/TeamPrivacyTab', () => page('team-privacy'))
vi.mock('./pages/TeamSettingsTab', () => page('team-settings'))
vi.mock('./pages/SettingsPage', () => page('org-settings'))
vi.mock('./pages/OrgUsersPage', () => page('org-users'))
vi.mock('./pages/ModelsAccessTab', () => page('org-models'))
vi.mock('./pages/MCPAccessTab', () => page('org-mcp'))
vi.mock('./pages/OrgAlertsTab', () => page('org-alerts'))
vi.mock('./pages/OrgPrivacyTab', () => page('org-privacy'))
vi.mock('./pages/OrgPrivacyReportPage', () => page('org-report'))
vi.mock('./pages/ServiceAccountsPage', () => page('service-accounts'))
vi.mock('./pages/models/ModelsListPage', () => page('models'))
vi.mock('./pages/models/ModelCreatePage', () => page('model-create'))
vi.mock('./pages/models/ModelPage', () => page('model'))
vi.mock('./pages/usage/UsageOverviewPage', () => page('usage-overview'))
vi.mock('./pages/usage/LLMUsagePage', () => page('usage-llm'))
vi.mock('./pages/usage/MCPUsagePage', () => page('usage-mcp'))
vi.mock('./pages/CostReportsPage', () => page('cost-reports'))
vi.mock('./pages/ProfilePage', () => page('profile'))
vi.mock('./pages/LicensePage', () => page('license'))
vi.mock('./pages/AuditLogPage', () => page('audit-log'))
vi.mock('./pages/SSOConfigPage', () => page('sso'))
vi.mock('./pages/OrganizationsPage', () => page('orgs'))
vi.mock('./pages/OrgDetailMembersTab', () => page('orgd-members'))
vi.mock('./pages/OrgDetailTeamsTab', () => page('orgd-teams'))
vi.mock('./pages/OrgDetailSettingsTab', () => page('orgd-settings'))
vi.mock('./pages/OrgDetailSSOTab', () => page('orgd-sso'))
vi.mock('./pages/OrgDetailAlertsTab', () => page('orgd-alerts'))
vi.mock('./pages/OrgDetailPrivacyTab', () => page('orgd-privacy'))
vi.mock('./pages/OrgDetailPrivacyReportPage', () => page('orgd-report'))
vi.mock('./pages/SystemUsersPage', () => page('users'))
vi.mock('./pages/mcp/MCPServersListPage', () => page('mcp-servers'))
vi.mock('./pages/mcp/MCPServerCreatePage', () => page('mcp-server-create'))
vi.mock('./pages/mcp/MCPServerPage', () => page('mcp-server'))
vi.mock('./pages/NotFoundPage', () => page('not-found'))
vi.mock('./pages/TeamDetailPage', () => layout('team-layout'))
vi.mock('./pages/OrganizationPage', () => layout('org-layout'))
vi.mock('./pages/OrgDetailPage', () => layout('orgd-layout'))
vi.mock('./pages/usage/UsageLayout', () => layout('usage-layout'))
vi.mock('./components/layout/Sidebar', () => ({ Sidebar: () => null }))

/** The route table: address, what renders (outermost first), address afterwards. */
const ROUTES: [string, string, string?][] = [
  ['/', '[dashboard]'],
  ['/login', '[login]'],
  ['/login?next=%2Fkeys#x', '[login]'],
  ['/auth/callback?code=1#token=2', '[callback]'],
  ['/invite/abc', '[invite]'],
  ['/playground', '[playground]'],
  ['/keys?a=1#sec', '[keys]'],
  ['/keys/new', '[key-create]'],
  ['/keys/k1', '[key]'],
  ['/teams', '[teams]'],
  ['/teams/t1', '[team-layout][team-members]', '/teams/t1/members'],
  ['/teams/t1/members', '[team-layout][team-members]'],
  ['/teams/t1/models', '[team-layout][team-models]'],
  ['/teams/t1/mcp-access', '[team-layout][team-mcp]'],
  ['/teams/t1/privacy', '[team-layout][team-privacy]'],
  ['/teams/t1/settings', '[team-layout][team-settings]'],
  ['/org', '[org-layout][org-users]', '/org/users'],
  ['/org/settings', '[org-layout][org-settings]'],
  ['/org/users', '[org-layout][org-users]'],
  ['/org/models', '[org-layout][org-models]'],
  ['/org/mcp-access', '[org-layout][org-mcp]'],
  ['/org/alerts', '[org-layout][org-alerts]'],
  ['/org/privacy', '[org-layout][org-privacy]'],
  ['/org/privacy/report?range=30d', '[org-report]'],
  ['/service-accounts', '[service-accounts]'],
  ['/models', '[models]'],
  ['/models/new', '[model-create]'],
  ['/models/m1', '[model]'],
  ['/usage', '[usage-layout][usage-overview]'],
  ['/usage/llm', '[usage-layout][usage-llm]'],
  ['/usage/mcp', '[usage-layout][usage-mcp]'],
  ['/cost-reports', '[cost-reports]'],
  ['/profile', '[profile]'],
  ['/license', '[license]'],
  ['/audit-log', '[audit-log]'],
  ['/sso', '[sso]'],
  ['/orgs', '[orgs]'],
  ['/orgs/o1', '[orgd-layout][orgd-members]', '/orgs/o1/members'],
  ['/orgs/o1/members', '[orgd-layout][orgd-members]'],
  ['/orgs/o1/teams', '[orgd-layout][orgd-teams]'],
  ['/orgs/o1/settings', '[orgd-layout][orgd-settings]'],
  ['/orgs/o1/sso', '[orgd-layout][orgd-sso]'],
  ['/orgs/o1/alerts', '[orgd-layout][orgd-alerts]'],
  ['/orgs/o1/privacy', '[orgd-layout][orgd-privacy]'],
  ['/orgs/o1/privacy/report', '[orgd-report]'],
  ['/users', '[users]'],
  ['/mcp-servers?oauth=success', '[mcp-servers]'],
  ['/mcp-servers/new', '[mcp-server-create]'],
  ['/mcp-servers/s1#tools', '[mcp-server]'],
  ['/nope', '[not-found]'],
]

const PUBLIC = ['/login', '/auth/callback', '/invite/']

const address = () => window.location.pathname + window.location.search + window.location.hash
const rendered = () => (document.body.textContent?.match(/\[[a-z-]+\]/g) ?? []).join('')

let queryClient: typeof appQueryClient

/** Loads the application anew, as its router is created once per page load. */
async function open(path: string) {
  window.history.replaceState(null, '', path)
  vi.resetModules()
  const { default: App } = await import('./App')
  ;({ queryClient } = await import('./lib/queryClient'))
  queryClient.setQueryData(['me'], { id: 'u1', role: 'system_admin', is_system_admin: true })
  return render(
    <StrictMode>
      <App />
    </StrictMode>,
  )
}

beforeEach(() => {
  localStorage.setItem(LOCAL_STORAGE_KEY, 'vl_sk_x')
})

afterEach(() => {
  vi.restoreAllMocks()
  broken.clear()
  localStorage.clear()
  queryClient.clear()
})

describe('App routes', () => {
  it.each(ROUTES)('%s', async (path, expected, after) => {
    await open(path)
    await act(async () => {})
    expect(rendered()).toBe(expected)
    expect(address()).toBe(after ?? path)
  })

  it.each(ROUTES.filter(([path]) => !PUBLIC.some((p) => path.startsWith(p))))(
    '%s needs a session',
    async (path) => {
      localStorage.clear()
      await open(path)
      await act(async () => {})
      expect(rendered()).toBe('[login]')
      expect(address()).toBe(path === '/' ? '/login' : `/login?next=${encodeURIComponent(path)}`)
    },
  )

  it('shows the page error fallback for a failing page', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    broken.add('keys')
    await open('/keys')
    await act(async () => {})
    expect(screen.getByRole('alert')).toHaveTextContent('Something went wrong')
  })

  it('renders no router error screen for a failing public page', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const uncaught = vi.fn((event: ErrorEvent) => event.preventDefault())
    window.addEventListener('error', uncaught)
    broken.add('login')
    try {
      await expect(open('/login')).rejects.toThrow('login failed')
    } finally {
      window.removeEventListener('error', uncaught)
    }
    expect(document.body.textContent).toBe('')
  })
})
