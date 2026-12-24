import { useState } from 'react'
import { Badge } from '../../components/ui/Badge'
import { Button } from '../../components/ui/Button'
import { ConfirmDialog } from '../../components/ui/Dialog'
import {
  useCreateDeployment,
  useDeleteDeployment,
  useUpdateDeployment,
  type ModelResponse,
} from '../../hooks/useModels'
import { useToast } from '../../hooks/useToast'
import { providerBadgeVariant, type ProviderKey } from '../../lib/providers'
import { DeploymentFields } from './DeploymentFields'
import { addPayload, deploymentPatch, validateDeployment } from './deploymentForm'
import { HealthBadge } from './HealthBadge'
import { IconPencil, IconTrash } from './icons'
import { providerLabels } from './options'
import { NEW_CARD, openCard, type OpenCard, type OpenCards } from './savedDeployments'
import { useHealthByName } from './useHealthByName'

interface CardEditorProps {
  modelId: string
  card: OpenCard
  onChange: (card: OpenCard) => void
  onClose: () => void
  /** Another save is running. */
  saveBlocked: boolean
  /** False when the save must not start. */
  onSaveStart: () => boolean
  onSaveEnd: (succeeded: boolean) => void
}

/** One deployment being added or edited. It saves on its own, at once. */
function CardEditor({ modelId, card, onChange, onClose, saveBlocked, onSaveStart, onSaveEnd }: CardEditorProps) {
  const createDeployment = useCreateDeployment({ networkMode: 'always' })
  const updateDeployment = useUpdateDeployment({ networkMode: 'always' })
  const { toast } = useToast()
  const { stored, values } = card
  const isPending = createDeployment.isPending || updateDeployment.isPending

  function save() {
    const params = stored ? deploymentPatch(values, stored) : null
    // Nothing changed: there is nothing to send.
    if (params && Object.keys(params).length === 0) {
      onClose()
      return
    }
    const errors = validateDeployment(values, stored ?? undefined)
    onChange({ ...card, errors })
    if (Object.keys(errors).length > 0 || !onSaveStart()) return

    // Promises, not callbacks of mutate: those are dropped when the card remounts,
    // which would leave the page waiting for a save that has ended.
    const request =
      stored && params
        ? updateDeployment.mutateAsync({ modelId, deploymentId: stored.id, params })
        : createDeployment.mutateAsync({ modelId, params: addPayload(values) })
    const done = stored ? 'Deployment updated' : 'Deployment added'
    const failed = stored ? 'Failed to update deployment' : 'Failed to add deployment'
    void request.then(
      () => {
        toast({ variant: 'success', message: done })
        onClose()
        onSaveEnd(true)
      },
      (err: unknown) => {
        toast({ variant: 'error', message: err instanceof Error ? err.message : failed })
        onSaveEnd(false)
      },
    )
  }

  const title = stored ? 'Edit Deployment' : 'New Deployment'
  return (
    <div role="group" aria-label={title} className="space-y-3 rounded-md border border-accent/40 bg-bg-tertiary/50 p-3">
      <p className="text-xs font-medium text-text-tertiary uppercase tracking-wider">{title}</p>
      <DeploymentFields
        values={values}
        onChange={(next) => onChange({ ...card, values: next })}
        errors={card.errors}
        disabled={isPending}
        stored={stored !== null}
        keyCleared={card.keyCleared}
      />
      <div className="flex flex-wrap items-center gap-2">
        <Button size="sm" onClick={save} loading={isPending} disabled={saveBlocked}>
          {stored ? 'Save Deployment' : 'Add Deployment'}
        </Button>
        <Button size="sm" variant="secondary" onClick={onClose} disabled={isPending}>
          Cancel
        </Button>
        <span className="text-xs text-text-tertiary">Saved on its own, right away.</span>
      </div>
    </div>
  )
}

export interface SavedDeploymentsProps {
  model: ModelResponse
  cards: OpenCards
  /** Sets or, with null, closes a card. */
  onCardChange: (key: string, card: OpenCard | null) => void
  readOnly?: boolean
  saveBlocked: boolean
  onSaveStart: () => boolean
  onSaveEnd: (key: string, succeeded: boolean) => void
}

export function SavedDeployments({ model, cards, onCardChange, readOnly, saveBlocked, onSaveStart, onSaveEnd }: SavedDeploymentsProps) {
  const deployments = model.deployments ?? []
  const healthByName = useHealthByName()
  const deleteDeployment = useDeleteDeployment({ networkMode: 'always' })
  const { toast } = useToast()
  const [deleteId, setDeleteId] = useState<string | null>(null)

  // A card stays open when its deployment was removed elsewhere, so nothing typed is lost unnoticed.
  const removed = Object.entries(cards).filter(
    ([key]) => key !== NEW_CARD && !deployments.some((d) => d.id === key),
  )

  function handleDelete() {
    if (!deleteId) return
    deleteDeployment.mutate(
      { modelId: model.id, deploymentId: deleteId },
      {
        onSuccess: () => {
          toast({ variant: 'success', message: 'Deployment deleted' })
          onCardChange(deleteId, null)
          setDeleteId(null)
        },
        onError: (err) => {
          toast({
            variant: 'error',
            message: err instanceof Error ? err.message : 'Failed to delete deployment',
          })
          setDeleteId(null)
        },
      },
    )
  }

  const editor = (key: string, card: OpenCard) => (
    <CardEditor
      key={key}
      modelId={model.id}
      card={card}
      onChange={(next) => onCardChange(key, next)}
      onClose={() => onCardChange(key, null)}
      saveBlocked={saveBlocked}
      onSaveStart={onSaveStart}
      onSaveEnd={(succeeded) => onSaveEnd(key, succeeded)}
    />
  )

  return (
    <div className="space-y-2">
      <span className="block text-sm font-medium text-text-secondary">Deployments</span>
      {deployments.length === 0 && !cards[NEW_CARD] && (
        <p className="text-sm text-text-tertiary">No deployments added yet.</p>
      )}
      {deployments.map((dep) =>
        cards[dep.id] ? (
          editor(dep.id, cards[dep.id])
        ) : (
          <div key={dep.id} className="flex items-start justify-between gap-2 rounded-md border border-border px-3 py-2">
            <div className="min-w-0 space-y-1">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-mono text-sm text-text-primary">{dep.name}</span>
                <Badge variant={providerBadgeVariant[dep.provider as ProviderKey] ?? 'muted'}>
                  {providerLabels[dep.provider as ProviderKey] ?? dep.provider}
                </Badge>
                <HealthBadge info={healthByName.get(`${model.name}/${dep.name}`)} />
              </div>
              <p className="text-xs text-text-tertiary font-mono [overflow-wrap:anywhere]">{dep.base_url}</p>
              <p className="text-xs text-text-tertiary">
                Weight {dep.weight}, priority {dep.priority}
              </p>
            </div>
            {!readOnly && (
              <div className="flex items-center gap-1 shrink-0">
                <button
                  type="button"
                  onClick={() => onCardChange(dep.id, openCard(dep))}
                  className="p-1.5 rounded text-text-tertiary hover:text-text-primary hover:bg-bg-tertiary transition-colors"
                  title="Edit deployment"
                  aria-label="Edit deployment"
                >
                  <IconPencil />
                </button>
                <button
                  type="button"
                  onClick={() => setDeleteId(dep.id)}
                  className="p-1.5 rounded text-text-tertiary hover:text-error hover:bg-error/10 transition-colors"
                  title="Delete deployment"
                  aria-label="Delete deployment"
                >
                  <IconTrash />
                </button>
              </div>
            )}
          </div>
        ),
      )}
      {removed.map(([key, card]) => editor(key, card))}
      {cards[NEW_CARD] && editor(NEW_CARD, cards[NEW_CARD])}
      {!readOnly && !cards[NEW_CARD] && (
        <button
          type="button"
          onClick={() => onCardChange(NEW_CARD, openCard(null))}
          className="text-xs text-accent hover:text-accent/80 transition-colors py-1"
        >
          + Add Deployment
        </button>
      )}
      <ConfirmDialog
        open={deleteId !== null}
        onClose={() => setDeleteId(null)}
        onConfirm={handleDelete}
        title="Delete Deployment"
        description="Are you sure you want to delete this deployment?"
        confirmLabel="Delete"
        loading={deleteDeployment.isPending}
      />
    </div>
  )
}
