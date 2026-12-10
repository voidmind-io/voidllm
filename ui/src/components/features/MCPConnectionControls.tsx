import { useState } from 'react'
import { Badge } from '../ui/Badge'
import { Button } from '../ui/Button'
import { ConfirmDialog } from '../ui/Dialog'
import { useToast } from '../../hooks/useToast'
import {
  useConnectMCPServer,
  useDisconnectMCPServer,
  navigateToAuthorization,
  describeOAuthApiError,
} from '../../hooks/useMCPOAuth'
import { connectionStatusLabel, connectionStatusVariant } from '../../lib/mcpOAuth'

interface MCPConnectionActionsProps {
  serverId: string
  serverName: string
  /** connected, not_connected or refresh_failed. */
  status: string
  disabled?: boolean
}

/** Connect / Reconnect / Disconnect buttons for the caller's account on one server. */
export function MCPConnectionActions({ serverId, serverName, status, disabled }: MCPConnectionActionsProps) {
  const [confirmOpen, setConfirmOpen] = useState(false)
  const connect = useConnectMCPServer()
  const disconnect = useDisconnectMCPServer()
  const { toast } = useToast()

  function handleConnect() {
    connect.mutate(serverId, {
      onSuccess: (res) => {
        if (!navigateToAuthorization(res.authorization_url)) {
          toast({ variant: 'error', message: 'The server returned an invalid sign-in address.' })
        }
      },
      onError: (err) => {
        toast({ variant: 'error', message: describeOAuthApiError(err, 'Failed to start sign-in') })
      },
    })
  }

  function handleDisconnect() {
    disconnect.mutate(serverId, {
      onSuccess: () => {
        toast({ variant: 'success', message: `Disconnected from ${serverName}` })
        setConfirmOpen(false)
      },
      onError: (err) => {
        toast({ variant: 'error', message: describeOAuthApiError(err, 'Failed to disconnect') })
        setConfirmOpen(false)
      },
    })
  }

  return (
    <>
      <div className="flex items-center gap-2">
        {status !== 'connected' && (
          <Button
            size="sm"
            variant="secondary"
            onClick={handleConnect}
            loading={connect.isPending}
            disabled={disabled}
          >
            {status === 'refresh_failed' ? 'Reconnect' : 'Connect'}
          </Button>
        )}
        {status !== 'not_connected' && (
          <Button
            size="sm"
            variant="ghost"
            onClick={() => setConfirmOpen(true)}
            disabled={disconnect.isPending}
          >
            Disconnect
          </Button>
        )}
      </div>
      <ConfirmDialog
        open={confirmOpen}
        onClose={() => setConfirmOpen(false)}
        onConfirm={handleDisconnect}
        title="Disconnect account"
        description={`Your account will be disconnected from ${serverName}. You can connect it again at any time.`}
        confirmLabel="Disconnect"
        loading={disconnect.isPending}
      />
    </>
  )
}

export function MCPConnectionBadge({ status }: { status: string }) {
  return <Badge variant={connectionStatusVariant(status)}>{connectionStatusLabel(status)}</Badge>
}
