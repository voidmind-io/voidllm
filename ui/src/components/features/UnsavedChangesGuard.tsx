import { useUnsavedChanges } from '../../hooks/useUnsavedChanges'
import { ConfirmDialog } from '../ui/Dialog'

/** Asks before unsaved changes are lost by leaving the page. */
export function UnsavedChangesGuard({ when }: { when: boolean }) {
  const { blocked, stay, leave } = useUnsavedChanges(when)
  return (
    <ConfirmDialog
      open={blocked}
      onClose={stay}
      onConfirm={leave}
      title="Discard changes?"
      description="You have unsaved changes on this page. They will be lost if you leave."
      confirmLabel="Discard changes"
    />
  )
}
