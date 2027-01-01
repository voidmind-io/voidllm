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
import { ReasonTooltip } from '../../components/ui/ReasonTooltip'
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
import { deleteBlockedReason } from './deleteRule'
import { HealthBadge } from './HealthBadge'
import { modelHealth } from './health'
import { isDestinationConflict, isKeyRequired, keyState } from './keyDestination'
import { ChangedMeanwhile } from './KeyNotices'
import {
  buildPatch,
  buildSave,
  errorCounts,
  isLoadBalanced,
  isPatternEntry,
  liveNameError,
  refreshValues,
  validateEdit,
  valuesFromModel,
  type ModelFormValues,
  type SetModelValue,
} from './modelForm'
import { ModelPageLayout, SaveBar } from './ModelPageLayout'
import { ModelSections } from './ModelSections'
import { providerLabels, typeBadgeVariant, typeLabels } from './options'
import { SavedDeployments } from './SavedDeployments'
import { isCardEdited, NEW_CARD, openCard, rebaseCard, type OpenCard, type OpenCards } from './savedDeployments'
import { savedProbeSignature, TEST_FIELDS, useConnectionTest } from './useConnectionTest'
import { useHealthByName } from './useHealthByName'

/** Why the server no longer lets this page save, or null. */
type Lost = 'deleted' | 'forbidden' | null

/** What a failed fetch says about the model itself; other errors say nothing. */
function lostBy(error: unknown): Lost {
  const status = error instanceof ApiError ? error.status : undefined
  return status === 404 ? 'deleted' : status === 403 ? 'forbidden' : null
}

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

interface ModelEditorProps {
  model: ModelResponse
  lost: Lost
  /** Fetches the model again. No model when that fails, and lost when the failure is about the model. */
  reload: () => Promise<{ fresh?: ModelResponse; lost: Lost }>
}

/** Owner of the save lock for the model form; deployment cards use their keys. */
const MODEL_SAVE = 'model'

const NO_CARDS: OpenCards = {}

function ModelEditor({ model, lost, reload }: ModelEditorProps) {
  const [draft, setDraft] = useState<Draft>(() => ({ seen: model, base: model, values: valuesFromModel(model) }))
  // A refetch updates every field the user has not touched and leaves the others.
  if (model !== draft.seen) {
    setDraft({
      seen: model,
      base: model,
      values: refreshValues(draft.values, draft.base, model),
    })
  }
  const { base, values } = draft

  const location = useLocation()
  const [cards, setCards] = useState<OpenCards>(() => initialCards(model, location.state))
  const [attempted, setAttempted] = useState(false)
  const [jump, setJump] = useState(0)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [conflict, setConflict] = useState(false)

  const updateModel = useUpdateModel({ networkMode: 'always' })
  const deleteModel = useDeleteModel({ networkMode: 'always' })
  const toggleModel = useToggleModel()
  const queryClient = useQueryClient()
  const healthByName = useHealthByName()
  const { toast } = useToast()
  const navigate = useNavigate()
  const test = useConnectionTest(model.id, savedProbeSignature(base))

  // One save at a time, model or deployment: MODEL_SAVE or the key of a card.
  // The ref also stops a double click that arrives before anything is disabled.
  const [saving, setSaving] = useState<string | null>(null)
  const savingRef = useRef(false)

  const readOnly = model.source !== 'api'
  const deleteBlocked = deleteBlockedReason(model)
  const loadBalanced = isLoadBalanced(base)
  const changes = Object.keys(buildPatch(values, base)).length
  // Cards of a model that is no longer load balanced are not on the screen.
  const shownCards = loadBalanced ? cards : NO_CARDS
  const cardsEdited = Object.values(shownCards).some(isCardEdited)
  const guard = useUnsavedChanges(changes > 0 || cardsEdited, saving !== null)
  // Read when a save ends, for what is still unsaved then.
  const latest = useRef({ cards: shownCards, changes })
  useEffect(() => {
    latest.current = { cards: shownCards, changes }
  }, [shownCards, changes])

  /** Runs one save under the lock, which is released whatever the handlers do. */
  async function runSave<T>(
    owner: string,
    request: () => Promise<T>,
    onSaved: (result: T) => void | Promise<void>,
    onFailed: (err: unknown) => void,
  ) {
    if (savingRef.current) return
    savingRef.current = true
    setSaving(owner)
    try {
      let result: T
      try {
        result = await request()
      } catch (err) {
        onFailed(err)
        return
      }
      await onSaved(result)
    } finally {
      savingRef.current = false
      setSaving(null)
    }
  }

  /** Lets a waiting navigation go on when the finished save left nothing unsaved. */
  function goOnIfNothingUnsaved(owner: string) {
    const { cards: open, changes: unsaved } = latest.current
    if (owner !== MODEL_SAVE && unsaved > 0) return
    if (Object.entries(open).some(([key, card]) => key !== owner && isCardEdited(card))) return
    guard.saved()
  }

  const key = loadBalanced || readOnly ? undefined : keyState(values, base)
  const errors = {
    ...(attempted ? validateEdit(values, base) : test.errors),
    ...(key?.missing && { api_key: key.error }),
  }
  const disabled = readOnly || saving === MODEL_SAVE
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

  /** Fetches the model again and moves the open cards onto it, keeping what was typed. */
  async function reloadCards() {
    const { fresh } = await reload()
    if (!fresh) return
    setCards((prev) =>
      Object.fromEntries(
        Object.entries(prev).map(([id, card]) => [id, rebaseCard(card, fresh.deployments?.find((d) => d.id === id))]),
      ),
    )
  }

  function handleSave() {
    // The same patch would be sent again before the fresh entry is here.
    if (conflict) return
    setAttempted(true)
    if (key?.missing || Object.keys(validateEdit(values, base)).length > 0) {
      setJump((n) => n + 1)
      return
    }
    const params = buildSave(values, base)
    void runSave(
      MODEL_SAVE,
      () => updateModel.mutateAsync({ modelId: base.id, params }),
      async (updated) => {
        // A replaced key does not show in the model, so the signature misses it.
        if (params.api_key !== undefined) test.reset()
        // Form and cache take the same state: a fresh fetch, or else the response.
        const { fresh, lost: gone } = await reload()
        // The response carries no deployments, so the known ones are kept.
        const saved = fresh ?? { ...updated, deployments: model.deployments }
        // Writing to the cache clears the query's error, which must stay when
        // the model is deleted or out of reach.
        if (!fresh && !gone) queryClient.setQueryData(modelQueryKey(updated.id), saved)
        setDraft({ seen: saved, base: saved, values: valuesFromModel(saved) })
        setAttempted(false)
        goOnIfNothingUnsaved(MODEL_SAVE)
        toast({ variant: 'success', message: 'Model updated' })
      },
      (err) => {
        if (isKeyRequired(err) && key) {
          // The message belongs to the field, not in a toast.
          setDraft((d) => ({ ...d, values: { ...d.values, refusedFor: key.target } }))
          setJump((n) => n + 1)
        } else {
          toast({ variant: 'error', message: err instanceof Error ? err.message : 'Update failed' })
          if (isDestinationConflict(err)) {
            setConflict(true)
            return
          }
        }
        void reload()
      },
    )
  }

  function handleDiscard() {
    setDraft((d) => ({ ...d, values: valuesFromModel(d.base) }))
    setAttempted(false)
    test.reset()
  }

  async function reloadAfterConflict() {
    const { fresh } = await reload()
    if (fresh) setConflict(false)
  }

  function handleDelete() {
    // A refetch while the dialog was open may have locked the model.
    if (deleteBlocked) {
      setConfirmDelete(false)
      return
    }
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
                <Button variant="secondary" size="sm" onClick={() => navigate(`/models/new?from=${encodeURIComponent(model.id)}`)}>
                  Duplicate
                </Button>
                {deleteBlocked ? (
                  <ReasonTooltip reason={deleteBlocked}>
                    {(describedBy) => (
                      <Button
                        variant="destructive"
                        size="sm"
                        aria-disabled="true"
                        aria-describedby={describedBy}
                        className="opacity-50 cursor-not-allowed hover:brightness-100 active:brightness-100"
                      >
                        Delete
                      </Button>
                    )}
                  </ReasonTooltip>
                ) : (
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
          {conflict && <ChangedMeanwhile className="mb-4" onReload={() => void reloadAfterConflict()} />}
          {!readOnly && changes > 0 && (
            <SaveBar>
              <Button onClick={handleSave} loading={saving === MODEL_SAVE} disabled={lost !== null || saving !== null || conflict}>
                Save Changes
              </Button>
              <Button variant="secondary" onClick={handleDiscard} disabled={saving === MODEL_SAVE}>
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
            description="Are you sure you want to delete this model? This action cannot be undone."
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
        keyState={key}
        nameError={errors.name ?? liveNameError(values.name, base)}
        isPattern={isPatternEntry(values.name, base)}
        disabled={disabled}
        readOnly={readOnly}
        test={test}
        onPickTestModel={(id) => setDraft((d) => ({ ...d, values: { ...d.values, name: id } }))}
        deployments={
          <SavedDeployments model={model} cards={cards} onCardChange={setCard} readOnly={readOnly || lost !== null}
            saving={saving}
            onReload={() => void reloadCards()}
            onSave={(key, request, onSaved, onFailed) =>
              void runSave(
                key,
                request,
                () => {
                  onSaved()
                  goOnIfNothingUnsaved(key)
                },
                onFailed,
              )
            }
          />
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
    const reload = async () => {
      const result = await refetch()
      return { fresh: result.isError ? undefined : result.data, lost: lostBy(result.error) }
    }
    return <ModelEditor model={model} lost={lostBy(error)} reload={reload} />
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
