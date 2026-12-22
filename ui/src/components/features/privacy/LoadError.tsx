import { Button } from '../../ui/Button'

export interface LoadErrorProps {
  message: string
  retryLabel?: string
  onRetry: () => void
}

/** Page-level load failure with a retry. */
export function LoadError({ message, retryLabel = 'Retry', onRetry }: LoadErrorProps) {
  return (
    <div role="alert" className="rounded-lg border border-error/40 bg-bg-secondary p-8 text-center">
      <p className="mb-4 text-sm text-text-secondary">{message}</p>
      <Button variant="secondary" size="sm" onClick={onRetry}>
        {retryLabel}
      </Button>
    </div>
  )
}
