import { ApiError } from '../../api/client'
import { MCPConnectionActions, MCPConnectionBadge } from '../../components/features/MCPConnectionControls'
import { MCPOAuthDiscoveryInfo } from '../../components/features/MCPOAuthDiscoveryInfo'
import { Button } from '../../components/ui/Button'
import { useSharedOAuthUserAllowed } from '../../hooks/useLicense'
import { describeOAuthApiError, useDiscoverMCPServerOAuth, useMCPOAuthConnection } from '../../hooks/useMCPOAuth'
import type { MCPServerResponse } from '../../hooks/useMCPServers'
import { useToast } from '../../hooks/useToast'
import { useMCPServerRights } from './useMCPServerAccess'

/** Status of the caller's account on an oauth_user server, with Connect / Disconnect. */
export function OAuthUserRowStatus({ server, disabled }: { server: MCPServerResponse; disabled?: boolean }) {
  const { data, isLoading, isError, error, fetchStatus } = useMCPOAuthConnection(server.id)
  const { isOrgAdmin, isSystemAdmin } = useMCPServerRights()
  if (isLoading) {
    return <div className="h-5 w-24 rounded bg-bg-tertiary animate-pulse" />
  }
  // The sign-in routes answer 404 for a team server to everyone below org admin
  // who is not a member of that team (with a key bound to a team: of that team
  // only).
  const refused = error instanceof ApiError && error.status === 404
  if (server.scope === 'team' && !isOrgAdmin && refused) {
    return (
      <span className="block max-w-xs text-xs text-text-secondary">
        Connecting an account to this team server is not available to you. Only members of the team and organization
        admins can do that; ask a team admin or an organization admin.
      </span>
    )
  }
  // A global server without an access grant answers 404 as well.
  if (server.scope === 'global' && !isSystemAdmin && refused) {
    return (
      <span className="block max-w-xs text-xs text-text-secondary">
        Connecting an account to this server is not available to you. Usually this means it is not enabled for your
        organization, team or key; ask an organization admin.
      </span>
    )
  }
  if (!data && fetchStatus === 'paused') {
    return <span className="text-xs text-text-secondary">You appear to be offline.</span>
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
      {server.scope === 'team' && data.status === 'connected' && (
        <span className="block max-w-xs text-xs text-text-secondary">
          To call this server, use an API key bound to its team.
        </span>
      )}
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
          {lockedByLicense && <span className="text-xs text-text-tertiary">Requires Pro or Enterprise</span>}
          <Button
            size="sm"
            variant="secondary"
            onClick={handleRediscover}
            loading={discover.isPending}
            disabled={lockedByLicense || !server.is_active}
            title={lockedByLicense ? 'Requires Pro or Enterprise' : !server.is_active ? 'Enable the server first' : undefined}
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
