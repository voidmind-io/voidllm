import { useState } from 'react'
import { Button } from '../ui/Button'
import { Input } from '../ui/Input'
import { MCPOAuthDiscoveryInfo } from './MCPOAuthDiscoveryInfo'
import { useCheckMCPOAuth, describeOAuthApiError } from '../../hooks/useMCPOAuth'
import type { MCPOAuthDiscovery } from '../../hooks/useMCPOAuth'

interface MCPOAuthUserFieldsProps {
  url: string
  clientId: string
  clientSecret: string
  scopes: string
  onClientIdChange: (value: string) => void
  onClientSecretChange: (value: string) => void
  onScopesChange: (value: string) => void
  clientIdError?: string
  /** True when a client secret is already stored for the server being edited. */
  secretStored?: boolean
  disabled?: boolean
}

/**
 * Form section for auth type "oauth_user": a "Check server" action that runs
 * discovery against the URL, and the manual client and scopes inside a
 * collapsed Advanced section.
 */
export function MCPOAuthUserFields({
  url,
  clientId,
  clientSecret,
  scopes,
  onClientIdChange,
  onClientSecretChange,
  onScopesChange,
  clientIdError,
  secretStored,
  disabled,
}: MCPOAuthUserFieldsProps) {
  const [advancedOpen, setAdvancedOpen] = useState(false)
  const [result, setResult] = useState<MCPOAuthDiscovery | null>(null)
  const [checkError, setCheckError] = useState<string | null>(null)
  const check = useCheckMCPOAuth()

  function handleCheck() {
    setResult(null)
    setCheckError(null)
    if (!url.trim()) {
      setCheckError('Enter the server URL first.')
      return
    }
    check.mutate(url.trim(), {
      onSuccess: (res) => setResult(res),
      onError: (err) => setCheckError(describeOAuthApiError(err, 'Check failed')),
    })
  }

  return (
    <div className="space-y-3">
      <p className="text-xs text-text-tertiary leading-relaxed">
        Each user signs in with their own account on the upstream server. No shared credential is
        stored. VoidLLM discovers the sign-in endpoints from the server URL.
      </p>
      <div>
        <Button variant="secondary" size="sm" onClick={handleCheck} loading={check.isPending} disabled={disabled}>
          Check server
        </Button>
      </div>
      {checkError && (
        <p role="alert" className="text-xs text-error">
          {checkError}
        </p>
      )}
      {result && <MCPOAuthDiscoveryInfo discovery={result} />}

      <div>
        <button
          type="button"
          onClick={() => setAdvancedOpen((v) => !v)}
          aria-expanded={advancedOpen}
          className="text-xs font-medium text-text-secondary hover:text-text-primary transition-colors"
        >
          {advancedOpen ? 'Hide advanced' : 'Advanced'}
        </button>
        {advancedOpen && (
          <div className="mt-3 space-y-4">
            <Input
              label="Client ID"
              value={clientId}
              onChange={(e) => onClientIdChange(e.target.value)}
              description="Only for a client you registered with the authorization server yourself. Leave empty to let VoidLLM register automatically."
              error={clientIdError}
              disabled={disabled}
            />
            <Input
              label="Client Secret"
              type="password"
              value={clientSecret}
              onChange={(e) => onClientSecretChange(e.target.value)}
              placeholder={secretStored ? 'Leave empty to keep current' : 'Encrypted at rest, never shown again'}
              disabled={disabled}
            />
            <Input
              label="Scopes"
              value={scopes}
              onChange={(e) => onScopesChange(e.target.value)}
              placeholder="read write"
              description="Space-separated. Leave empty to use the scopes the server advertises."
              disabled={disabled}
            />
          </div>
        )}
      </div>
    </div>
  )
}
