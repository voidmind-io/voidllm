import { ApiError } from '../../api/client'
import { LoadError } from './privacy/LoadError'

export interface ModelsLoadErrorProps {
  error: Error | null
  onRetry: () => void
}

/** Why the list of models is missing. A refusal offers no retry, which could not help. */
export function ModelsLoadError({ error, onRetry }: ModelsLoadErrorProps) {
  if (error instanceof ApiError && error.status === 403) {
    return (
      <p role="alert" className="px-4 py-8 text-center text-sm text-text-secondary">
        Only system admins can read the list of models.
      </p>
    )
  }
  return <LoadError message="Failed to load the models." onRetry={onRetry} />
}
