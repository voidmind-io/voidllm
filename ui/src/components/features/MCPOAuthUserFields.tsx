import { useEffect, useRef, useState } from 'react'
import { Button } from '../ui/Button'
import { ConfirmDialog } from '../ui/Dialog'
import { CopyButton } from '../ui/CopyButton'
import { Input } from '../ui/Input'
import { Select } from '../ui/Select'
import { MCPOAuthDiscoveryInfo } from './MCPOAuthDiscoveryInfo'
import { ApiError } from '../../api/client'
import { useCheckMCPOAuth, describeOAuthApiError } from '../../hooks/useMCPOAuth'
import type { MCPOAuthDiscovery } from '../../hooks/useMCPOAuth'

interface MCPOAuthUserFieldsProps {
  url: string
  clientId: string
  clientSecret: string
  scopes: string
  /** auto, cimd or dcr. */
  registration: string
  onRegistrationChange: (value: string) => void
  onClientIdChange: (value: string) => void
  onClientSecretChange: (value: string) => void
  onScopesChange: (value: string) => void
  clientIdError?: string
  /** Opens Advanced from the start, for a prefilled client ID that a save would send. */
  advancedInitiallyOpen?: boolean
  /** Opens Advanced, where a removed secret has to be entered again. */
  secretDropped?: boolean
  /** True when a client secret is already stored for the server being edited. */
  secretStored?: boolean
  disabled?: boolean
  /**
   * When set the client ID of a manually registered client cannot be cleared
   * with an update; this action goes back to automatic registration instead.
   */
  onResetClient?: () => void
  resetPending?: boolean
  /** True while the form has unsaved edits that the reset would drop. */
  resetDisabled?: boolean
}

/**
 * Form section for auth type "oauth_user": a "Check server" action that runs
 * discovery against the URL, and the manual client and scopes inside a
 * collapsed Advanced section.
 */
const REGISTRATION_OPTIONS = [
  { value: 'auto', label: 'Automatic (recommended)' },
  { value: 'cimd', label: 'Client metadata document' },
  { value: 'dcr', label: 'Dynamic registration' },
]

export function MCPOAuthUserFields({
  url,
  clientId,
  clientSecret,
  scopes,
  registration,
  onRegistrationChange,
  onClientIdChange,
  onClientSecretChange,
  onScopesChange,
  clientIdError,
  advancedInitiallyOpen = false,
  secretStored,
  secretDropped,
  disabled,
  onResetClient,
  resetPending,
  resetDisabled,
}: MCPOAuthUserFieldsProps) {
  const [advancedOpen, setAdvancedOpen] = useState(advancedInitiallyOpen)
  if (secretDropped && !advancedOpen) setAdvancedOpen(true)
  // An error in the collapsed section must not stay hidden.
  const showAdvanced = advancedOpen || !!clientIdError
  const [result, setResult] = useState<{ key: string; discovery: MCPOAuthDiscovery } | null>(null)
  const [checkError, setCheckError] = useState<{ key: string; message: string; issuer?: string; redirectUri?: string } | null>(null)
  // A check result only holds for the exact inputs it was run with.
  const currentKey = JSON.stringify([url.trim(), registration, clientId.trim()])
  const keyRef = useRef(currentKey)
  useEffect(() => {
    keyRef.current = currentKey
  }, [currentKey])
  const [resetOpen, setResetOpen] = useState(false)
  const check = useCheckMCPOAuth()
  // An open confirmation closes when the reset is no longer allowed.
  if (resetOpen && (disabled || resetDisabled)) setResetOpen(false)

  function handleCheck() {
    setResult(null)
    setCheckError(null)
    const checked = url.trim()
    const key = currentKey
    if (!checked) {
      setCheckError({ key, message: 'Enter the server URL first.' })
      return
    }
    check.mutate({ url: checked, registration, clientId: clientId.trim() || undefined }, {
      onSuccess: (res) => {
        if (keyRef.current === key) setResult({ key, discovery: res })
      },
      onError: (err) => {
        if (keyRef.current !== key) return
        const details = err instanceof ApiError && err.code === 'oauth_client_required' ? err.details : undefined
        setCheckError({
          key,
          message: describeOAuthApiError(err, 'Check failed'),
          issuer: details?.issuer,
          redirectUri: details?.redirect_uri,
        })
      },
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
      {checkError && checkError.key === currentKey && (
        <div className="space-y-2">
          <p role="alert" className="text-xs text-error">
            {checkError.message}
          </p>
          {checkError.redirectUri && (
            <div className="rounded-lg border border-border bg-bg-tertiary p-3 space-y-2" data-testid="oauth-register-hint">
              <p className="text-xs text-text-secondary">
                Register this redirect URI with the provider, then enter the client ID under Advanced.
              </p>
              {checkError.issuer && (
                <p className="text-xs text-text-tertiary break-all">Issuer: {checkError.issuer}</p>
              )}
              <span className="inline-flex items-center gap-2">
                <span className="font-mono text-xs text-text-primary break-all">{checkError.redirectUri}</span>
                <CopyButton text={checkError.redirectUri} />
              </span>
            </div>
          )}
        </div>
      )}
      {result && result.key === currentKey && <MCPOAuthDiscoveryInfo discovery={result.discovery} requestedRegistration={registration} />}

      <div>
        <button
          type="button"
          onClick={() => setAdvancedOpen(!showAdvanced)}
          aria-expanded={showAdvanced}
          className="text-xs font-medium text-text-secondary hover:text-text-primary transition-colors"
        >
          {showAdvanced ? 'Hide advanced' : 'Advanced'}
        </button>
        {showAdvanced && (
          <div className="mt-3 space-y-4">
            <div>
              <Select
                label="Client registration"
                options={REGISTRATION_OPTIONS}
                value={registration}
                onChange={onRegistrationChange}
                disabled={disabled}
              />
              <p className="text-xs text-text-tertiary mt-1">
                Automatic uses the metadata document when this VoidLLM is publicly reachable, otherwise dynamic registration.
              </p>
            </div>
            <Input
              label="Client ID"
              value={clientId}
              onChange={(e) => onClientIdChange(e.target.value)}
              description="Only for a client you registered with the authorization server yourself. Leave empty to let VoidLLM register automatically."
              error={clientIdError}
              disabled={disabled}
            />
            {onResetClient && (
              <div>
                <Button variant="secondary" size="sm" onClick={() => setResetOpen(true)} disabled={disabled || resetPending || resetDisabled}>
                  Use automatic client registration
                </Button>
                <p className="text-xs text-text-tertiary mt-1">
                  {resetDisabled
                    ? 'Save or discard your other changes first.'
                    : 'Removes the client ID and secret you entered and lets VoidLLM identify itself again.'}
                </p>
              </div>
            )}
            <Input
              label="Client Secret"
              type="password"
              autoComplete="new-password"
              data-secret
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
      {onResetClient && (
        <ConfirmDialog
          open={resetOpen}
          onClose={() => setResetOpen(false)}
          onConfirm={() => {
            setResetOpen(false)
            onResetClient()
          }}
          title="Use automatic client registration"
          description="The client ID and secret you entered are removed. Users may have to sign in again."
          confirmLabel="Remove client"
          loading={resetPending}
        />
      )}
    </div>
  )
}
