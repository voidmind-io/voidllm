import { Table } from '../ui/Table'
import type { Column } from '../ui/Table'
import { Badge } from '../ui/Badge'
import { useMyMCPConnections } from '../../hooks/useMCPOAuth'
import type { MyMCPConnection } from '../../hooks/useMCPOAuth'
import { MCPConnectionActions, MCPConnectionBadge } from './MCPConnectionControls'
import { formatDate } from '../../lib/utils'

/** Profile section listing the MCP accounts the caller has connected. */
export function ConnectedAccountsSection() {
  const { data, isLoading, isError, refetch } = useMyMCPConnections()

  const columns: Column<MyMCPConnection>[] = [
    {
      key: 'server',
      header: 'Server',
      render: (row) => (
        <div className="flex items-center gap-2">
          <span className="text-sm text-text-primary">{row.name}</span>
          <Badge variant="muted">{row.alias}</Badge>
          {row.scope === 'user' && <Badge variant="warning">Personal</Badge>}
        </div>
      ),
    },
    {
      key: 'scopes',
      header: 'Scopes',
      render: (row) => (
        <span className="text-sm text-text-secondary break-words">{row.scopes ? row.scopes : 'None'}</span>
      ),
    },
    {
      key: 'connected_at',
      header: 'Connected since',
      render: (row) => (
        <span className="text-sm text-text-secondary">
          {row.connected_at ? formatDate(row.connected_at) : 'Unknown'}
        </span>
      ),
    },
    {
      key: 'status',
      header: 'Status',
      render: (row) => <MCPConnectionBadge status={row.status} />,
    },
    {
      key: 'actions',
      header: '',
      align: 'right',
      render: (row) => (
        <MCPConnectionActions
          serverId={row.server_id}
          serverName={row.name}
          status={row.status}
          scope={row.scope}
          isActive={row.is_active !== false}
        />
      ),
    },
  ]

  return (
    <div className="rounded-lg border border-border bg-bg-secondary">
      <div className="px-6 py-4 border-b border-border">
        <h2 className="text-sm font-semibold text-text-primary">Connected accounts</h2>
        <p className="text-xs text-text-tertiary mt-1">
          Accounts you signed in with on MCP servers that use per-user sign-in.
        </p>
      </div>
      {isError ? (
        <div className="p-6 flex items-center justify-between gap-4">
          <p className="text-sm text-text-tertiary">Failed to load connected accounts.</p>
          <button
            type="button"
            onClick={() => void refetch()}
            className="text-sm text-accent hover:underline"
          >
            Retry
          </button>
        </div>
      ) : (
        <Table<MyMCPConnection>
          columns={columns}
          data={data ?? []}
          keyExtractor={(row) => row.server_id}
          loading={isLoading}
          emptyMessage="No connected accounts"
        />
      )}
    </div>
  )
}
