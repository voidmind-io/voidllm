import { useTestMCPServer, useToggleMCPServer, useUpdateMCPServer } from '../../hooks/useMCPServers'
import type { MCPServerResponse } from '../../hooks/useMCPServers'
import { useToast } from '../../hooks/useToast'

/** The immediate actions offered in the list and on the server page. */
export function useServerActions() {
  const toggleServer = useToggleMCPServer()
  const updateServer = useUpdateMCPServer({ networkMode: 'always' })
  const testServer = useTestMCPServer()
  const { toast, update } = useToast()

  return {
    setActive(server: MCPServerResponse, activate: boolean) {
      toggleServer.mutate(
        { serverId: server.id, activate },
        {
          onError: (err) => {
            toast({
              variant: 'error',
              message: err instanceof Error ? err.message : 'Failed to update server status',
            })
          },
        },
      )
    },
    setCodeMode(server: MCPServerResponse, enabled: boolean) {
      updateServer.mutate(
        { serverId: server.id, params: { code_mode_enabled: enabled } },
        {
          onError: (err) => {
            toast({
              variant: 'error',
              message: err instanceof Error ? err.message : 'Failed to update code mode',
            })
          },
        },
      )
    },
    test(server: MCPServerResponse) {
      const tid = toast({ variant: 'info', message: `Testing connection to ${server.name}...`, duration: 60000 })
      testServer.mutate(server.id, {
        onSuccess: (result) => {
          if (result.success) {
            const toolCount = result.tools != null ? ` (${result.tools} tools)` : ''
            update(tid, { variant: 'success', message: `Connection successful${toolCount}` })
          } else {
            update(tid, { variant: 'error', message: result.error ?? 'Connection test failed' })
          }
        },
        onError: (err) => {
          update(tid, { variant: 'error', message: err instanceof Error ? err.message : 'Connection test failed' })
        },
      })
    },
    togglePending: (id: string) => toggleServer.isPending && toggleServer.variables?.serverId === id,
    codeModePending: (id: string) => updateServer.isPending && updateServer.variables?.serverId === id,
    testPending: (id: string) => testServer.isPending && testServer.variables === id,
  }
}
