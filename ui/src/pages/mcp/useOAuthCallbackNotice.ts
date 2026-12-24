import { useEffect, useRef } from 'react'
import { useLocation, useSearchParams } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { invalidateMCPOAuthQueries, refetchMCPOAuthConnection } from '../../hooks/useMCPOAuth'
import { useToast } from '../../hooks/useToast'
import { OAUTH_CONNECTED_MESSAGE, OAUTH_NOT_CONNECTED_MESSAGE, oauthCallbackMessage } from '../../lib/mcpOAuth'

/**
 * Handles the landing of the OAuth callback redirect
 * (/mcp-servers?oauth=connected|error&code=...&server=...): shows a toast and
 * strips the parameters so a reload does not repeat it. Returns the server the
 * last landing named, so the page can link to it.
 */
export function useOAuthCallbackNotice(): string | null {
  const [searchParams, setSearchParams] = useSearchParams()
  const location = useLocation()
  const queryClient = useQueryClient()
  const { toast } = useToast()
  // The parameter set last handled, so a re-render or a strict-mode effect
  // rerun does not repeat it while every new arrival is handled.
  const lastHandled = useRef('')
  const result = searchParams.get('oauth')
  const code = searchParams.get('code')
  const serverId = searchParams.get('server')

  useEffect(() => {
    if (result === null) {
      lastHandled.current = ''
      return
    }
    const key = `${result}|${code ?? ''}|${serverId ?? ''}`
    if (lastHandled.current === key) return
    lastHandled.current = key

    // Strip right away so a reload does not repeat the notice.
    const next = new URLSearchParams(searchParams)
    next.delete('oauth')
    next.delete('code')
    next.delete('server')
    setSearchParams(next, { replace: true, state: serverId ? { signInServer: serverId } : null })

    if (result !== 'connected') {
      toast({ variant: 'error', message: oauthCallbackMessage(code) })
      invalidateMCPOAuthQueries(queryClient)
      return
    }
    if (!serverId) {
      toast({ variant: 'info', message: OAUTH_NOT_CONNECTED_MESSAGE })
      invalidateMCPOAuthQueries(queryClient)
      return
    }
    // Confirm with the server before claiming success.
    refetchMCPOAuthConnection(queryClient, serverId)
      .then((conn) => {
        if (conn.status === 'connected') {
          toast({ variant: 'success', message: OAUTH_CONNECTED_MESSAGE })
        } else {
          toast({ variant: 'info', message: OAUTH_NOT_CONNECTED_MESSAGE })
        }
      })
      .catch(() => {
        toast({ variant: 'info', message: OAUTH_NOT_CONNECTED_MESSAGE })
      })
      .finally(() => {
        invalidateMCPOAuthQueries(queryClient)
      })
  }, [result, code, serverId, searchParams, setSearchParams, toast, queryClient])

  const state = location.state as { signInServer?: unknown } | null
  return typeof state?.signInServer === 'string' ? state.signInServer : null
}
