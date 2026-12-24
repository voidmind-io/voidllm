import { useState } from 'react'
import { LoadError } from '../../components/features/privacy/LoadError'
import { Button } from '../../components/ui/Button'
import { ConfirmDialog } from '../../components/ui/Dialog'
import type { useAvailableModels } from '../../hooks/useAvailableModels'
import { ModelChecklist } from './ModelChecklist'
import type { ModelAccessEdit } from './useModelAccessEdit'

export interface ModelAccessSectionProps {
  access: ModelAccessEdit
  available: ReturnType<typeof useAvailableModels>
  /** This section's save is running. */
  saving: boolean
  /** Nothing can be changed, such as while the other part of the page saves. */
  disabled: boolean
  onSave: () => void
}

/** The key's model allowlist, saved on its own. */
export function ModelAccessSection({ access, available, saving, disabled, onSave }: ModelAccessSectionProps) {
  const { query, stored, selected, dirty } = access
  const [confirming, setConfirming] = useState(false)
  if (confirming && !dirty) setConfirming(false)

  if (stored === undefined) {
    return query.isError ? (
      <LoadError message="Failed to load the model access." onRetry={() => void query.refetch()} />
    ) : (
      <div aria-label="Loading model access" className="h-24 animate-pulse rounded-lg bg-bg-tertiary" />
    )
  }

  function handleSave() {
    // An empty list is no restriction at all, which removing models must not
    // turn into unnoticed.
    if (selected.length === 0) setConfirming(true)
    else onSave()
  }

  return (
    <>
      <p className="break-words text-sm text-text-secondary">
        {stored.length === 0
          ? 'This key can use every model its team and organization allow.'
          : `This key can use only these models: ${stored.join(', ')}.`}
      </p>
      {dirty && <p className="text-sm text-warning">Your selection is not saved yet.</p>}
      {access.changedElsewhere && (
        <p role="status" className="text-sm text-warning">
          The model access was changed elsewhere. The list shows what is stored now; your selection was not saved.
          Choose again.
        </p>
      )}
      <ModelChecklist
        available={available}
        selected={selected}
        stored={stored}
        onChange={access.change}
        disabled={disabled || saving}
      />
      {dirty && (
        <div className="flex flex-wrap gap-3">
          <Button onClick={handleSave} loading={saving} disabled={disabled}>
            Save model access
          </Button>
          <Button variant="secondary" onClick={access.discard} disabled={disabled || saving}>
            Discard model access
          </Button>
        </div>
      )}
      <ConfirmDialog
        open={confirming}
        onClose={() => setConfirming(false)}
        onConfirm={() => {
          setConfirming(false)
          onSave()
        }}
        title="Allow all models?"
        description="No model is selected. An empty list does not block the key: it can then use every model its team and organization allow."
        confirmLabel="Allow all models"
      />
    </>
  )
}
