import { useEffect, useMemo, useRef, useState } from 'react'
import { Link, useLocation, useNavigate, useSearchParams } from 'react-router-dom'
import { LoadError } from '../../components/features/privacy/LoadError'
import { Badge } from '../../components/ui/Badge'
import { Button } from '../../components/ui/Button'
import { ConfirmDialog } from '../../components/ui/Dialog'
import { PageHeader } from '../../components/ui/PageHeader'
import { Select } from '../../components/ui/Select'
import { StatCard } from '../../components/ui/StatCard'
import { Table } from '../../components/ui/Table'
import type { Column } from '../../components/ui/Table'
import { Toggle } from '../../components/ui/Toggle'
import { useMCPServerHealth } from '../../hooks/useMCPServerHealth'
import { CODE_MODE_OFF_MESSAGE, useCodeModeState, useDeleteMCPServer } from '../../hooks/useMCPServers'
import type { MCPServerResponse } from '../../hooks/useMCPServers'
import { useTeamNames } from '../../hooks/useTeams'
import { useToast } from '../../hooks/useToast'
import { HealthIndicator } from './HealthIndicator'
import { IconActivity, IconHealthDot, IconPauseCircle, IconPencil, IconPlug, IconServer, IconTrash } from './icons'
import { authBadgeVariant, authLabel, scopeBadgeVariant, scopeLabel, sourceBadgeVariant, sourceLabel } from './labels'
import { rememberListScope, serverPath } from './paths'
import { OAuthUserRowStatus } from './SignIn'
import { isStoredThroughApi, useMCPServerRights, useVisibleMCPServers } from './useMCPServerAccess'
import { useOAuthCallbackNotice } from './useOAuthCallbackNotice'
import { useServerActions } from './useServerActions'

/** Scopes in the order the filter offers them. */
const SCOPES = ['global', 'org', 'team', 'user']

export default function MCPServersListPage() {
  const [deleteServerId, setDeleteServerId] = useState<string | null>(null)
  const { me, orgId, canCreate, manages } = useMCPServerRights()
  const { servers, isLoading, isPaused, isError, isRefused, isStale, refetch } = useVisibleMCPServers()
  const [searchParams, setSearchParams] = useSearchParams()
  const location = useLocation()
  const signInServer = useOAuthCallbackNotice()
  const deleteServer = useDeleteMCPServer({ networkMode: 'always' })
  const actions = useServerActions()
  const codeModeState = useCodeModeState()
  const codeModeOff = codeModeState === 'off'
  const { toast } = useToast()
  const navigate = useNavigate()

  const { data: healthData, isLoading: healthLoading } = useMCPServerHealth()
  const healthMap = useMemo(
    () => new Map((healthData ?? []).map((h) => [h.server_id, h])),
    [healthData],
  )

  const allServers = servers ?? []
  const activeCount = allServers.filter((s) => s.is_active).length
  const inactiveCount = allServers.length - activeCount
  const healthyCount = allServers.filter((s) => healthMap.get(s.id)?.status === 'healthy').length
  const signedIn = allServers.find((s) => s.id === signInServer)

  // The team list is only read for teams the caller does not belong to.
  const ownTeams = new Map((me?.teams ?? []).map((t) => [t.team_id, t.name]))
  const foreignTeam = allServers.some((s) => s.scope === 'team' && !!s.team_id && !ownTeams.has(s.team_id))
  const teamNames = useTeamNames(orgId, foreignTeam)

  function scopeText(server: MCPServerResponse): string {
    const label = scopeLabel(server.scope)
    if (server.scope !== 'team') return label
    const name = server.team_id ? (teamNames.data?.get(server.team_id) ?? ownTeams.get(server.team_id)) : undefined
    if (name) return `${label}: ${name}`
    return teamNames.isLoading ? label : `${label} (name unavailable)`
  }

  const requested = searchParams.get('scope') ?? ''
  const filter = SCOPES.includes(requested) ? requested : ''
  const shown = filter ? allServers.filter((s) => s.scope === filter) : allServers
  // The chosen scope stays selectable when its last server is gone.
  const offered = SCOPES.filter((scope) => scope === filter || allServers.some((s) => s.scope === scope))
  const showFilter = filter !== '' || offered.length > 1

  // The return of a sign-in carries no scope and says nothing about the filter.
  const signInReturn = useRef(false)
  const userId = me?.id
  useEffect(() => {
    if (searchParams.has('oauth')) signInReturn.current = true
    else if (userId && (filter || !signInReturn.current)) rememberListScope(userId, filter)
  }, [userId, filter, searchParams])

  const unknownScope = searchParams.has('scope') && !filter
  useEffect(() => {
    if (!unknownScope) return
    const next = new URLSearchParams(searchParams)
    next.delete('scope')
    setSearchParams(next, { replace: true, state: location.state })
  }, [unknownScope, searchParams, setSearchParams, location.state])

  function setFilter(scope: string) {
    signInReturn.current = false
    const next = new URLSearchParams(searchParams)
    if (scope) next.set('scope', scope)
    else next.delete('scope')
    // The state carries the server of a finished sign-in, which must stay.
    setSearchParams(next, { replace: true, state: location.state })
  }

  // An open confirmation closes when its server is gone or no longer the caller's to delete.
  const doomed = allServers.find((s) => s.id === deleteServerId)
  if (deleteServerId && !deleteServer.isPending && !(doomed && isStoredThroughApi(doomed) && manages(doomed))) {
    setDeleteServerId(null)
  }

  const columns: Column<MCPServerResponse>[] = [
    {
      key: 'name',
      header: 'Name',
      render: (row) => (
        <Link to={serverPath(row.id)} className="font-mono text-text-primary text-sm hover:text-accent hover:underline">
          {row.name}
        </Link>
      ),
    },
    {
      key: 'alias',
      header: 'Alias',
      render: (row) => (
        <Badge variant="muted">{row.alias}</Badge>
      ),
    },
    {
      key: 'url',
      header: 'URL',
      render: (row) => (
        // Cut off on screen only: the whole address stays in the text and the tooltip.
        <span className="block max-w-28 truncate text-sm text-text-tertiary" title={row.url}>
          {row.url}
        </span>
      ),
    },
    {
      key: 'auth_type',
      header: 'Auth',
      render: (row) => (
        <div className="flex flex-col items-start gap-1.5">
          <Badge variant={authBadgeVariant(row.auth_type)}>
            {authLabel(row.auth_type)}
          </Badge>
          {row.auth_type === 'oauth_user' && <OAuthUserRowStatus server={row} />}
        </div>
      ),
    },
    {
      key: 'scope',
      header: 'Scope',
      render: (row) => (
        <Badge variant={scopeBadgeVariant(row.scope)}>
          {scopeText(row)}
        </Badge>
      ),
    },
    {
      key: 'source',
      header: 'Source',
      render: (row) => (
        <Badge variant={sourceBadgeVariant(row.source)}>
          {sourceLabel(row.source)}
        </Badge>
      ),
    },
    {
      key: 'is_active',
      header: 'Status',
      render: (row) => (
        <div className="flex flex-col items-start gap-1">
          {isStoredThroughApi(row) && manages(row) && (
            <Toggle
              aria-label={`Toggle ${row.name} active`}
              checked={row.is_active}
              onChange={(activate) => actions.setActive(row, activate)}
              disabled={actions.togglePending(row.id)}
              size="sm"
            />
          )}
          <span className="text-sm text-text-secondary">{row.is_active ? 'Active' : 'Inactive'}</span>
        </div>
      ),
    },
    {
      key: 'code_mode_enabled',
      header: 'Code Mode',
      render: (row) =>
        manages(row) ? (
          <span title={codeModeOff ? CODE_MODE_OFF_MESSAGE : undefined}>
            <Toggle
              aria-label={`Toggle ${row.name} Code Mode`}
              checked={row.code_mode_enabled}
              onChange={(enabled) => actions.setCodeMode(row, enabled)}
              disabled={codeModeState !== 'on' || actions.codeModePending(row.id)}
              size="sm"
            />
          </span>
        ) : (
          <span className="text-sm text-text-secondary">{row.code_mode_enabled ? 'On' : 'Off'}</span>
        ),
    },
    {
      key: 'health',
      header: 'Health',
      render: (row) => <HealthIndicator health={healthMap.get(row.id)} loading={healthLoading} />,
    },
    {
      key: 'actions',
      header: '',
      align: 'right',
      render: (row) => {
        // yaml-sourced servers are managed via config file and cannot be
        // edited or deleted through the Admin API.
        const canModify = isStoredThroughApi(row) && manages(row)
        return (
          <div className="flex items-center justify-end">
            {manages(row) && (
              <button
                type="button"
                onClick={() => actions.test(row)}
                disabled={actions.testPending(row.id)}
                title="Test connection"
                aria-label="Test connection"
                className="p-1 rounded-md text-text-tertiary hover:text-accent hover:bg-accent/10 transition-colors disabled:opacity-40"
              >
                <IconPlug />
              </button>
            )}
            {canModify && (
              <>
                <Link
                  to={serverPath(row.id)}
                  title="Edit server"
                  aria-label="Edit server"
                  className="p-1 rounded-md text-text-tertiary hover:text-text-primary hover:bg-bg-tertiary transition-colors"
                >
                  <IconPencil />
                </Link>
                <button
                  type="button"
                  onClick={() => setDeleteServerId(row.id)}
                  disabled={deleteServer.isPending && deleteServerId === row.id}
                  title="Delete server"
                  aria-label="Delete server"
                  className="p-1 rounded-md text-text-tertiary hover:text-error hover:bg-error/10 transition-colors disabled:opacity-40"
                >
                  <IconTrash />
                </button>
              </>
            )}
          </div>
        )
      },
    },
  ]

  function handleDelete() {
    if (!deleteServerId) return
    deleteServer.mutate(deleteServerId, {
      onSuccess: () => {
        toast({ variant: 'success', message: 'MCP server deleted' })
        setDeleteServerId(null)
      },
      onError: (err) => {
        toast({
          variant: 'error',
          message: err instanceof Error ? err.message : 'Failed to delete MCP server',
        })
        setDeleteServerId(null)
      },
    })
  }

  return (
    <>
      <PageHeader
        title="MCP Servers"
        description="Manage Model Context Protocol server connections"
        actions={
          canCreate ? (
            <Button onClick={() => navigate('/mcp-servers/new')}>Add Server</Button>
          ) : undefined
        }
      />

      {signInServer && (
        <p className="mb-4 text-sm">
          <Link to={serverPath(signInServer)} className="text-accent hover:underline">
            {signedIn ? `Open ${signedIn.name}` : 'Open the server'}
          </Link>
        </p>
      )}

      {codeModeOff && (
        <p className="mb-4 text-sm text-text-secondary">{CODE_MODE_OFF_MESSAGE}</p>
      )}

      {isError || isRefused ? (
        <LoadError
          message={isRefused ? 'The list of MCP servers is not available to you.' : 'Failed to load the MCP servers.'}
          onRetry={refetch}
        />
      ) : (
        <>
          {isStale && (
            <div
              role="status"
              className="mb-4 flex flex-wrap items-center gap-3 rounded-lg border border-warning/20 bg-warning/10 px-4 py-3"
            >
              <p className="text-sm text-warning">The list could not be refreshed and may be out of date.</p>
              <Button variant="secondary" size="sm" onClick={refetch}>
                Retry
              </Button>
            </div>
          )}
          {isPaused && (
            <p role="status" className="mb-4 text-sm text-text-secondary">
              You appear to be offline. The list loads once the connection is back.
            </p>
          )}
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4 mb-6">
            <StatCard
              label="Total Servers"
              value={isLoading ? '-' : allServers.length}
              icon={<IconServer />}
              iconColor="purple"
            />
            <StatCard
              label="Active"
              value={isLoading ? '-' : activeCount}
              icon={<IconActivity />}
              iconColor="green"
            />
            <StatCard
              label="Inactive"
              value={isLoading ? '-' : inactiveCount}
              icon={<IconPauseCircle />}
              iconColor="yellow"
            />
            <StatCard
              label="Healthy"
              value={healthData === undefined ? '-' : healthyCount}
              icon={<IconHealthDot />}
              iconColor="green"
            />
          </div>

          {showFilter && (
            <div className="mb-4 w-full sm:w-56">
              <Select
                label="Scope"
                value={filter || 'all'}
                onChange={(value) => setFilter(value === 'all' ? '' : value)}
                options={[
                  { value: 'all', label: 'All' },
                  ...offered.map((scope) => ({ value: scope, label: scopeLabel(scope) })),
                ]}
              />
            </div>
          )}

          <Table<MCPServerResponse>
            columns={columns}
            compact
            data={shown}
            keyExtractor={(row) => row.id}
            loading={isLoading}
            emptyMessage="No MCP servers configured"
            emptyState={
              filter && allServers.length > 0 ? (
                <div className="flex flex-col items-center gap-3 py-12 max-lg:items-start max-lg:px-4">
                  <p className="text-sm text-text-tertiary">No servers in this scope.</p>
                  <Button variant="secondary" size="sm" onClick={() => setFilter('')}>
                    Show all scopes
                  </Button>
                </div>
              ) : undefined
            }
          />
        </>
      )}

      <ConfirmDialog
        open={deleteServerId !== null}
        onClose={() => setDeleteServerId(null)}
        onConfirm={handleDelete}
        title="Delete MCP Server"
        description="This MCP server will be permanently removed. Any integrations using this server will stop working."
        confirmLabel="Delete"
        loading={deleteServer.isPending}
      />
    </>
  )
}
