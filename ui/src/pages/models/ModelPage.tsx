import { useEffect, useRef, useState } from 'react'
import { Link, useLocation, useNavigate, useParams } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { ApiError } from '../../api/client'
import { LoadError } from '../../components/features/privacy/LoadError'
import { UnsavedChangesGuard } from '../../components/features/UnsavedChangesGuard'
import { Badge } from '../../components/ui/Badge'
import { Banner } from '../../components/ui/Banner'
import { Button } from '../../components/ui/Button'
import { ConfirmDialog } from '../../components/ui/Dialog'
import { PageHeader } from '../../components/ui/PageHeader'
import { PatternBadge } from '../../components/ui/PatternBadge'
import { Toggle } from '../../components/ui/Toggle'
import {
  modelQueryKey,
  useDeleteModel,
  useModel,
  useToggleModel,
  useUpdateModel,
  type ModelResponse,
} from '../../hooks/useModels'
import { useToast } from '../../hooks/useToast'
import { useUnsavedChanges } from '../../hooks/useUnsavedChanges'
import { isKnownProvider, providerBadgeVariant } from '../../lib/providers'
import { HealthBadge } from './HealthBadge'
import { modelHealth } from './health'
import {
  buildPatch,
  errorCounts,
  isLoadBalanced,
  isPatternEntry,
  liveNameError,
  mergeValues,
  validateEdit,
  valuesFromModel,
  type ModelFormValues,
  type SetModelValue,
} from './modelForm'
import { ModelPageLayout, SaveBar } from './ModelPageLayout'
import { ModelSections } from './ModelSections'
import { providerLabels, typeBadgeVariant, typeLabels } from './options'
import { SavedDeployments } from './SavedDeployments'
import { isCardEdited, NEW_CARD, openCard, type OpenCard, type OpenCards } from './savedDeployments'
import { TEST_FIELDS, useConnectionTest } from './useConnectionTest'
import { useHealthByName } from './useHealthByName'

/** Why the server no longer lets this page save, or null. */
type Lost = 'deleted' | 'forbidden' | null

/** A card the list asked to open, passed along with the link. */
function initialCards(model: ModelResponse, state: unknown): OpenCards {
  if (model.source !== 'api' || typeof state !== 'object' || state === null) return {}
  const request = state as { addDeployment?: unknown; editDeployment?: unknown }
  const stored = model.deployments?.find((d) => d.id === request.editDeployment)
  if (stored) return { [stored.id]: openCard(stored) }
  if (request.addDeployment === true) return { [NEW_CARD]: openCard(null) }
  return {}
}

interface Draft {
  /** The query result last taken over. */
  seen: ModelResponse
  /** The model the form's changes are computed against. */
  base: ModelResponse
  values: ModelFormValues
}

function ModelEditor({ model, lost, refetch }: { model: ModelResponse; lost: Lost; refetch: () => void }) {
  const [draft, setDraft] = useState<Draft>(() => ({ seen: model, base: model, values: valuesFromModel(model) }))
  // A refetch updates every field the user has not touched and leaves the others.
  if (model !== draft.seen) {
    setDraft({
      seen: model,
      base: model,
      values: mergeValues(draft.values, valuesFromModel(draft.base), valuesFromModel(model)),
    })
  }
  const { base, values } = draft

  const location = useLocation()
  const [cards, setCards] = useState<OpenCards>(() => initialCards(model, location.state))
  const [attempted, setAttempted] = useState(false)
  const [jump, setJump] = useState(0)
  const [confirmDelete, setConfirmDelete] = useState(false)

  const updateModel = useUpdateModel({ networkMode: 'always' })
  const deleteModel = useDeleteModel({ networkMode: 'always' })
  const toggleModel = useToggleModel()
  const queryClient = useQueryClient()
  const healthByName = useHealthByName()
  const { toast } = useToast()
  const navigate = useNavigate()
  const test = useConnectionTest()

  const readOnly = model.source !== 'api'
  const loadBalanced = isLoadBalanced(base)
  const changes = Object.keys(buildPatch(values, base)).length
  const cardsEdited = Object.values(cards).some(isCardEdited)
  const guard = useUnsavedChanges(changes > 0 || cardsEdited, updateModel.isPending)
  const cardsEditedRef = useRef(false)
  useEffect(() => {
    cardsEditedRef.current = cardsEdited
  }, [cardsEdited])

  const errors = attempted ? validateEdit(values, base) : test.errors
  const disabled = readOnly || updateModel.isPending
  const health = modelHealth(model, healthByName)

  const set: SetModelValue = (field, value) => {
    setDraft((d) => ({ ...d, values: { ...d.values, [field]: value } }))
    if (TEST_FIELDS.has(field)) test.reset()
  }

  function setCard(key: string, card: OpenCard | null) {
    setCards((prev) => {
      const next = { ...prev }
      if (card) next[key] = card
      else delete next[key]
      return next
    })
  }

  function handleSave() {
    setAttempted(true)
    if (Object.keys(validateEdit(values, base)).length > 0) {
      setJump((n) => n + 1)
      return
    }
    updateModel.mutate(
      { modelId: base.id, params: buildPatch(values, base) },
      {
        onSuccess: (updated) => {
          // The response carries no deployments, so the known ones are kept.
          queryClient.setQueryData<ModelResponse>(modelQueryKey(updated.id), (current) =>
            current ? { ...updated, deployments: current.deployments } : current,
          )
          setDraft((d) => {
            const saved = { ...updated, deployments: d.base.deployments }
            return { seen: d.seen, base: saved, values: valuesFromModel(saved) }
          })
          setAttempted(false)
          toast({ variant: 'success', message: 'Model updated' })
          // With an edited deployment card there is still something to lose.
          if (!cardsEditedRef.current) guard.saved()
        },
        onError: (err) => {
          toast({ variant: 'error', message: err instanceof Error ? err.message : 'Update failed' })
          refetch()
        },
      },
    )
  }

  function handleDiscard() {
    setDraft((d) => ({ ...d, values: valuesFromModel(d.base) }))
    setAttempted(false)
    test.reset()
  }

  function handleDelete() {
    deleteModel.mutate(base.id, {
      onSuccess: () => {
        toast({ variant: 'success', message: 'Model deleted' })
        guard.saved()
        navigate('/models')
      },
      onError: (err) => {
        toast({ variant: 'error', message: err instanceof Error ? err.message : 'Failed to delete model' })
        setConfirmDelete(false)
      },
    })
  }

  const provider = isKnownProvider(base.provider) ? base.provider : 'custom'
  const deploymentCount = model.deployments?.length ?? 0

  return (
    <ModelPageLayout
      loadBalanced={loadBalanced}
      errors={errorCounts(errors)}
      jump={jump}
      header={
        <>
          <PageHeader
            title={model.name}
            actions={
              <>
                <Toggle
                  aria-label={`Toggle ${model.name} active`}
                  checked={model.is_active}
                  disabled={toggleModel.isPending || lost !== null}
                  size="sm"
                  onChange={(activate) =>
                    toggleModel.mutate(
                      { modelId: model.id, activate },
                      {
                        onError: (err) => {
                          toast({
                            variant: 'error',
                            message: err instanceof Error ? err.message : 'Failed to update model status',
                          })
                        },
                      },
                    )
                  }
                />
                <span className="text-sm text-text-secondary">{model.is_active ? 'Active' : 'Inactive'}</span>
                <Button variant="secondary" size="sm" onClick={() => navigate(`/models/new?from=${model.id}`)}>
                  Duplicate
                </Button>
                {!readOnly && (
                  <Button
                    variant="destructive"
                    size="sm"
                    onClick={() => setConfirmDelete(true)}
                    disabled={lost !== null}
                  >
                    Delete
                  </Button>
                )}
              </>
            }
          />
          <div className="-mt-3 mb-5 flex flex-wrap items-center gap-2">
            <Badge variant={typeBadgeVariant[model.type] ?? 'muted'}>{typeLabels[model.type] ?? model.type}</Badge>
            {loadBalanced ? (
              <Badge variant="info">{deploymentCount} deployments</Badge>
            ) : (
              <Badge variant={providerBadgeVariant[provider]}>{providerLabels[provider]}</Badge>
            )}
            <Badge variant={model.source === 'yaml' ? 'muted' : 'default'}>{model.source}</Badge>
            {model.is_pattern && <PatternBadge />}
            <HealthBadge info={health} />
          </div>
          {lost && (
            <Banner
              className="mb-4"
              variant="error"
              title={
                lost === 'deleted'
                  ? 'This model no longer exists. Your changes cannot be saved.'
                  : 'You no longer have permission to manage this model.'
              }
            />
          )}
          {readOnly && (
            <Banner
              className="mb-4"
              variant="info"
              title="This model comes from the configuration file and cannot be edited here."
            />
          )}
        </>
      }
      footer={
        <>
          {!readOnly && changes > 0 && (
            <SaveBar>
              <Button onClick={handleSave} loading={updateModel.isPending} disabled={lost !== null}>
                Save Changes
              </Button>
              <Button variant="secondary" onClick={handleDiscard} disabled={updateModel.isPending}>
                Discard
              </Button>
              <span className="text-sm text-text-tertiary">Unsaved changes ({changes})</span>
            </SaveBar>
          )}
          <ConfirmDialog
            open={confirmDelete}
            onClose={() => setConfirmDelete(false)}
            onConfirm={handleDelete}
            title="Delete Model"
            description="Are you sure you want to delete this model? This action cannot be undone. YAML-sourced models must be removed from the config file."
            confirmLabel="Delete"
            loading={deleteModel.isPending}
          />
          <UnsavedChangesGuard guard={guard} />
        </>
      }
    >
      <ModelSections
        stored
        values={values}
        set={set}
        errors={errors}
        nameError={errors.name ?? liveNameError(values.name, base)}
        isPattern={isPatternEntry(values.name, base)}
        disabled={disabled}
        readOnly={readOnly}
        test={test}
        onPickTestModel={(id) => setDraft((d) => ({ ...d, values: { ...d.values, name: id } }))}
        deployments={
          <SavedDeployments model={model} cards={cards} onCardChange={setCard} readOnly={readOnly || lost !== null} />
        }
        health={
          <div className="flex items-center gap-3 text-sm text-text-secondary">
            Current status <HealthBadge info={health} />
          </div>
        }
      />
    </ModelPageLayout>
  )
}

function Unavailable({ message }: { message: string }) {
  return (
    <>
      <PageHeader title="Models" description="System model registry" />
      <div className="rounded-lg border border-border bg-bg-secondary p-12 text-center">
        <p className="mb-4 text-sm text-text-tertiary">{message}</p>
        <Link to="/models" className="text-sm text-accent hover:underline">
          Back to models
        </Link>
      </div>
    </>
  )
}

function ModelLoader({ modelId }: { modelId: string }) {
  const { data, error, isPending, refetch } = useModel(modelId)
  const status = error instanceof ApiError ? error.status : undefined
  // Another endpoint under /models, such as /models/health, is not a model.
  const model = data?.id === modelId ? data : undefined

  if (model) {
    const lost: Lost = status === 404 ? 'deleted' : status === 403 ? 'forbidden' : null
    return <ModelEditor model={model} lost={lost} refetch={() => void refetch()} />
  }
  if (status === 403) return <Unavailable message="You do not have permission to view this model." />
  if (status === 404 || data) return <Unavailable message="Model not found. It may have been deleted." />
  return (
    <>
      <PageHeader title="Models" description="System model registry" />
      {isPending ? (
        <div aria-label="Loading" className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
      ) : (
        <LoadError message="Failed to load the model." onRetry={() => void refetch()} />
      )}
    </>
  )
}

export default function ModelPage() {
  const { modelId = '' } = useParams<{ modelId: string }>()
  return <ModelLoader key={modelId} modelId={modelId} />
}
