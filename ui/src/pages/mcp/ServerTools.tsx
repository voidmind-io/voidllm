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

function truncateText(text: string, maxLength: number): string {
  if (text.length <= maxLength) return text
  return text.slice(0, maxLength) + '…'
}

/** Tool list of one server with refresh, and blocking for who may manage it. */
export function ServerTools({ server, canModify }: { server: MCPServerResponse; canModify: boolean }) {
  const codeModeState = useCodeModeState()
  // Unless Code Mode is known to be on, only built-in and per-user OAuth servers can list or refresh tools.
  const toolsNeedCodeMode = codeModeState !== 'on' && server.source !== 'builtin' && server.auth_type !== 'oauth_user'
  const { data: tools, isLoading: toolsLoading } = useMCPServerTools(server.id, !toolsNeedCodeMode)
  const addEntry = useAddBlocklistEntry()
  const removeEntry = useRemoveBlocklistEntry()
  const refreshTools = useRefreshMCPServerTools()
  const { toast } = useToast()

  function handleToggleTool(toolName: string, currentlyBlocked: boolean) {
    if (currentlyBlocked) {
      removeEntry.mutate(
        { serverId: server.id, toolName },
        {
          onSuccess: () => {
            toast({ variant: 'success', message: `Tool "${toolName}" unblocked` })
          },
          onError: (err) => {
            toast({
              variant: 'error',
              message: err instanceof Error ? err.message : 'Failed to unblock tool',
            })
          },
        },
      )
    } else {
      addEntry.mutate(
        { serverId: server.id, toolName },
        {
          onSuccess: () => {
            toast({ variant: 'success', message: `Tool "${toolName}" blocked` })
          },
          onError: (err) => {
            toast({
              variant: 'error',
              message: err instanceof Error ? err.message : 'Failed to block tool',
            })
          },
        },
      )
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

  function isToolPending(toolName: string): boolean {
    const addPending = addEntry.isPending && addEntry.variables?.toolName === toolName
    const removePending = removeEntry.isPending && removeEntry.variables?.toolName === toolName
    return addPending || removePending
  }

  return (
    <div className="space-y-3">
      {/* Tools header */}
      <div className="flex items-center justify-between">
        <span className="text-xs font-medium uppercase tracking-wider text-text-tertiary">
          Tools
        </span>
        {!toolsNeedCodeMode && (
          <button
            type="button"
            onClick={handleRefresh}
            disabled={refreshTools.isPending}
            className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-md text-xs text-text-secondary hover:text-text-primary hover:bg-bg-tertiary transition-colors disabled:opacity-40"
          >
            <IconRefresh />
            {refreshTools.isPending ? 'Refreshing…' : 'Refresh Tools'}
          </button>
        )}
      </div>

      {/* Tools list */}
      {toolsNeedCodeMode ? (
        <p className="text-xs text-text-tertiary py-1">Tool list needs Code Mode</p>
      ) : toolsLoading ? (
        <div className="space-y-1.5">
          {[1, 2, 3].map((i) => (
            <div key={i} className="h-10 bg-bg-tertiary rounded animate-pulse" />
          ))}
        </div>
      ) : toolList.length === 0 ? (
        <p className="text-xs text-text-tertiary py-1">
          No tools cached. Click Refresh to fetch.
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
                    onClick={() => handleToggleTool(tool.name, tool.blocked)}
                    disabled={isToolPending(tool.name)}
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
