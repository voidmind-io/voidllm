import type { UnsavedChanges } from '../../hooks/useUnsavedChanges'
import { Button } from '../ui/Button'
import { ConfirmDialog, Dialog } from '../ui/Dialog'

/** Asks before unsaved changes are lost, and waits while they are being saved. */
export function UnsavedChangesGuard({ guard }: { guard: UnsavedChanges }) {
  const { blocked, saving, stay, leave } = guard
  return (
    <>
      <Dialog
        open={blocked && saving}
        onClose={stay}
        title="Saving changes"
        footer={
          <div className="flex justify-end">
            <Button variant="secondary" onClick={stay}>
              Stay on this page
            </Button>
          </div>
        }
      >
        <p className="text-sm text-text-secondary">
          Your changes are still being saved. You will be taken on once the save succeeds.
        </p>
      </Dialog>
      <ConfirmDialog
        open={blocked && !saving}
        onClose={stay}
        onConfirm={leave}
        title="Discard changes?"
        description="You have unsaved changes on this page. They will be lost if you leave."
        confirmLabel="Discard changes"
      />
    </>
  )
}
