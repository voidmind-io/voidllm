// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useState } from 'react'
import { shortenId } from '../lib/utils'
import { PageHeader } from '../components/ui/PageHeader'
import { Table } from '../components/ui/Table'
import type { Column } from '../components/ui/Table'
import { Badge, type BadgeProps } from '../components/ui/Badge'
import { Button } from '../components/ui/Button'
import { Select } from '../components/ui/Select'
import { StatCard } from '../components/ui/StatCard'
import { TimeAgo } from '../components/ui/TimeAgo'
import { AdminOnlyNotice } from '../components/ui/AdminOnlyNotice'
import { Banner } from '../components/ui/Banner'
import { UpgradePrompt } from '../components/ui/UpgradePrompt'
import { PIIPolicyChangeDetails } from '../components/features/audit/PIIPolicyChangeDetails'
import { LoadError } from '../components/features/privacy/LoadError'
import { isOrgAdmin } from '../lib/roles'
import { useMe } from '../hooks/useMe'
import { useLicense } from '../hooks/useLicense'
import { useAuditLog } from '../hooks/useAuditLog'
import type { AuditEvent, AuditWindow } from '../hooks/useAuditLog'

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

const TIME_RANGES = ['24h', '7d', '30d'] as const
type TimeRange = (typeof TIME_RANGES)[number] | 'all'

// Without recording, the entries are usually older than any of the windows.
const READ_ONLY_RANGES: readonly TimeRange[] = [...TIME_RANGES, 'all']

const RANGE_LABELS: Record<TimeRange, string> = {
  '24h': 'Last 24h',
  '7d': 'Last 7d',
  '30d': 'Last 30d',
  all: 'All time',
}

// The values the backend writes: the route map and verbs of the audit
// middleware, and the entries that handlers write themselves.
const RESOURCE_TYPES = [
  { value: 'org', label: 'Org' },
  { value: 'team', label: 'Team' },
  { value: 'user', label: 'User' },
  { value: 'membership', label: 'Membership' },
  { value: 'invite', label: 'Invite' },
  { value: 'key', label: 'Key' },
  { value: 'service_account', label: 'Service Account' },
  { value: 'model', label: 'Model' },
  { value: 'deployment', label: 'Deployment' },
  { value: 'model_alias', label: 'Model Alias' },
  { value: 'model_access', label: 'Model Access' },
  { value: 'mcp_server', label: 'MCP Server' },
  { value: 'mcp_access', label: 'MCP Access' },
  { value: 'mcp_oauth_connection', label: 'MCP Sign-in' },
  { value: 'pii_policy', label: 'PII Policy' },
  { value: 'budget_alert', label: 'Budget Alert' },
  { value: 'sso_config', label: 'SSO Config' },
  { value: 'license', label: 'License' },
  { value: 'session', label: 'Session' },
]

type BadgeVariant = NonNullable<BadgeProps['variant']>

const ACTIONS: { value: string; label: string; badge: BadgeVariant }[] = [
  { value: 'create', label: 'Create', badge: 'success' },
  { value: 'user_created', label: 'User Created', badge: 'success' },
  { value: 'update', label: 'Update', badge: 'info' },
  { value: 'delete', label: 'Delete', badge: 'error' },
  { value: 'rotate', label: 'Rotate', badge: 'warning' },
  { value: 'revoke', label: 'Revoke', badge: 'warning' },
  { value: 'activate', label: 'Activate', badge: 'success' },
  { value: 'deactivate', label: 'Deactivate', badge: 'muted' },
  { value: 'login', label: 'Login', badge: 'default' },
  { value: 'login_failed', label: 'Login Failed', badge: 'error' },
  { value: 'logout', label: 'Logout', badge: 'muted' },
  { value: 'password_change', label: 'Password Change', badge: 'info' },
  { value: 'connect', label: 'Connect', badge: 'success' },
  { value: 'disconnect', label: 'Disconnect', badge: 'muted' },
  { value: 'refresh_failed', label: 'Sign-in Refresh Failed', badge: 'error' },
]

const RESOURCE_TYPE_OPTIONS = [{ value: '', label: 'All Resources' }, ...RESOURCE_TYPES]

const ACTION_OPTIONS = [{ value: '', label: 'All Actions' }, ...ACTIONS]

const PAGE_SIZE_OPTIONS = [
  { value: '25', label: '25 / page' },
  { value: '50', label: '50 / page' },
  { value: '100', label: '100 / page' },
]

// ---------------------------------------------------------------------------
// Icons
// ---------------------------------------------------------------------------

function IconList() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <line x1="8" y1="6" x2="21" y2="6" />
      <line x1="8" y1="12" x2="21" y2="12" />
      <line x1="8" y1="18" x2="21" y2="18" />
      <line x1="3" y1="6" x2="3.01" y2="6" />
      <line x1="3" y1="12" x2="3.01" y2="12" />
      <line x1="3" y1="18" x2="3.01" y2="18" />
    </svg>
  )
}

function IconUser() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2" />
      <circle cx="12" cy="7" r="4" />
    </svg>
  )
}

function IconActivity() {
  return (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <polyline points="22 12 18 12 15 21 9 3 6 12 2 12" />
    </svg>
  )
}

// ---------------------------------------------------------------------------
// Badge helpers
// ---------------------------------------------------------------------------

// Values this page does not know are shown as the API sends them.
function resourceTypeLabel(resourceType: string): string {
  return RESOURCE_TYPES.find((r) => r.value === resourceType)?.label ?? resourceType
}

function statusBadgeVariant(code: number): BadgeVariant {
  if (code >= 200 && code < 300) return 'success'
  if (code >= 400 && code < 500) return 'warning'
  if (code >= 500) return 'error'
  return 'muted'
}

// ---------------------------------------------------------------------------
// Table columns
// ---------------------------------------------------------------------------

const columns: Column<AuditEvent>[] = [
  {
    key: 'timestamp',
    header: 'Time',
    render: (row) => <TimeAgo date={row.timestamp} />,
  },
  {
    key: 'actor',
    header: 'Actor',
    render: (row) =>
      row.actor_name ? (
        <span className="flex items-center gap-1.5" title={row.actor_id}>
          <span className="text-text-tertiary">{row.actor_type}</span>
          <span className="text-text-secondary">{row.actor_name}</span>
          <span className="font-mono text-xs text-text-tertiary">{shortenId(row.actor_id)}</span>
        </span>
      ) : (
        <span className="font-mono text-xs text-text-secondary" title={row.actor_id}>
          <span className="text-text-tertiary mr-1">{row.actor_type}</span>
          {shortenId(row.actor_id)}
        </span>
      ),
  },
  {
    key: 'action',
    header: 'Action',
    render: (row) => {
      const known = ACTIONS.find((a) => a.value === row.action)
      return <Badge variant={known?.badge ?? 'muted'}>{known?.label ?? row.action}</Badge>
    },
  },
  {
    key: 'resource_type',
    header: 'Resource',
    render: (row) => (
      <Badge variant="muted">
        {resourceTypeLabel(row.resource_type)}
      </Badge>
    ),
  },
  {
    key: 'description',
    header: 'Details',
    render: (row) => {
      if (!row.description) return <span className="text-text-tertiary">—</span>
      if (row.resource_type === 'pii_policy') {
        return <PIIPolicyChangeDetails description={row.description} />
      }
      return <code className="text-xs font-mono bg-bg-tertiary px-1.5 py-0.5 rounded text-text-secondary">{row.description}</code>
    },
  },
  {
    key: 'ip_address',
    header: 'IP',
    render: (row) => (
      <span className="font-mono text-xs text-text-tertiary">
        {row.ip_address || '—'}
      </span>
    ),
  },
  {
    key: 'status_code',
    header: 'Status',
    align: 'right',
    render: (row) => (
      <Badge variant={statusBadgeVariant(row.status_code)}>
        {row.status_code}
      </Badge>
    ),
  },
]

// ---------------------------------------------------------------------------
// AuditLogPage
// ---------------------------------------------------------------------------

export default function AuditLogPage() {
  const [selectedRange, setRange] = useState<TimeRange | null>(null)
  const [resourceType, setResourceType] = useState('')
  const [action, setAction] = useState('')
  const [pageSize, setPageSize] = useState(50)
  // '' represents the first page (no cursor); each subsequent entry is the
  // cursor returned by the previous page response.
  const [cursors, setCursors] = useState<string[]>([''])
  const currentCursor = cursors[cursors.length - 1]
  // Window used for page 1, kept while paging forward so all pages share it.
  const [pageWindow, setPageWindow] = useState<AuditWindow | null>(null)

  const meQuery = useMe()
  const { data: license } = useLicense()
  const me = meQuery.data
  const orgId = me?.org_id ?? ''
  // The API answers 403 below org admin.
  const canRead = isOrgAdmin(me)
  const licensed = license?.features.includes('audit_logs') === true
  const unlicensed = !!license && !licensed
  const range = selectedRange ?? (unlicensed ? 'all' : '24h')

  // Recorded entries stay readable without the license. Look for any, over all
  // time and unfiltered, to decide between the list and the upgrade prompt.
  const probe = useAuditLog({
    orgId,
    resourceType: '',
    action: '',
    range: 'all',
    limit: 1,
    cursor: '',
    enabled: unlicensed && canRead,
  })
  const hasRecorded = (probe.data?.data.length ?? 0) > 0
  // An instance can still record after its license ended, so there is a list
  // to show even before the first entry.
  const hasList = hasRecorded || probe.data?.recording === true

  const { data, isLoading, isError, refetch } = useAuditLog({
    orgId,
    resourceType,
    action,
    range,
    frozenWindow: pageWindow,
    limit: pageSize,
    cursor: currentCursor,
    enabled: canRead && (licensed || hasList),
  })

  const header = (
    <PageHeader
      title="Audit Log"
      description="Admin actions across your organization"
    />
  )
  const upgradePrompt = (
    <UpgradePrompt
      title="Audit Log"
      description="Audit logging requires an Enterprise license."
      headline="This feature requires an Enterprise license"
    />
  )

  if (meQuery.isError && !me) {
    return (
      <>
        {header}
        <LoadError message="Your account could not be loaded." onRetry={() => void meQuery.refetch()} />
      </>
    )
  }
  if (me && license && !canRead) {
    if (unlicensed) return upgradePrompt
    return (
      <>
        {header}
        <AdminOnlyNotice message="Only organization admins can view the audit log." />
      </>
    )
  }
  if (unlicensed && me && !hasList) {
    if (probe.isError) {
      return (
        <>
          {header}
          <LoadError message="The audit log could not be loaded." onRetry={() => void probe.refetch()} />
        </>
      )
    }
    if (!probe.isLoading) return upgradePrompt
  }

  const events = data?.data ?? []
  // Whether this instance records now; unknown until the API answered. The
  // license alone does not say, because recording is decided at startup.
  const recording = data?.recording ?? probe.data?.recording
  const hasPrevious = cursors.length > 1
  const hasNext = data?.has_more ?? false
  const uniqueActors = new Set(events.map((e) => e.actor_id)).size

  function handleNext() {
    if (data?.cursor) {
      if (cursors.length === 1) setPageWindow(data.window)
      setCursors((prev) => [...prev, data.cursor!])
    }
  }

  function handlePrevious() {
    setCursors((prev) => (prev.length > 1 ? prev.slice(0, -1) : prev))
  }

  function handleRangeChange(newRange: TimeRange) {
    setRange(newRange)
    setCursors([''])
    setPageWindow(null)
  }

  function handleResourceTypeChange(value: string) {
    setResourceType(value)
    setCursors([''])
    setPageWindow(null)
  }

  function handleActionChange(value: string) {
    setAction(value)
    setCursors([''])
    setPageWindow(null)
  }

  function handlePageSizeChange(value: string) {
    setPageSize(Number(value))
    setCursors([''])
    setPageWindow(null)
  }

  const isDataLoading = !me || !license || isLoading || (unlicensed && probe.isLoading)

  const activeFilterCount = [resourceType, action].filter(Boolean).length
  const emptyMessage = activeFilterCount > 0
    ? `No audit events match the selected filters`
    : range === 'all'
      ? 'No audit events found'
      : `No audit events found for the ${RANGE_LABELS[range].toLowerCase()} time range`

  return (
    <>
      {header}

      {recording === false && unlicensed && (
        <Banner
          variant="warning"
          title="Recording is off: the license does not include audit logs."
          description="Entries recorded earlier are shown read-only. New admin actions are not recorded."
          className="mb-6"
        />
      )}
      {recording === false && licensed && (
        <Banner
          variant="warning"
          title="Recording is not running."
          description={
            me?.is_system_admin
              ? 'The license includes audit logs, but admin actions are not recorded. Check that settings.audit.enabled is on, then restart VoidLLM.'
              : 'The license includes audit logs, but admin actions are not recorded. Ask a system administrator to enable audit logging and restart VoidLLM.'
          }
          className="mb-6"
        />
      )}
      {recording === true && unlicensed && (
        <Banner
          variant="warning"
          title="Recording stops at the next restart."
          description="The license no longer includes audit logs. Admin actions are recorded until VoidLLM is restarted."
          className="mb-6"
        />
      )}

      {/* Stat cards */}
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-4 mb-6">
        <StatCard
          label="Total Events"
          value={isDataLoading ? '—' : events.length}
          icon={<IconList />}
          iconColor="purple"
        />
        <StatCard
          label="Unique Actors"
          value={isDataLoading ? '—' : uniqueActors}
          icon={<IconUser />}
          iconColor="blue"
        />
        <StatCard
          label="Active Filters"
          value={activeFilterCount}
          icon={<IconActivity />}
          iconColor={activeFilterCount > 0 ? 'yellow' : 'purple'}
        />
      </div>

      {/* Filter bar */}
      <div className="flex flex-col lg:flex-row lg:items-end gap-4 mb-6">
        {/* Time range segmented pills */}
        <div className="flex flex-wrap items-center gap-1 self-start p-1 rounded-lg bg-bg-tertiary">
          {(unlicensed ? READ_ONLY_RANGES : TIME_RANGES).map((r) => (
            <button
              key={r}
              type="button"
              onClick={() => handleRangeChange(r)}
              className={[
                'px-3 py-1.5 rounded-md text-sm font-medium transition-colors',
                range === r
                  ? 'bg-bg-secondary text-text-primary shadow-sm'
                  : 'text-text-tertiary hover:text-text-secondary',
              ].join(' ')}
            >
              {RANGE_LABELS[r]}
            </button>
          ))}
        </div>

        {/* Dropdowns pushed to the right */}
        <div className="flex flex-wrap items-end gap-3 lg:ml-auto">
          <div className="w-44">
            <Select
              label="Resource"
              value={resourceType}
              onChange={handleResourceTypeChange}
              options={RESOURCE_TYPE_OPTIONS}
              fullWidth
            />
          </div>
          <div className="w-40">
            <Select
              label="Action"
              value={action}
              onChange={handleActionChange}
              options={ACTION_OPTIONS}
              fullWidth
            />
          </div>
        </div>
      </div>

      {/* Table */}
      {isError && !data ? (
        <LoadError message="The audit log could not be loaded." onRetry={() => void refetch()} />
      ) : (
        <Table<AuditEvent>
          columns={columns}
          data={events}
          keyExtractor={(row) => row.id}
          loading={isDataLoading}
          emptyMessage={emptyMessage}
        />
      )}

      {/* Pagination footer — always show when there are events so the
          page-size selector remains accessible on single-page results */}
      {events.length > 0 && (
        <div className="flex items-center justify-between mt-4">
          <div className="flex items-center gap-3">
            <span className="text-sm text-text-tertiary">
              {events.length} events
            </span>
            <div className="w-32">
              <Select
                value={String(pageSize)}
                onChange={handlePageSizeChange}
                options={PAGE_SIZE_OPTIONS}
                fullWidth
              />
            </div>
          </div>

          {(hasPrevious || hasNext) && (
            <div className="flex items-center gap-2">
              <Button
                variant="ghost"
                size="sm"
                disabled={!hasPrevious || isDataLoading}
                onClick={handlePrevious}
              >
                Previous
              </Button>
              <Button
                variant="ghost"
                size="sm"
                disabled={!hasNext || isDataLoading}
                onClick={handleNext}
              >
                Next
              </Button>
            </div>
          )}
        </div>
      )}
    </>
  )
}
