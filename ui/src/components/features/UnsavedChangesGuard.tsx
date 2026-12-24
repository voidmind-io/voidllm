import type { UnsavedChanges } from '../../hooks/useUnsavedChanges'
import { Button } from '../ui/Button'
import { ConfirmDialog, Dialog } from '../ui/Dialog'

export interface UnsavedChangesGuardProps {
  guard: UnsavedChanges
  /** The question asked before leaving, when it is not about unsaved changes. */
  question?: { title: string; description: string; confirmLabel: string }
  /** What is said to someone who wants to leave while the request runs. */
  savingMessage?: string
  /** Heading of that message, when the request is not a save. */
  savingTitle?: string
}

const DISCARD = {
  title: 'Discard changes?',
  description: 'You have unsaved changes on this page. They will be lost if you leave.',
  confirmLabel: 'Discard changes',
}

/** Asks before unsaved changes are lost, and waits while they are being saved. */
export function UnsavedChangesGuard({
  guard,
  question = DISCARD,
  savingMessage = 'Your changes are still being saved. You will be taken on once the save succeeds.',
  savingTitle = 'Saving changes',
}: UnsavedChangesGuardProps) {
  const { blocked, saving, stay, leave } = guard
  return (
    <>
      <Dialog
        open={blocked && saving}
        onClose={stay}
        title={savingTitle}
        footer={
          <div className="flex justify-end">
            <Button variant="secondary" onClick={stay}>
              Stay on this page
            </Button>
          </div>
        }
      >
        <p className="text-sm text-text-secondary">
          {savingMessage}
        </p>
      </Dialog>
      <ConfirmDialog
        open={blocked && !saving}
        onClose={stay}
        onConfirm={leave}
        title={question.title}
        description={question.description}
        confirmLabel={question.confirmLabel}
      />
    </>
  )
}
