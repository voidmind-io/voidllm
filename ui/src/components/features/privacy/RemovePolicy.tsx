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
  orgUnreadable: boolean
  /** Edits of a form that is kept out of sight, which removing drops. */
  editsHeld: boolean
  reload: () => Promise<unknown>
  onRemoved: () => void
}

/** Remove button with confirmation, for the views without an editable stored policy. */
export function RemovePolicy({
  scope,
  id,
  revision,
  unreadable,
  licensed,
  orgUnreadable,
  editsHeld,
  reload,
  onRemoved,
}: RemovePolicyProps) {
  const { toast, dismiss } = useToast()
  const remove = useDeletePIIPolicy(scope, id)
  // The revision the confirmation was opened for: a later write is a conflict.
  const [confirming, setConfirming] = useState<string>()
  const errorToast = useRef<string>(undefined)
  const texts = removalTexts(scope, { unreadable, licensed, orgUnreadable })

  async function handleRemove(expected: string) {
    try {
      // Awaited, not a mutate callback: this view is gone once the policy is.
      const { applied } = await remove.mutateAsync(expected)
      setConfirming(undefined)
      onRemoved()
      toast(
        applied
          ? { variant: 'success', message: texts.removed }
          : { variant: 'info', message: NOT_IN_FORCE_MESSAGE },
      )
    } catch (err) {
      setConfirming(undefined)
      const conflict = err instanceof ApiError && err.code === 'pii_policy_conflict'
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
