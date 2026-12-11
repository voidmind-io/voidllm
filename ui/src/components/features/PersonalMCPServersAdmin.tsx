import { useState } from 'react'
import { Table } from '../ui/Table'
import type { Column } from '../ui/Table'
import { Badge } from '../ui/Badge'
import { Button } from '../ui/Button'
import { ConfirmDialog } from '../ui/Dialog'
import { useOrgPersonalMCPServers } from '../../hooks/useMCPOAuth'
import type { PersonalMCPServerSummary } from '../../hooks/useMCPOAuth'
import { useDeleteMCPServer } from '../../hooks/useMCPServers'
import { useToast } from '../../hooks/useToast'
import { formatDate, shortenId } from '../../lib/utils'

/** Offboarding view: personal MCP servers of an org. Admins see that they exist and can delete them, nothing more. */
export function PersonalMCPServersAdmin({ orgId }: { orgId: string }) {
  const { data, isLoading, isError, refetch } = useOrgPersonalMCPServers(orgId)
  const deleteServer = useDeleteMCPServer()
  const { toast } = useToast()
  const [target, setTarget] = useState<PersonalMCPServerSummary | null>(null)

  function handleDelete() {
    if (!target) return
    deleteServer.mutate(target.id, {
      onSuccess: () => {
        toast({ variant: 'success', message: 'Personal MCP server deleted' })
        setTarget(null)
      },
      onError: (err) => {
        toast({ variant: 'error', message: err instanceof Error ? err.message : 'Failed to delete MCP server' })
        setTarget(null)
      },
    })
  }

  const columns: Column<PersonalMCPServerSummary>[] = [
    { key: 'alias', header: 'Alias', render: (r) => <Badge variant="muted">{r.alias}</Badge> },
    { key: 'name', header: 'Name', render: (r) => <span className="text-sm text-text-primary">{r.name}</span> },
    {
      key: 'owner',
      header: 'Owner',
      render: (r) =>
        r.owner_name || r.owner_email ? (
          <div className="text-sm" title={r.owner_user_id}>
            <p className="text-text-primary">{r.owner_name || r.owner_email}</p>
            {r.owner_name && r.owner_email && <p className="text-xs text-text-tertiary">{r.owner_email}</p>}
          </div>
        ) : (
          <span className="font-mono text-xs text-text-secondary" title={r.owner_user_id}>
            {shortenId(r.owner_user_id)}
          </span>
        ),
    },
    {
      key: 'active',
      header: 'Status',
      render: (r) => <Badge variant={r.is_active ? 'success' : 'muted'}>{r.is_active ? 'Active' : 'Inactive'}</Badge>,
    },
    { key: 'created', header: 'Created', render: (r) => <span className="text-sm text-text-secondary">{formatDate(r.created_at)}</span> },
    {
      key: 'actions',
      header: '',
      align: 'right',
      render: (r) => (
        <Button size="sm" variant="ghost" onClick={() => setTarget(r)} aria-label={`Delete ${r.name}`}>
          Delete
        </Button>
      ),
    },
  ]

  return (
    <div className="bg-bg-secondary rounded-xl border border-border">
      <div className="p-6 pb-4">
        <h3 className="text-[10px] font-medium tracking-widest uppercase text-text-tertiary mb-2">
          Personal MCP servers
        </h3>
        <p className="text-xs text-text-tertiary">
          Servers members added for themselves. You can see that they exist and delete them, for example
          when a member leaves. Their URL and credentials are not visible to you.
        </p>
      </div>
      {isError ? (
        <div className="p-6 pt-0 flex items-center justify-between gap-4">
          <p className="text-sm text-text-tertiary">Failed to load personal MCP servers.</p>
          <button type="button" onClick={() => void refetch()} className="text-sm text-accent hover:underline">
            Retry
          </button>
        </div>
      ) : (
        <Table<PersonalMCPServerSummary>
          columns={columns}
          data={Array.isArray(data) ? data : []}
          keyExtractor={(r) => r.id}
          loading={isLoading}
          emptyMessage="No personal MCP servers"
        />
      )}
      <ConfirmDialog
        open={target !== null}
        onClose={() => setTarget(null)}
        onConfirm={handleDelete}
        title="Delete personal MCP server"
        description={`"${target?.name ?? ''}" and any connected accounts will be permanently removed. The owner will lose access.`}
        confirmLabel="Delete"
        loading={deleteServer.isPending}
      />
    </div>
  )
}
