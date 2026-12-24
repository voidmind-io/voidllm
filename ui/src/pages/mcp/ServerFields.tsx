import { useMemo, type ReactNode } from 'react'
import { MCPOAuthUserFields } from '../../components/features/MCPOAuthUserFields'
import { Input } from '../../components/ui/Input'
import { Select } from '../../components/ui/Select'
import TabSwitcher from '../../components/ui/TabSwitcher'
import { useSharedOAuthUserAllowed } from '../../hooks/useLicense'
import { protocolVersionOptions, useMCPProtocolVersions } from '../../hooks/useMCPServers'
import type { MCPServerResponse } from '../../hooks/useMCPServers'
import { credentialState, type ServerErrors, type ServerValues, type SetServerValue } from './serverForm'

const AUTH_TYPE_OPTIONS = [
  { value: 'none', label: 'None' },
  { value: 'bearer', label: 'Bearer Token' },
  { value: 'header', label: 'Custom Header' },
  { value: 'oauth', label: 'OAuth (Client Credentials)' },
  { value: 'oauth_user', label: 'Sign in with OAuth (each user)' },
]

/**
 * Tabs for the auth type. Personal servers cannot use the shared client
 * credentials flow; per-user sign-in on shared scopes needs a Pro or Enterprise license.
 */
function authTabsFor(personal: boolean, sharedOAuthUserAllowed: boolean) {
  return (personal ? AUTH_TYPE_OPTIONS.filter((o) => o.value !== 'oauth') : AUTH_TYPE_OPTIONS).map((o) => {
    const locked = o.value === 'oauth_user' && !personal && !sharedOAuthUserAllowed
    return {
      key: o.value,
      label: locked ? `${o.label} (Requires Pro or Enterprise)` : o.label,
      disabled: locked,
      title: locked ? 'Per-user sign-in on shared servers requires a Pro or Enterprise license' : undefined,
    }
  })
}

interface FieldsProps {
  values: ServerValues
  set: SetServerValue
  errors: ServerErrors
  disabled: boolean
  /** Called when the URL or token URL field is left. */
  onDestinationBlur: () => void
}

export function GeneralFields({
  values,
  set,
  errors,
  disabled,
  creating,
  scopeFields,
  onDestinationBlur,
}: FieldsProps & { creating?: boolean; scopeFields?: ReactNode }) {
  const { data: protocolVersions } = useMCPProtocolVersions()
  const protocolOptions = useMemo(
    () => protocolVersionOptions(protocolVersions?.supported_protocol_versions, values.protocolVersion),
    [protocolVersions, values.protocolVersion],
  )
  return (
    <>
      {scopeFields}
      <Input
        label="Name"
        value={values.name}
        onChange={(e) => set('name', e.target.value)}
        placeholder="e.g. GitHub MCP"
        error={errors.name}
        disabled={disabled}
      />
      <Input
        label="Alias"
        value={values.alias}
        onChange={(e) => set('alias', e.target.value)}
        placeholder="my-github-mcp"
        description={creating ? 'Used to reference this server in tool configurations. Must be unique.' : undefined}
        error={errors.alias}
        disabled={disabled}
      />
      <Input
        label="URL"
        value={values.url}
        onChange={(e) => set('url', e.target.value)}
        onBlur={onDestinationBlur}
        placeholder="https://mcp.example.com/sse"
        error={errors.url}
        disabled={disabled}
      />
      <Select
        label="Protocol Version"
        options={protocolOptions}
        value={values.protocolVersion}
        onChange={(v) => set('protocolVersion', v)}
        disabled={disabled}
      />
      <p className="text-xs text-text-tertiary -mt-2">
        VoidLLM auto-detects which MCP revision this server speaks. Only override this if
        auto-detection misidentifies this specific server.
      </p>
    </>
  )
}

export interface OAuthReset {
  run: () => void
  pending: boolean
  disabled: boolean
}

export function AuthFields({
  values,
  set,
  errors,
  disabled,
  onAuthTypeChange,
  server,
  reset,
  onDestinationBlur,
  secretDropped,
}: FieldsProps & {
  onAuthTypeChange: (authType: string) => void
  /** The stored server when editing; absent on create. */
  server?: MCPServerResponse
  /** Goes back to automatic client registration. */
  reset?: OAuthReset
  /** A typed secret was removed, so its field has to be on screen. */
  secretDropped: boolean
}) {
  const sharedOAuthUserAllowed = useSharedOAuthUserAllowed()
  const { authType } = values
  const personal = values.scope === 'user'
  const credentials = server ? credentialState(values, server) : undefined

  /** Placeholder and help text of a stored secret; a new server has none. */
  function secretHints(kept: boolean, noun: 'token' | 'secret') {
    if (!credentials) return { placeholder: 'Encrypted at rest, never shown again' }
    if (kept && !credentials.destinationChanged) {
      return {
        placeholder: 'Leave empty to keep current',
        description: `Leave empty to keep current ${noun}. Enter a new value to replace.`,
      }
    }
    if (credentials.destinationChanged) {
      return {
        placeholder: `Enter the ${noun} for the new destination`,
        description: `Enter the ${noun} for the new destination.`,
      }
    }
    return { placeholder: `Enter the ${noun}`, description: `Enter the ${noun} for this server.` }
  }

  return (
    <>
      <div>
        <label className="block text-xs font-medium tracking-wider uppercase text-text-tertiary mb-2">Auth Type</label>
        <TabSwitcher
          tabs={authTabsFor(personal, sharedOAuthUserAllowed)}
          activeKey={authType}
          onChange={onAuthTypeChange}
          disabled={disabled}
          className="mb-0 flex-wrap"
        />
      </div>
      {authType !== 'none' && authType !== 'oauth_user' && !personal && (
        <div className="flex items-start gap-3 p-3 rounded-lg bg-warning/10 border border-warning/20">
          <svg className="w-4 h-4 text-warning shrink-0 mt-0.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
            <path strokeLinecap="round" strokeLinejoin="round" d="M12 9v2m0 4h.01M12 3l9.5 16.5H2.5L12 3z" />
          </svg>
          <p className="text-xs text-warning leading-relaxed">
            Credentials configured here are shared across all users with access to this server. Use service accounts or application credentials, not personal tokens.
          </p>
        </div>
      )}
      {credentials?.removed && (
        <p role="status" className="text-xs text-warning leading-relaxed">
          {authType === 'none'
            ? 'Stored credentials are removed when you save.'
            : 'Stored credentials are removed unless you enter them again.'}
        </p>
      )}
      {(authType === 'bearer' || authType === 'header') && (
        <Input
          label="Auth Token"
          type="password"
          autoComplete="new-password"
          data-secret
          value={values.authToken}
          onChange={(e) => set('authToken', e.target.value)}
          {...secretHints(credentials?.tokenKept ?? false, 'token')}
          disabled={disabled}
        />
      )}
      {authType === 'header' && (
        <Input
          label="Header Name"
          value={values.authHeader}
          onChange={(e) => set('authHeader', e.target.value)}
          placeholder="X-API-Key"
          error={errors.auth_header}
          disabled={disabled}
        />
      )}
      {authType === 'oauth_user' && (
        <MCPOAuthUserFields
          url={values.url}
          clientId={values.clientId}
          clientSecret={values.clientSecret}
          scopes={values.scopes}
          registration={values.registration}
          onRegistrationChange={(v) => set('registration', v)}
          onClientIdChange={(v) => set('clientId', v)}
          onClientSecretChange={(v) => set('clientSecret', v)}
          onScopesChange={(v) => set('scopes', v)}
          clientIdError={errors.oauth_client_id}
          // A client ID kept from another auth type is sent with the save, so it must be on screen.
          advancedInitiallyOpen={!!server && server.auth_type !== 'oauth_user' && values.clientId.trim() !== ''}
          secretStored={server?.has_oauth_client_secret === true}
          secretDropped={secretDropped}
          disabled={disabled}
          onResetClient={reset?.run}
          resetPending={reset?.pending}
          resetDisabled={reset?.disabled}
        />
      )}
      {authType === 'oauth' && (
        <>
          <Input
            label="Token URL"
            value={values.tokenUrl}
            onChange={(e) => set('tokenUrl', e.target.value)}
            onBlur={onDestinationBlur}
            error={errors.oauth_token_url}
            placeholder="https://auth.example.com/oauth/token"
            disabled={disabled}
          />
          <Input
            label="Client ID"
            value={values.clientId}
            onChange={(e) => set('clientId', e.target.value)}
            error={errors.oauth_client_id}
            disabled={disabled}
          />
          <Input
            label="Client Secret"
            type="password"
            autoComplete="new-password"
            data-secret
            value={values.clientSecret}
            onChange={(e) => set('clientSecret', e.target.value)}
            {...secretHints(credentials?.secretKept ?? false, 'secret')}
            error={errors.oauth_client_secret}
            disabled={disabled}
          />
          <Input
            label="Scopes"
            value={values.scopes}
            onChange={(e) => set('scopes', e.target.value)}
            placeholder="read write"
            description="Space-separated"
            disabled={disabled}
          />
        </>
      )}
    </>
  )
}
