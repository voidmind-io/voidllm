import { CopyButton } from '../ui/CopyButton'
import type { MCPOAuthDiscovery } from '../../hooks/useMCPOAuth'

const CLIENT_MODE_LABELS: Record<string, string> = {
  cimd: 'Client ID metadata document (automatic)',
  dcr: 'Dynamic client registration (automatic)',
  manual: 'Client registered by hand',
}

function InfoRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div>
      <p className="text-[10px] font-medium tracking-widest uppercase text-text-tertiary">{label}</p>
      <div className="text-sm text-text-primary break-all">{children}</div>
    </div>
  )
}

interface MCPOAuthDiscoveryInfoProps {
  discovery: Pick<MCPOAuthDiscovery, 'issuer' | 'scopes' | 'client_mode' | 'redirect_uri'>
}

/** Shows what discovery found: issuer, scopes, client mode and the redirect URI to register. */
export function MCPOAuthDiscoveryInfo({ discovery }: MCPOAuthDiscoveryInfoProps) {
  return (
    <div className="rounded-lg border border-border bg-bg-tertiary p-3 space-y-3" data-testid="oauth-discovery">
      <InfoRow label="Issuer">{discovery.issuer}</InfoRow>
      <InfoRow label="Scopes">{discovery.scopes ? discovery.scopes : 'None requested'}</InfoRow>
      <InfoRow label="Client mode">
        {CLIENT_MODE_LABELS[discovery.client_mode] ?? discovery.client_mode}
        <span className="ml-2 font-mono text-xs text-text-tertiary">{discovery.client_mode}</span>
      </InfoRow>
      <InfoRow label="Redirect URI">
        <span className="inline-flex items-center gap-2">
          <span className="font-mono text-xs">{discovery.redirect_uri}</span>
          <CopyButton text={discovery.redirect_uri} />
        </span>
        {discovery.client_mode === 'manual' && (
          <p className="text-xs text-text-tertiary mt-1">
            Register this redirect URI with the authorization server for your client.
          </p>
        )}
      </InfoRow>
    </div>
  )
}
