import { useMemo, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { UnsavedChangesGuard } from '../../components/features/UnsavedChangesGuard'
import { Badge } from '../../components/ui/Badge'
import { Button } from '../../components/ui/Button'
import { ConfirmDialog } from '../../components/ui/Dialog'
import { KeyHint } from '../../components/ui/KeyHint'
import { PageHeader } from '../../components/ui/PageHeader'
import { StatCard } from '../../components/ui/StatCard'
import { Table } from '../../components/ui/Table'
import type { Column } from '../../components/ui/Table'
import { TimeAgo } from '../../components/ui/TimeAgo'
import { outcomeUnknown, useAPIKeys, useDeleteAPIKey, useRotateAPIKey } from '../../hooks/useAPIKeys'
import type { APIKeyResponse, CreatedSecret } from '../../hooks/useAPIKeys'
import { useMe } from '../../hooks/useMe'
import { useNow } from '../../hooks/useNow'
import { useToast } from '../../hooks/useToast'
import { useUnsavedChanges } from '../../hooks/useUnsavedChanges'
import { canEditKey, canRevokeKey, canRotateKey } from '../../lib/keyPermissions'
import { IconCheck, IconClock, IconKey, IconPencil, IconRefresh, IconTrash } from './icons'
import { KeyCreatedDialog } from './KeyCreatedDialog'
import { keyTypeBadgeVariant, keyTypeLabels } from './labels'
import { keyPath } from './paths'
import { useKeyTeamName } from './useKeyTeamName'
import { KEY_PENDING_MESSAGE, LEAVE_WITHOUT_KEY, useStayForKey } from './useShowOnceKey'

const EXPIRED_HINT = 'Expired, cannot be rotated. Create a new key instead.'

function expiredAt(key: APIKeyResponse, at: number): boolean {
  return !!key.expires_at && Date.parse(key.expires_at) <= at
}

/** Against the clock itself, not the page's last tick. */
function hasExpired(key: APIKeyResponse): boolean {
  return expiredAt(key, Date.now())
}

export default function KeysListPage() {
  const { data: me } = useMe()
  const orgId = me?.org_id ?? ''

  const [cursor, setCursor] = useState<string | undefined>()
  const [prevCursors, setPrevCursors] = useState<string[]>([])
  const [revokeKeyId, setRevokeKeyId] = useState<string | null>(null)
  const [rotateKeyId, setRotateKeyId] = useState<string | null>(null)
  const [rotated, setRotated] = useState<CreatedSecret | null>(null)
  const navigate = useNavigate()
  const now = useNow()

  const { data: keys, isLoading } = useAPIKeys(orgId, cursor, { summary: true })
  const deleteKey = useDeleteAPIKey(orgId)
  const rotateKey = useRotateAPIKey(orgId, setRotated)
  const guard = useUnsavedChanges(rotated !== null, rotateKey.isPending)
  useStayForKey(rotated, guard)
  const { toast } = useToast()

  const allKeys = useMemo(() => keys?.data ?? [], [keys?.data])

  const teamName = useKeyTeamName(orgId, allKeys.some((k) => k.team_id))

  const totalKeys = keys?.summary?.total ?? '-'
  const activeKeys = keys?.summary?.active ?? '-'
  const expiringSoon = keys?.summary?.expiring_soon ?? '-'

  const isExpired = (row: APIKeyResponse) => expiredAt(row, now)

  const columns: Column<APIKeyResponse>[] = [
    {
      key: 'key_hint',
      header: 'Key',
      render: (row) => (
        <span className="font-mono text-xs">
          <KeyHint hint={row.key_hint} />
        </span>
      ),
    },
    {
      key: 'key_type',
      header: 'Type',
      render: (row) => (
        <Badge variant={keyTypeBadgeVariant[row.key_type] ?? 'muted'}>
          {keyTypeLabels[row.key_type] ?? row.key_type}
        </Badge>
      ),
    },
    {
      key: 'name',
      header: 'Name',
      render: (row) =>
        row.key_type === 'session_key' ? (
          <span className="text-text-primary">{row.name}</span>
        ) : (
          <Link to={keyPath(row.id)} className="text-text-primary hover:text-accent hover:underline">
            {row.name}
          </Link>
        ),
    },
    {
      key: 'team',
      header: 'Team',
      className: 'max-lg:hidden',
      render: (row) => {
        if (!row.team_id) return <span className="text-text-tertiary">-</span>
        const { label, title } = teamName(row.team_id)
        return (
          <span className="block max-w-48 truncate text-text-secondary" title={title}>
            {label}
          </span>
        )
      },
    },
    {
      key: 'expires_at',
      header: 'Expires',
      render: (row) => (
        <>
          <TimeAgo date={row.expires_at ?? ''} fallback="Never" />
          {isExpired(row) && canRotateKey(me, row) && row.key_type !== 'session_key' && (
            <p className="text-xs text-text-tertiary">{EXPIRED_HINT}</p>
          )}
        </>
      ),
    },
    {
      key: 'created_at',
      header: 'Created',
      render: (row) => <TimeAgo date={row.created_at} />,
    },
    {
      key: 'actions',
      header: '',
      align: 'right',
      render: (row) => {
        if (row.key_type === 'session_key') return null
        return (
          <div className="flex items-center justify-end gap-0.5">
            {canEditKey(me, row) && (
              <Link
                to={keyPath(row.id)}
                title="Edit key"
                aria-label="Edit key"
                className="rounded-md p-1.5 text-text-tertiary transition-colors hover:bg-bg-tertiary hover:text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              >
                <IconPencil className="h-4 w-4" />
              </Link>
            )}
            {canRotateKey(me, row) && !isExpired(row) && (
              <Button
                variant="ghost"
                size="sm"
                className="!px-1.5"
                title="Rotate key"
                aria-label="Rotate key"
                onClick={() => setRotateKeyId(row.id)}
                disabled={deleteKey.isPending || rotateKey.isPending}
              >
                <IconRefresh className="h-4 w-4" />
              </Button>
            )}
            {canRevokeKey(me, row) && (
              <Button
                variant="ghost"
                size="sm"
                className="!px-1.5 text-error hover:text-error"
                title="Revoke key"
                aria-label="Revoke key"
                onClick={() => setRevokeKeyId(row.id)}
                disabled={deleteKey.isPending || rotateKey.isPending}
              >
                <IconTrash className="h-4 w-4" />
              </Button>
            )}
          </div>
        )
      },
    },
  ]

  function handleRevoke() {
    if (!revokeKeyId) return
    deleteKey.mutate(revokeKeyId, {
      onSuccess: () => {
        toast({ variant: 'success', message: 'API key revoked' })
        setRevokeKeyId(null)
      },
      onError: (err) => {
        toast({
          variant: 'error',
          message: err instanceof Error ? err.message : 'Failed to revoke key',
        })
        setRevokeKeyId(null)
      },
    })
  }

  function handleRotate() {
    if (!rotateKeyId) return
    // The key may have expired while the question was open.
    const row = allKeys.find((k) => k.id === rotateKeyId)
    if (row && hasExpired(row)) {
      toast({ variant: 'error', message: EXPIRED_HINT })
      setRotateKeyId(null)
      return
    }
    rotateKey.mutate(rotateKeyId, {
      onSuccess: () => setRotateKeyId(null),
      onError: (err) => {
        toast({
          variant: 'error',
          message: rotateFailure(err),
        })
        setRotateKeyId(null)
      },
    })
  }

  function rotateFailure(err: unknown): string {
    const message = err instanceof Error ? err.message : 'Failed to rotate key'
    return outcomeUnknown(err)
      ? `${message}. The key may have been rotated all the same. Check the key list before you try again.`
      : message
  }

  // Empty state (not loading, no keys, orgId resolved)
  const showEmptyState = !isLoading && !!orgId && allKeys.length === 0 && !keys?.has_more

  return (
    <>
      <PageHeader
        title="API Keys"
        description="Manage your API keys"
        actions={
          <Button onClick={() => navigate('/keys/new')}>Create Key</Button>
        }
      />

      {/* Stat cards */}
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-4 mb-6">
        <StatCard
          label="Total Keys"
          value={totalKeys}
          iconColor="purple"
          icon={<IconKey className="h-4 w-4" />}
        />
        <StatCard
          label="Active Keys"
          value={activeKeys}
          iconColor="green"
          icon={<IconCheck className="h-4 w-4" />}
        />
        <StatCard
          label="Expiring Soon"
          value={expiringSoon}
          iconColor="yellow"
          icon={<IconClock className="h-4 w-4" />}
        />
      </div>

      {showEmptyState ? (
        <div className="flex flex-col items-center justify-center rounded-xl border border-border bg-bg-secondary py-16">
          <span className="mb-4 flex h-14 w-14 items-center justify-center rounded-full bg-bg-tertiary">
            <IconKey className="h-7 w-7 text-text-tertiary" />
          </span>
          <h3 className="mb-1 text-base font-medium text-text-primary">No API keys yet</h3>
          <p className="mb-6 text-sm text-text-secondary">
            Create your first key to start using the proxy
          </p>
          <Button onClick={() => navigate('/keys/new')}>Create Key</Button>
        </div>
      ) : (
        <Table<APIKeyResponse>
          columns={columns}
          data={allKeys}
          keyExtractor={(row) => row.id}
          loading={isLoading && !!orgId}
          emptyMessage="No API keys found"
          pagination={{
            cursor: cursor ?? null,
            hasMore: keys?.has_more ?? false,
            hasPrevious: prevCursors.length > 0,
            onNext: () => {
              if (keys?.next_cursor) {
                setPrevCursors((prev) => [...prev, cursor ?? ''])
                setCursor(keys.next_cursor)
              }
            },
            onPrevious: () => {
              const prev = prevCursors[prevCursors.length - 1]
              setPrevCursors((p) => p.slice(0, -1))
              setCursor(prev || undefined)
            },
          }}
        />
      )}

      <ConfirmDialog
        open={rotateKeyId !== null}
        onClose={() => setRotateKeyId(null)}
        onConfirm={handleRotate}
        title="Rotate API Key"
        description="This will generate a new key. The old key keeps working for up to 24 hours, or until its own expiry if that is sooner. Any application using it will need to be updated."
        confirmLabel="Rotate"
        loading={rotateKey.isPending}
      />

      <KeyCreatedDialog secret={rotated} onClose={() => setRotated(null)} />

      <ConfirmDialog
        open={revokeKeyId !== null}
        onClose={() => setRevokeKeyId(null)}
        onConfirm={handleRevoke}
        title="Revoke API Key"
        description="Are you sure you want to revoke this key? This action cannot be undone. Any application using this key will lose access."
        confirmLabel="Revoke"
        loading={deleteKey.isPending}
      />

      <UnsavedChangesGuard
        guard={guard}
        question={rotated ? LEAVE_WITHOUT_KEY : undefined}
        savingMessage={KEY_PENDING_MESSAGE}
      />
    </>
  )
}
