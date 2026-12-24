import { useEffect, useRef, useState } from 'react'
import { Badge } from '../ui/Badge'
import { Button } from '../ui/Button'
import { ConfirmDialog } from '../ui/Dialog'
import { useSharedOAuthUserAllowed } from '../../hooks/useLicense'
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
  /** Scope of the server (global, org, team, user). */
  scope: string
  /** Defaults to true; Connect and Reconnect are not offered for a disabled server. */
  isActive?: boolean
  disabled?: boolean
}

/** Connect / Reconnect / Disconnect buttons for the caller's account on one server. */
export function MCPConnectionActions({ serverId, serverName, status, scope, isActive = true, disabled }: MCPConnectionActionsProps) {
  const sharedAllowed = useSharedOAuthUserAllowed()
  const lockedByLicense = scope !== 'user' && !sharedAllowed
  const [confirmOpen, setConfirmOpen] = useState(false)
  const connect = useConnectMCPServer()
  const disconnect = useDisconnectMCPServer()
  const { toast } = useToast()
  // An open confirmation closes when disconnecting is no longer allowed.
  if (confirmOpen && disabled) setConfirmOpen(false)
  // The answer must not move a user who has left in the meantime.
  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  async function handleConnect() {
    try {
      // Unlike the callbacks of mutate, this also answers after the page is gone.
      const res = await connect.mutateAsync(serverId)
      if (!mounted.current) {
        toast({ variant: 'info', message: `Sign-in to ${serverName} was not started because you left the page.` })
      } else if (!navigateToAuthorization(res.authorization_url)) {
        toast({ variant: 'error', message: 'The server returned an invalid sign-in address.' })
      }
    } catch (err) {
      toast({ variant: 'error', message: describeOAuthApiError(err, 'Failed to start sign-in') })
    }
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
        {status !== 'connected' && isActive && (
          <Button
            size="sm"
            variant="secondary"
            onClick={() => void handleConnect()}
            loading={connect.isPending}
            disabled={lockedByLicense || disabled}
            title={lockedByLicense ? 'Requires Pro or Enterprise' : undefined}
          >
            {status === 'refresh_failed' ? 'Reconnect' : 'Connect'}
          </Button>
        )}
        {status !== 'connected' && isActive && lockedByLicense && (
          <span className="text-xs text-text-tertiary">Requires Pro or Enterprise</span>
        )}
        {status !== 'not_connected' && (
          <Button
            size="sm"
            variant="ghost"
            onClick={() => setConfirmOpen(true)}
            disabled={disconnect.isPending || disabled}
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
