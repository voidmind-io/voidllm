import { useCallback, useEffect, useState } from 'react'
import {
  createBrowserRouter,
  createRoutesFromElements,
  Navigate,
  Route,
  RouterProvider,
  useLocation,
  useRouteError,
} from 'react-router-dom'
import { QueryClientProvider } from '@tanstack/react-query'
import { queryClient } from './lib/queryClient'
import { useMe } from './hooks/useMe'
import { isOrgAdmin } from './lib/roles'
import LoginPage from './pages/auth/LoginPage'
import CallbackPage from './pages/auth/CallbackPage'
import AcceptInvitePage from './pages/AcceptInvitePage'
import DashboardPage from './pages/DashboardPage'
import KeysListPage from './pages/keys/KeysListPage'
import KeyCreatePage from './pages/keys/KeyCreatePage'
import KeyPage from './pages/keys/KeyPage'
import TeamsPage from './pages/TeamsPage'
import TeamDetailPage from './pages/TeamDetailPage'
import TeamMembersTab from './pages/TeamMembersTab'
import TeamModelsTab from './pages/TeamModelsTab'
import TeamSettingsTab from './pages/TeamSettingsTab'
import TeamMCPAccessTab from './pages/TeamMCPAccessTab'
import OrganizationPage from './pages/OrganizationPage'
import OrgUsersPage from './pages/OrgUsersPage'
import OrganizationsPage from './pages/OrganizationsPage'
import OrgDetailPage from './pages/OrgDetailPage'
import OrgDetailMembersTab from './pages/OrgDetailMembersTab'
import OrgDetailTeamsTab from './pages/OrgDetailTeamsTab'
import OrgDetailSettingsTab from './pages/OrgDetailSettingsTab'
import OrgDetailSSOTab from './pages/OrgDetailSSOTab'
import OrgDetailAlertsTab from './pages/OrgDetailAlertsTab'
import OrgAlertsTab from './pages/OrgAlertsTab'
import OrgPrivacyTab from './pages/OrgPrivacyTab'
import OrgDetailPrivacyTab from './pages/OrgDetailPrivacyTab'
import TeamPrivacyTab from './pages/TeamPrivacyTab'
import OrgPrivacyReportPage from './pages/OrgPrivacyReportPage'
import OrgDetailPrivacyReportPage from './pages/OrgDetailPrivacyReportPage'
import SSOConfigPage from './pages/SSOConfigPage'
import ServiceAccountsPage from './pages/ServiceAccountsPage'
import ModelsListPage from './pages/models/ModelsListPage'
import ModelCreatePage from './pages/models/ModelCreatePage'
import ModelPage from './pages/models/ModelPage'
import ModelsAccessTab from './pages/ModelsAccessTab'
import MCPAccessTab from './pages/MCPAccessTab'
import SettingsPage from './pages/SettingsPage'
import LicensePage from './pages/LicensePage'
import UsageLayout from './pages/usage/UsageLayout'
import UsageOverviewPage from './pages/usage/UsageOverviewPage'
import LLMUsagePage from './pages/usage/LLMUsagePage'
import MCPUsagePage from './pages/usage/MCPUsagePage'
import CostReportsPage from './pages/CostReportsPage'
import ProfilePage from './pages/ProfilePage'
import AuditLogPage from './pages/AuditLogPage'
import PlaygroundPage from './pages/PlaygroundPage'
import NotFoundPage from './pages/NotFoundPage'
import SystemUsersPage from './pages/SystemUsersPage'
import MCPServersListPage from './pages/mcp/MCPServersListPage'
import MCPServerCreatePage from './pages/mcp/MCPServerCreatePage'
import MCPServerPage from './pages/mcp/MCPServerPage'
import { ToastProvider, useToast } from './hooks/useToast'
import { ThemeProvider } from './lib/theme'
import { ThemeSync } from './hooks/themeSync'
import { Shell } from './components/layout/Shell'
import { SessionScope } from './components/layout/SessionScope'
import { RequireRole } from './components/layout/RequireRole'
import { LOCAL_STORAGE_KEY, SESSION_EXPIRY_KEY } from './lib/constants'
import {
  bindSession,
  clearSession,
  isSessionCurrent,
  onSessionChange,
  sessionToken,
  getSessionExpiryMs,
  isSessionExpired,
  msUntilSessionExpiry,
} from './lib/session'

/** How long before expiry the user is warned. */
const EXPIRY_WARNING_MS = 5 * 60 * 1000
/** Largest delay setTimeout accepts. */
const MAX_TIMEOUT_MS = 2_147_483_647

/** Expiry timestamp the warning toast was already shown for, and that toast's id. */
let warnedExpiry: number | null = null
let warningToastId: string | null = null

function formatMinutes(ms: number): string {
  const minutes = Math.max(1, Math.ceil(ms / 60_000))
  return minutes === 1 ? '1 minute' : `${minutes} minutes`
}

export function RequireAuth() {
  const [expired, setExpired] = useState(() => isSessionExpired())
  const location = useLocation()
  const { toast, dismiss, dismissAll } = useToast()
  const [syncTick, setSyncTick] = useState(0)
  // Counts token changes made by other tabs, to remount the signed-in tree.
  const [sessionNo, setSessionNo] = useState(() => {
    // Signing in elsewhere while this tree was not mounted is a change too.
    if (!isSessionCurrent()) {
      queryClient.clear()
      bindSession()
    }
    return 0
  })
  const token = sessionToken()

  const syncSession = useCallback(() => {
    if (warningToastId !== null) {
      dismiss(warningToastId)
      warningToastId = null
    }
    warnedExpiry = null
    if (!isSessionCurrent()) {
      // Nothing of the previous session may stay cached or on screen.
      dismissAll()
      queryClient.clear()
      bindSession()
      setSessionNo((n) => n + 1)
    }
    if (!sessionToken()) setExpired(true)
    setSyncTick((n) => n + 1)
  }, [dismiss, dismissAll])

  useEffect(() => {
    const onStorage = (e: StorageEvent) => {
      if (e.key !== null && e.key !== LOCAL_STORAGE_KEY && e.key !== SESSION_EXPIRY_KEY) return
      syncSession()
    }
    // Catches a storage event that never arrived, e.g. in a restored page.
    const reconcile = () => {
      if (document.visibilityState !== 'hidden' && !isSessionCurrent()) syncSession()
    }
    window.addEventListener('storage', onStorage)
    window.addEventListener('pageshow', reconcile)
    document.addEventListener('visibilitychange', reconcile)
    const unsubscribe = onSessionChange(syncSession)
    return () => {
      window.removeEventListener('storage', onStorage)
      window.removeEventListener('pageshow', reconcile)
      document.removeEventListener('visibilitychange', reconcile)
      unsubscribe()
    }
  }, [syncSession])

  useEffect(() => {
    if (!token) return
    let timer: number | undefined
    const check = () => {
      if (!isSessionCurrent()) {
        // The stored expiry belongs to another session by now.
        syncSession()
        return
      }
      if (isSessionExpired()) {
        clearSession()
        queryClient.clear()
        setExpired(true)
        return
      }
      const delay = msUntilSessionExpiry()
      if (delay !== null) timer = window.setTimeout(check, delay)
    }
    check()
    return () => window.clearTimeout(timer)
  }, [token, syncTick, syncSession])

  useEffect(() => {
    if (!token) return
    let timer: number | undefined
    const schedule = () => {
      const expiry = getSessionExpiryMs()
      if (expiry === null) return
      const remaining = expiry - Date.now()
      if (remaining <= 0) return
      if (remaining <= EXPIRY_WARNING_MS) {
        if (warnedExpiry === expiry) return
        warnedExpiry = expiry
        if (warningToastId !== null) dismiss(warningToastId)
        warningToastId = toast({
          variant: 'info',
          duration: 0,
          message: `Your session ends in ${formatMinutes(remaining)}. Save your work and sign in again.`,
        })
        return
      }
      timer = window.setTimeout(schedule, Math.min(remaining - EXPIRY_WARNING_MS, MAX_TIMEOUT_MS))
    }
    schedule()
    return () => {
      window.clearTimeout(timer)
      if (warningToastId !== null && (!localStorage.getItem(LOCAL_STORAGE_KEY) || isSessionExpired())) {
        dismiss(warningToastId)
        warningToastId = null
        warnedExpiry = null
      }
    }
  }, [token, toast, dismiss, syncTick])

  if (!token || expired) {
    const next = location.pathname + location.search + location.hash
    const target =
      location.pathname.startsWith('/login') || next === '/'
        ? '/login'
        : `/login?next=${encodeURIComponent(next)}`
    return <Navigate to={target} replace />
  }
  return (
    <SessionScope key={sessionNo}>
      <Shell />
    </SessionScope>
  )
}

/** Sends org admins to the user list and everyone else to the settings tab. */
function OrgIndexRedirect() {
  const { data: me } = useMe()
  if (!me) return null
  return <Navigate to={isOrgAdmin(me) ? 'users' : 'settings'} replace />
}

/**
 * A data router renders its own error screen for errors no page boundary
 * caught. Throwing again keeps the application's behaviour: the page's
 * ErrorBoundary is the only fallback.
 */
function RethrowRouteError(): never {
  throw useRouteError()
}

const routes = createRoutesFromElements(
  <Route errorElement={<RethrowRouteError />}>
    <Route path="/login" element={<LoginPage />} />
    <Route path="/auth/callback" element={<CallbackPage />} />
    <Route path="/invite/:token" element={<AcceptInvitePage />} />
    <Route element={<RequireAuth />}>
      <Route index element={<DashboardPage />} />
      <Route path="playground" element={<PlaygroundPage />} />
      <Route path="keys" element={<KeysListPage />} />
      <Route path="keys/new" element={<KeyCreatePage />} />
      <Route path="keys/:keyId" element={<KeyPage />} />
      <Route path="teams" element={<TeamsPage />} />
      <Route path="teams/:teamId" element={<TeamDetailPage />}>
        <Route index element={<Navigate to="members" replace />} />
        <Route path="members" element={<TeamMembersTab />} />
        <Route path="models" element={<TeamModelsTab />} />
        <Route path="mcp-access" element={<TeamMCPAccessTab />} />
        <Route path="privacy" element={<TeamPrivacyTab />} />
        <Route path="settings" element={<TeamSettingsTab />} />
      </Route>
      <Route path="org" element={<OrganizationPage />}>
        <Route index element={<OrgIndexRedirect />} />
        <Route path="settings" element={<SettingsPage />} />
        <Route path="users" element={<OrgUsersPage />} />
        <Route path="models" element={<ModelsAccessTab />} />
        <Route path="mcp-access" element={<MCPAccessTab />} />
        <Route path="alerts" element={<OrgAlertsTab />} />
        <Route path="privacy" element={<OrgPrivacyTab />} />
      </Route>
      <Route path="org/privacy/report" element={<OrgPrivacyReportPage />} />
      <Route path="service-accounts" element={<ServiceAccountsPage />} />
      <Route
        element={
          <RequireRole
            min="system_admin"
            title="Models"
            description="System model registry"
            deniedMessage="You need system admin permissions to manage models."
          />
        }
      >
        <Route path="models" element={<ModelsListPage />} />
        <Route path="models/new" element={<ModelCreatePage />} />
        <Route path="models/:modelId" element={<ModelPage />} />
      </Route>
      <Route path="usage" element={<UsageLayout />}>
        <Route index element={<UsageOverviewPage />} />
        <Route path="llm" element={<LLMUsagePage />} />
        <Route path="mcp" element={<MCPUsagePage />} />
      </Route>
      <Route path="cost-reports" element={<CostReportsPage />} />
      <Route path="profile" element={<ProfilePage />} />
      <Route path="license" element={<LicensePage />} />
      <Route path="audit-log" element={<AuditLogPage />} />
      <Route path="sso" element={<SSOConfigPage />} />
      <Route path="orgs" element={<OrganizationsPage />} />
      <Route path="orgs/:orgId" element={<OrgDetailPage />}>
        <Route index element={<Navigate to="members" replace />} />
        <Route path="members" element={<OrgDetailMembersTab />} />
        <Route path="teams" element={<OrgDetailTeamsTab />} />
        <Route path="settings" element={<OrgDetailSettingsTab />} />
        <Route path="sso" element={<OrgDetailSSOTab />} />
        <Route path="alerts" element={<OrgDetailAlertsTab />} />
        <Route path="privacy" element={<OrgDetailPrivacyTab />} />
      </Route>
      <Route path="orgs/:orgId/privacy/report" element={<OrgDetailPrivacyReportPage />} />
      <Route path="users" element={<SystemUsersPage />} />
      <Route path="mcp-servers" element={<MCPServersListPage />} />
      <Route path="mcp-servers/new" element={<MCPServerCreatePage />} />
      <Route path="mcp-servers/:serverId" element={<MCPServerPage />} />
      <Route path="*" element={<NotFoundPage />} />
    </Route>
  </Route>,
)

// Created once: a router listens to the history for as long as the page lives.
const router = createBrowserRouter(routes)

export default function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <ThemeProvider>
        <ThemeSync />
        <ToastProvider>
          <RouterProvider router={router} />
        </ToastProvider>
      </ThemeProvider>
    </QueryClientProvider>
  )
}
