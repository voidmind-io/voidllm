import { useRef, useState } from 'react'
import { ApiError } from '../../../api/client'
import { useDeletePIIPolicy } from '../../../hooks/usePIIPolicy'
import type { PIIScope } from '../../../hooks/usePIIPolicy'
import { useToast } from '../../../hooks/useToast'
import { Button } from '../../ui/Button'
import { ConfirmDialog } from '../../ui/Dialog'
import { NOT_IN_FORCE_MESSAGE, policyErrorMessage, removalTexts } from './policyForm'

export interface RemovePolicyProps {
  scope: PIIScope
  id: string
  revision: string
  unreadable: boolean
  licensed: boolean
  orgPolicy?: 'unreadable' | 'unknown'
  /** Unsaved edits of the form, which removing drops. */
  editsHeld: boolean
  /** The button is out of sight, so the confirmation must close. */
  hidden?: boolean
  reload: () => Promise<unknown>
  /** Called with the revision that is gone. */
  onRemoved: (revision: string) => void
  onConfirm?: () => void
  onPendingChange?: (pending: boolean) => void
  /** Takes over from the toast and reload when the policy changed meanwhile. */
  onConflict?: () => void
}

/** Remove button with confirmation. It removes what was stored when the confirmation opened. */
export function RemovePolicy({
  scope,
  id,
  revision,
  unreadable,
  licensed,
  orgPolicy,
  editsHeld,
  hidden = false,
  reload,
  onRemoved,
  onConfirm,
  onPendingChange,
  onConflict,
}: RemovePolicyProps) {
  const { toast, dismiss } = useToast()
  const remove = useDeletePIIPolicy(scope, id)
  // The revision the confirmation was opened for: a later write is a conflict.
  const [confirming, setConfirming] = useState<string>()
  const errorToast = useRef<string>(undefined)
  const texts = removalTexts(scope, { unreadable, licensed, orgPolicy })
  // A confirmation must not come back by itself when the button is shown again.
  if (hidden && confirming !== undefined) setConfirming(undefined)

  async function handleRemove(expected: string) {
    onConfirm?.()
    onPendingChange?.(true)
    try {
      // Awaited, not a mutate callback: this view is gone once the policy is.
      const { applied } = await remove.mutateAsync(expected)
      setConfirming(undefined)
      onPendingChange?.(false)
      onRemoved(expected)
      toast(
        applied
          ? { variant: 'success', message: texts.removed }
          : { variant: 'info', message: NOT_IN_FORCE_MESSAGE },
      )
    } catch (err) {
      setConfirming(undefined)
      onPendingChange?.(false)
      const conflict = err instanceof ApiError && err.code === 'pii_policy_conflict'
      if (conflict && onConflict) {
        onConflict()
        return
      }
      if (conflict) await reload()
      errorToast.current = toast({
        variant: 'error',
        message: conflict ? texts.notRemoved : policyErrorMessage(err),
      })
    }
  }

  return (
    <>
      <Button
        variant="destructive"
        onClick={() => {
          if (errorToast.current !== undefined) dismiss(errorToast.current)
          setConfirming(revision)
        }}
      >
        {texts.title}
      </Button>
      <ConfirmDialog
        open={confirming !== undefined}
        onClose={() => setConfirming(undefined)}
        title={texts.title}
        description={`${texts.description}${editsHeld ? ' Unsaved changes are discarded.' : ''}`}
        confirmLabel="Remove policy"
        loading={remove.isPending}
        onConfirm={() => confirming !== undefined && void handleRemove(confirming)}
      />
    </>
  )
}
