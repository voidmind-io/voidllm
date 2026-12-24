import { MCPConnectionActions, MCPConnectionBadge } from '../../components/features/MCPConnectionControls'
import { MCPOAuthDiscoveryInfo } from '../../components/features/MCPOAuthDiscoveryInfo'
import { Button } from '../../components/ui/Button'
import { useSharedOAuthUserAllowed } from '../../hooks/useLicense'
import { describeOAuthApiError, useDiscoverMCPServerOAuth, useMCPOAuthConnection } from '../../hooks/useMCPOAuth'
import type { MCPServerResponse } from '../../hooks/useMCPServers'
import { useToast } from '../../hooks/useToast'

/** Status of the caller's account on an oauth_user server, with Connect / Disconnect. */
export function OAuthUserRowStatus({ server, disabled }: { server: MCPServerResponse; disabled?: boolean }) {
  const { data, isLoading, isError } = useMCPOAuthConnection(server.id)
  if (isLoading) {
    return <div className="h-5 w-24 rounded bg-bg-tertiary animate-pulse" />
  }
  if (isError || !data) {
    return <span className="text-xs text-text-tertiary">Status unavailable</span>
  }
  return (
    <>
      <MCPConnectionBadge status={data.status} />
      <MCPConnectionActions
        serverId={server.id}
        serverName={server.name}
        status={data.status}
        scope={server.scope}
        isActive={server.is_active}
        disabled={disabled}
      />
    </>
  )
}

/** Discovery details of an oauth_user server and the Rediscover action. */
export function OAuthUserDetails({ server, canModify }: { server: MCPServerResponse; canModify: boolean }) {
  const discover = useDiscoverMCPServerOAuth()
  const sharedAllowed = useSharedOAuthUserAllowed()
  const lockedByLicense = server.scope !== 'user' && !sharedAllowed
  const { toast } = useToast()

  function handleRediscover() {
    discover.mutate(
      { serverId: server.id },
      {
        onSuccess: (res) => {
          if (res.redirect_uri_changed) {
            toast({
              variant: 'info',
              message: `Discovery updated. The redirect URI changed: register ${res.redirect_uri} with the authorization server for a manually entered client.`,
              duration: 15000,
            })
          } else {
            toast({ variant: 'success', message: 'Discovery updated' })
          }
        },
        onError: (err) => {
          toast({ variant: 'error', message: describeOAuthApiError(err, 'Discovery failed') })
        },
      },
    )
  }

  return (
    <div className="space-y-3">
      {canModify && (
        <div className="flex items-center justify-end gap-2">
          {lockedByLicense && <span className="text-xs text-text-tertiary">Requires Pro</span>}
          <Button
            size="sm"
            variant="secondary"
            onClick={handleRediscover}
            loading={discover.isPending}
            disabled={lockedByLicense || !server.is_active}
            title={lockedByLicense ? 'Requires Pro' : !server.is_active ? 'Enable the server first' : undefined}
          >
            Rediscover
          </Button>
        </div>
      )}
      {server.oauth_issuer ? (
        <MCPOAuthDiscoveryInfo
          discovery={{
            issuer: server.oauth_issuer,
            scopes: server.oauth_scopes ?? '',
            client_mode: server.oauth_client_mode ?? '',
            redirect_uri: server.oauth_redirect_uri ?? '',
          }}
          registration={server.oauth_client_registration}
        />
      ) : (
        <p className="text-xs text-text-tertiary">
          Sign-in has not been discovered yet.{canModify ? ' Run Rediscover.' : ''}
        </p>
      )}
    </div>
  )
}
