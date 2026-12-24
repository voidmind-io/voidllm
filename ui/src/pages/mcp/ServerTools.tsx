import { useState } from 'react'
import { ApiError } from '../../api/client'
import {
  useAddBlocklistEntry,
  useCodeModeState,
  useMCPServerTools,
  useRefreshMCPServerTools,
  useRemoveBlocklistEntry,
} from '../../hooks/useMCPServers'
import type { MCPServerResponse } from '../../hooks/useMCPServers'
import { useToast } from '../../hooks/useToast'
import { cn } from '../../lib/utils'
import { IconRefresh } from './icons'
import { useMCPServerRights } from './useMCPServerAccess'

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
  // Unless Code Mode is known to be on, only built-in and per-user OAuth servers can list or refresh tools.
  const toolsNeedCodeMode = codeModeState !== 'on' && server.source !== 'builtin' && server.auth_type !== 'oauth_user'
  const { data: tools, isLoading: toolsLoading, error: toolsError } = useMCPServerTools(server.id, !toolsNeedCodeMode)
  const addEntry = useAddBlocklistEntry()
  const removeEntry = useRemoveBlocklistEntry()
  const refreshTools = useRefreshMCPServerTools()
  const { toast } = useToast()
  const { isOrgAdmin } = useMCPServerRights()
  const refused = toolsError instanceof ApiError ? toolsError : undefined
  // A global server answers 403 to callers without an access grant.
  const notEnabled = server.scope === 'global' && refused?.status === 403
  // Per-user listings need a connected account, which this caller cannot make (see OAuthUserRowStatus).
  const needsAdminSignIn = server.scope === 'team' && !isOrgAdmin && refused?.code === 'oauth_connection_required'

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
        {!toolsNeedCodeMode && canRefresh && !notEnabled && (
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

      {!server.is_active && !toolsNeedCodeMode && !notEnabled && (
        <p className="text-xs text-text-secondary">
          This server is inactive. The stored tool list is shown without contacting the server, and it may be empty.
        </p>
      )}

      {/* Tools list */}
      {toolsNeedCodeMode ? (
        <p className="text-xs text-text-tertiary py-1">Tool list needs Code Mode</p>
      ) : toolsLoading ? (
        <div className="space-y-1.5">
          {[1, 2, 3].map((i) => (
            <div key={i} className="h-10 bg-bg-tertiary rounded animate-pulse" />
          ))}
        </div>
      ) : notEnabled ? (
        <p className="text-xs text-text-secondary py-1">
          This server is not enabled for your organization, team or key, so its tools are not shown.
        </p>
      ) : needsAdminSignIn ? (
        <p className="text-xs text-text-secondary py-1">
          Tools of this server are listed for each connected account, so they cannot be shown to you here.
        </p>
      ) : toolsError && !tools ? (
        <p role="alert" className="text-xs text-error py-1">
          The tools could not be loaded. {toolsError.message}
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
