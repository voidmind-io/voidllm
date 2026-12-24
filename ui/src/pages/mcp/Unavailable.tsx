import { Link } from 'react-router-dom'
import { PageHeader } from '../../components/ui/PageHeader'
import { listPath } from './paths'

/** Why a server page cannot be shown, with the way back. */
export function Unavailable({ title, message }: { title: string; message: string }) {
  return (
    <>
      <PageHeader title={title} />
      <div className="rounded-lg border border-border bg-bg-secondary p-12 text-center">
        <p className="mb-4 text-sm text-text-tertiary">{message}</p>
        <Link to={listPath()} className="text-sm text-accent hover:underline">
          Back to MCP servers
        </Link>
      </div>
    </>
  )
}
