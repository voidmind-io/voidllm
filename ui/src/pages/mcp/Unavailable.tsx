import { Link } from 'react-router-dom'
import { Button } from '../../components/ui/Button'
import { PageHeader } from '../../components/ui/PageHeader'
import { useListPath } from './paths'

/** Why a server page cannot be shown, with the way back. */
export function Unavailable({ title, message, onRetry }: { title: string; message: string; onRetry?: () => void }) {
  const listPath = useListPath()
  return (
    <>
      <PageHeader title={title} />
      <div className="rounded-lg border border-border bg-bg-secondary p-12 text-center">
        <p className="mb-4 text-sm text-text-tertiary">{message}</p>
        {onRetry && (
          <div className="mb-4">
            <Button variant="secondary" size="sm" onClick={onRetry}>
              Try again
            </Button>
          </div>
        )}
        <Link to={listPath} className="text-sm text-accent hover:underline">
          Back to MCP servers
        </Link>
      </div>
    </>
  )
}
