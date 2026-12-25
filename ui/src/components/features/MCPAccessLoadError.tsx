import { ApiError } from '../../api/client'
import { LoadError } from './privacy/LoadError'

export interface MCPAccessLoadErrorProps {
  error: Error
  onRetry: () => void
}

/** Why an MCP allowlist is missing. A refusal offers no retry, which could not help. */
export function MCPAccessLoadError({ error, onRetry }: MCPAccessLoadErrorProps) {
  if (error instanceof ApiError && error.status === 403) {
    return (
      <p role="alert" className="px-4 py-8 text-center text-sm text-text-secondary">
        You are not allowed to read this MCP access.
      </p>
    )
  }
  return <LoadError message="Failed to load the MCP access." onRetry={onRetry} />
}
