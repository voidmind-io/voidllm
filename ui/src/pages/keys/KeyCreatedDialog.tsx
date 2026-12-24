import { useEffect } from 'react'
import { Button } from '../../components/ui/Button'
import { CopyButton } from '../../components/ui/CopyButton'
import { Dialog } from '../../components/ui/Dialog'
import type { CreatedSecret } from '../../hooks/useAPIKeys'
import { formatDate } from '../../lib/utils'
import { IconCheckCircle } from './icons'

/** Shows a new key once. Only its buttons close it. */
export function KeyCreatedDialog({ secret, onClose }: { secret: CreatedSecret | null; onClose: () => void }) {
  const open = secret !== null
  const restriction = secret?.restriction
  // Also when the session has ended, which the unsaved-changes guard lets pass:
  // the redirect of a refused request would take the key with it.
  useEffect(() => {
    if (!open) return
    const warn = (event: BeforeUnloadEvent) => event.preventDefault()
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [open])

  return (
    <Dialog open={open} onClose={onClose} title="Key Created Successfully" dismissible={false}>
      <div className="space-y-5">
        <div className="flex justify-center">
          <span className="flex h-14 w-14 items-center justify-center rounded-full bg-success/10">
            <IconCheckCircle className="h-7 w-7 text-success" />
          </span>
        </div>

        {restriction?.state === 'pending' && (
          <p role="status" className="rounded-lg border border-border bg-bg-tertiary px-3 py-2.5 text-xs text-text-secondary">
            Restricting the key... It is not restricted yet.
          </p>
        )}
        {restriction?.state === 'restricted' && (
          <p role="status" className="rounded-lg border border-success/30 bg-success/10 px-3 py-2.5 text-xs text-success">
            The key is restricted to the selected models.
          </p>
        )}
        {restriction?.state === 'failed' && (
          <div role="alert" className="rounded-lg border border-error/40 bg-error/10 px-3 py-2.5 text-xs text-error">
            <p className="font-semibold">
              {restriction.unknown
                ? 'This key may not be restricted to the selected models, check the key page.'
                : 'This key is NOT restricted to the selected models.'}
            </p>
            <p className="mt-1">
              {restriction.unknown
                ? `No answer confirmed the restriction: ${restriction.reason}. Look at its model access before you hand the key out.`
                : `The restriction could not be saved: ${restriction.reason}. Set it again on the key page before you hand the key out.`}
            </p>
          </div>
        )}

        <div className="flex items-start gap-2.5 rounded-lg border border-warning/25 bg-warning/5 px-3 py-2.5">
          <svg
            className="mt-0.5 h-4 w-4 shrink-0 text-warning"
            fill="none"
            viewBox="0 0 24 24"
            stroke="currentColor"
            strokeWidth={2}
            aria-hidden="true"
          >
            <path
              strokeLinecap="round"
              strokeLinejoin="round"
              d="M12 9v2m0 4h.01M10.29 3.86L1.82 18a2 2 0 001.71 3h16.94a2 2 0 001.71-3L13.71 3.86a2 2 0 00-3.42 0z"
            />
          </svg>
          <span className="text-xs leading-relaxed text-warning">
            Copy this key now. You won&apos;t be able to see it again.
          </span>
        </div>

        <div className="rounded-lg border border-border bg-bg-primary px-4 py-3">
          <p className="break-all font-mono text-sm leading-relaxed text-text-primary">{secret?.key}</p>
        </div>

        {secret?.expiresAt && (
          <p className="text-xs text-text-tertiary">Expires {formatDate(secret.expiresAt)}</p>
        )}

        <div className="flex items-center justify-end gap-2">
          <CopyButton text={secret?.key ?? ''} label="Copy Key" copiedLabel="Copied!" />
          <Button onClick={onClose} disabled={restriction?.state === 'pending'}>
            Done
          </Button>
        </div>
      </div>
    </Dialog>
  )
}
