import { useState } from 'react'
import { ApiError } from '../../api/client'
import { useSharedOAuthUserAllowed } from '../../hooks/useLicense'
import { useMCPOAuthConnection } from '../../hooks/useMCPOAuth'
import {
  isRefused,
  useAddBlocklistEntry,
  useCodeModeState,
  useMCPProtocolVersions,
  useMCPServerTools,
  useRefreshMCPServerTools,
  useRemoveBlocklistEntry,
} from '../../hooks/useMCPServers'
import type { MCPServerResponse } from '../../hooks/useMCPServers'
import { useToast } from '../../hooks/useToast'
import { cn } from '../../lib/utils'
import { IconRefresh } from './icons'

function truncateText(text: string, maxLength: number): string {
  if (text.length <= maxLength) return text
  return text.slice(0, maxLength) + '…'
}

/** Tool list of one server with refresh, and blocking for who may manage it. */
export function ServerTools({
  server,
  canModify,
  canRefresh,
  disabled,
}: {
  server: MCPServerResponse
  canModify: boolean
  canRefresh: boolean
  disabled: boolean
}) {
  const codeModeState = useCodeModeState()
  // With Code Mode off, only built-in and per-user OAuth servers can list or
  // refresh tools. An inactive server answers from what is stored either way.
  // When the flag cannot be read, the tool request itself says what is needed.
  const flag = useMCPProtocolVersions()
  const gated =
    (codeModeState === 'off' || flag.isPending) && server.source !== 'builtin' && server.auth_type !== 'oauth_user'
  const listable = !gated || !server.is_active
  const { data: answer, isPending, error, fetchStatus } = useMCPServerTools(server.id, listable)
  // Whichever request the list waits for is held until the connection is back.
  const paused = answer === undefined && (listable ? fetchStatus : flag.fetchStatus) === 'paused'
  const tools = Array.isArray(answer) ? answer : undefined
  const refused = isRefused(answer) ? answer.refused : undefined
  const code = error instanceof ApiError ? error.code : undefined
  const needsAccount = code === 'oauth_connection_required'
  const connection = useMCPOAuthConnection(server.id, needsAccount)
  const sharedAllowed = useSharedOAuthUserAllowed()
  const connectOffered = server.is_active && (server.scope === 'user' || sharedAllowed)
  const signIn = connection.data?.status
  const signInRefused = connection.error instanceof ApiError && connection.error.status === 404
  const disabledByServer = code === 'code_mode_disabled'
  const addEntry = useAddBlocklistEntry()
  const removeEntry = useRemoveBlocklistEntry()
  const refreshTools = useRefreshMCPServerTools()
  const { toast } = useToast()

  // Kept per tool: a mutation only knows about its latest call.
  const [pending, setPending] = useState<ReadonlySet<string>>(new Set())

  async function handleToggleTool(toolName: string, currentlyBlocked: boolean) {
    setPending((p) => new Set(p).add(toolName))
    const entry = { serverId: server.id, toolName }
    try {
      await (currentlyBlocked ? removeEntry.mutateAsync(entry) : addEntry.mutateAsync(entry))
      toast({ variant: 'success', message: `Tool "${toolName}" ${currentlyBlocked ? 'unblocked' : 'blocked'}` })
    } catch (err) {
      const failed = currentlyBlocked ? 'Failed to unblock tool' : 'Failed to block tool'
      toast({ variant: 'error', message: err instanceof Error ? err.message : failed })
    } finally {
      setPending((p) => new Set([...p].filter((name) => name !== toolName)))
    }
  }

  function handleRefresh() {
    refreshTools.mutate(server.id, {
      onSuccess: (result) => {
        toast({ variant: 'success', message: `Tools refreshed - ${result.tool_count} tool${result.tool_count === 1 ? '' : 's'} found` })
      },
      onError: (err) => {
        toast({
          variant: 'error',
          message: err instanceof Error ? err.message : 'Failed to refresh tools',
        })
      },
    })
  }

  const toolList = tools ?? []

  return (
    <div className="space-y-3">
      {/* Tools header */}
      <div className="flex items-center justify-between">
        <span className="text-xs font-medium uppercase tracking-wider text-text-tertiary">
          Tools
        </span>
        {!gated && canRefresh && !refused && !needsAccount && !disabledByServer && (
          <button
            type="button"
            onClick={handleRefresh}
            disabled={refreshTools.isPending || disabled}
            className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-md text-xs text-text-secondary hover:text-text-primary hover:bg-bg-tertiary transition-colors disabled:opacity-40"
          >
            <IconRefresh />
            {refreshTools.isPending ? 'Refreshing…' : 'Refresh Tools'}
          </button>
        )}
      </div>

      {!server.is_active && !refused && (
        <p className="text-xs text-text-secondary">
          This server is inactive. The stored tool list is shown without contacting the server, and it may be empty.
        </p>
      )}

      {/* Tools list */}
      {(!listable && codeModeState === 'off') || disabledByServer ? (
        <p className="text-xs text-text-tertiary py-1">Tool list needs Code Mode</p>
      ) : paused ? (
        <p role="status" className="text-xs text-text-secondary py-1">
          You appear to be offline. The tools load once the connection is back.
        </p>
      ) : refused === 403 && server.scope === 'global' ? (
        <p className="text-xs text-text-secondary py-1">
          The tools of this server are not available to you. Usually this means it is not enabled for your
          organization, team or key. An organization admin can check this.
        </p>
      ) : refused ? (
        <p className="text-xs text-text-secondary py-1">The tools of this server are not available to you.</p>
      ) : needsAccount && signIn === 'not_connected' && connectOffered ? (
        <p className="text-xs text-text-secondary py-1">
          Connect your account under Sign-in first. The tools are listed after that.
        </p>
      ) : needsAccount && signIn === 'refresh_failed' && connectOffered ? (
        <p className="text-xs text-text-secondary py-1">
          Reconnect your account under Sign-in first. The tools are listed after that.
        </p>
      ) : needsAccount && (signInRefused || (signIn && signIn !== 'connected')) ? (
        <p className="text-xs text-text-secondary py-1">
          Tools of this server are listed for each connected account, and connecting one is not available to you here.
        </p>
      ) : needsAccount && connection.isPending ? (
        <p className="text-xs text-text-secondary py-1">Tools of this server are listed for each connected account.</p>
      ) : isPending ? (
        <div aria-label="Loading tools" className="space-y-1.5">
          {[1, 2, 3].map((i) => (
            <div key={i} className="h-10 bg-bg-tertiary rounded animate-pulse" />
          ))}
        </div>
      ) : error && !tools ? (
        <p role="alert" className="text-xs text-error py-1">
          The tools could not be loaded. {error.message}
        </p>
      ) : toolList.length === 0 ? (
        <p className="text-xs text-text-tertiary py-1">
          {canRefresh && server.is_active ? 'No tools cached. Click Refresh to fetch.' : 'No tools cached.'}
        </p>
      ) : (
        <ul className="space-y-0.5">
          {toolList.map((tool) => (
            <li key={tool.name}>
              <div className="flex items-center justify-between py-2 px-3 rounded-md hover:bg-bg-tertiary transition-colors">
                <div className="flex-1 min-w-0">
                  <span className="font-mono text-sm text-text-primary">{tool.name}</span>
                  {tool.description && (
                    <p className="text-xs text-text-tertiary truncate mt-0.5">
                      {truncateText(tool.description, 80)}
                    </p>
                  )}
                </div>
                {canModify && (
                  <button
                    type="button"
                    onClick={() => void handleToggleTool(tool.name, tool.blocked)}
                    disabled={pending.has(tool.name)}
                    className={cn(
                      'ml-3 px-2 py-1 text-xs rounded-md font-medium shrink-0 transition-colors disabled:opacity-40',
                      tool.blocked
                        ? 'bg-red-500/10 text-red-400 hover:bg-red-500/20'
                        : 'text-text-tertiary hover:text-text-secondary hover:bg-bg-tertiary',
                    )}
                  >
                    {tool.blocked ? 'Blocked' : 'Block'}
                  </button>
                )}
                {!canModify && tool.blocked && (
                  <span className="ml-3 px-2 py-1 text-xs rounded-md font-medium shrink-0 bg-red-500/10 text-red-400">
                    Blocked
                  </span>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
