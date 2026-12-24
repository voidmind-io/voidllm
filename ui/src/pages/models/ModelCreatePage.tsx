import { useEffect, useRef, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { LoadError } from '../../components/features/privacy/LoadError'
import { UnsavedChangesGuard } from '../../components/features/UnsavedChangesGuard'
import { Banner } from '../../components/ui/Banner'
import { Button } from '../../components/ui/Button'
import { PageHeader } from '../../components/ui/PageHeader'
import { useLicense } from '../../hooks/useLicense'
import {
  useCreateDeployment,
  useCreateModel,
  useDeleteDeployment,
  useDeleteModel,
  useModel,
  type ModelResponse,
} from '../../hooks/useModels'
import { useToast } from '../../hooks/useToast'
import { useUnsavedChanges } from '../../hooks/useUnsavedChanges'
import { isPatternName } from '../../lib/modelPattern'
import { draftPayload, sameDeployment, valuesFromDeployment, type DeploymentValues } from './deploymentForm'
import { DraftDeployments } from './DraftDeployments'
import { isDraftEdited, type Drafts } from './draftDeployments'
import {
  buildCreateParams,
  duplicateDeployment,
  duplicateValues,
  emptyModel,
  errorCounts,
  liveNameError,
  sameModelValues,
  validateCreate,
  type ModelErrors,
  type ModelFormValues,
  type ModelMode,
  type SetModelValue,
} from './modelForm'
import { ModelPageLayout, SaveBar } from './ModelPageLayout'
import { ModelSections } from './ModelSections'
import { TEST_FIELDS, useConnectionTest } from './useConnectionTest'

const OPEN_CARD_ERROR = 'Add or cancel the open deployment first'

/** What the address asks for. A copy takes its mode from the source. */
function createTarget(params: URLSearchParams): { from: string | null; mode: ModelMode } {
  return { from: params.get('from'), mode: params.get('mode') === 'loadbalanced' ? 'loadbalanced' : 'single' }
}

/** The create form also depends on what it copies and on the mode it starts in. */
function createFormOf({ pathname, search }: { pathname: string; search: string }): string {
  const { from, mode } = createTarget(new URLSearchParams(search))
  return `${pathname}?${from ? `from=${from}` : `mode=${mode}`}`
}

function sameList(a: DeploymentValues[], b: DeploymentValues[]): boolean {
  return a.length === b.length && a.every((d, i) => sameDeployment(d, b[i]))
}

/** What a copy takes over without showing a field for it, and what it leaves behind. */
function copyNotes(
  source: ModelResponse,
  values: ModelFormValues,
  deployments: DeploymentValues[],
  allowFallback: boolean,
): string[] {
  const notes: string[] = []
  const google = (project: string, location: string) =>
    `Google Cloud project ${project || '(none)'}, location ${location || '(none)'}`
  if (values.mode === 'single') {
    if (values.provider === 'vertex' && (values.gcpProject || values.gcpLocation)) {
      notes.push(`Copied: ${google(values.gcpProject, values.gcpLocation)}.`)
    }
  } else {
    for (const d of deployments) {
      if (d.provider === 'vertex' && (d.gcpProject || d.gcpLocation)) {
        notes.push(`Copied: ${google(d.gcpProject, d.gcpLocation)} for deployment "${d.name}".`)
      }
      if (d.piiFilter !== 'default') {
        notes.push(`Copied: PII filter ${d.piiFilter === 'true' ? 'on' : 'off'} for deployment "${d.name}".`)
      }
    }
  }
  if (!source.is_active || source.deployments?.some((d) => !d.is_active)) {
    notes.push('Not copied: the inactive state. The copy starts active.')
  }
  if (source.fallback_model_name && !allowFallback) {
    notes.push(`Not copied: fallback model "${source.fallback_model_name}": it needs an Enterprise license.`)
  }
  return notes
}

function CreateForm({ initialMode, source }: { initialMode: ModelMode; source?: ModelResponse }) {
  const [initial] = useState(() => ({
    values: source ? duplicateValues(source) : emptyModel(initialMode),
    deployments: (source?.deployments ?? []).map((d) => duplicateDeployment(valuesFromDeployment(d))),
  }))
  const [values, setValues] = useState<ModelFormValues>(initial.values)
  const [drafts, setDrafts] = useState<Drafts>({ list: initial.deployments, open: null })
  const [attempted, setAttempted] = useState(false)
  const [jump, setJump] = useState(0)
  const [saving, setSaving] = useState(false)
  const submittingRef = useRef(false)

  const createModel = useCreateModel({ networkMode: 'always' })
  const createDeployment = useCreateDeployment({ networkMode: 'always' })
  const deleteDeployment = useDeleteDeployment({ networkMode: 'always' })
  const deleteModel = useDeleteModel({ networkMode: 'always' })
  const { data: license } = useLicense()
  const { toast } = useToast()
  const navigate = useNavigate()
  const test = useConnectionTest()

  const hasFallbackFeature = license?.features.includes('fallback_chains') ?? false
  const isPending =
    saving || createModel.isPending || createDeployment.isPending || deleteDeployment.isPending || deleteModel.isPending
  const loadBalanced = values.mode === 'loadbalanced'
  const dirty =
    !sameModelValues(values, initial.values) ||
    !sameList(drafts.list, initial.deployments) ||
    isDraftEdited(drafts.open)

  const guard = useUnsavedChanges(dirty, isPending, createFormOf)
  // Read when a save ends: whether the user has asked to go elsewhere meanwhile.
  const blockedRef = useRef(false)
  useEffect(() => {
    blockedRef.current = guard.blocked
  }, [guard.blocked])

  // A save can end after the form has been replaced. It must not move the user then.
  const mountedRef = useRef(true)
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const notes = source ? copyNotes(source, values, drafts.list, hasFallbackFeature) : []

  function validate(): ModelErrors {
    const next = validateCreate(values, drafts.list)
    if (loadBalanced && !next.deployments && isDraftEdited(drafts.open)) next.deployments = OPEN_CARD_ERROR
    return next
  }

  const errors = attempted ? validate() : test.errors

  const set: SetModelValue = (field, value) => {
    setValues((prev) => ({ ...prev, [field]: value }))
    if (TEST_FIELDS.has(field)) test.reset()
  }

  function finish(modelId: string) {
    toast({ variant: 'success', message: 'Model added' })
    if (!mountedRef.current) return
    const leaving = blockedRef.current
    guard.saved()
    if (!leaving) navigate(`/models/${modelId}`, { replace: true })
  }

  async function createWithDeployments() {
    const params = buildCreateParams(values, hasFallbackFeature)
    submittingRef.current = true
    setSaving(true)
    let createdModelId: string | null = null
    const createdDeploymentIds: string[] = []
    try {
      const model = await createModel.mutateAsync(params)
      createdModelId = model.id
      for (const dep of drafts.list) {
        const created = await createDeployment.mutateAsync({ modelId: model.id, params: draftPayload(dep) })
        createdDeploymentIds.push(created.id)
      }
      finish(model.id)
    } catch (err) {
      const message = err instanceof Error ? err.message : 'Failed to add model'
      if (createdModelId === null) {
        toast({ variant: 'error', message })
        return
      }
      for (const deploymentId of createdDeploymentIds) {
        try {
          await deleteDeployment.mutateAsync({ modelId: createdModelId, deploymentId })
        } catch {
          // Best effort: deployments of a deleted model are unreachable, so only the model delete decides the outcome.
        }
      }
      let modelDeleted = true
      try {
        await deleteModel.mutateAsync(createdModelId)
      } catch {
        modelDeleted = false
      }
      toast({
        variant: 'error',
        message: modelDeleted
          ? `${message} Nothing was saved.`
          : `${message} The model "${params.name}" was created but could not be removed. Delete it in the models list and try again.`,
      })
    } finally {
      submittingRef.current = false
      setSaving(false)
    }
  }

  function handleSubmit() {
    if (submittingRef.current) return
    setAttempted(true)
    if (Object.keys(validate()).length > 0) {
      setJump((n) => n + 1)
      return
    }
    if (loadBalanced) {
      void createWithDeployments()
      return
    }
    submittingRef.current = true
    createModel.mutate(buildCreateParams(values, hasFallbackFeature), {
      onSuccess: (model) => finish(model.id),
      onError: (err) => {
        toast({ variant: 'error', message: err instanceof Error ? err.message : 'Failed to add model' })
      },
      onSettled: () => {
        submittingRef.current = false
      },
    })
  }

  return (
    <ModelPageLayout
      loadBalanced={loadBalanced}
      errors={errorCounts(errors)}
      jump={jump}
      header={
        <>
          <PageHeader title="Add Model" description={source ? `Copy of ${source.name}` : 'System model registry'} />
          {source && (
            <Banner
              className="mb-4"
              variant="warning"
              title="API keys are not copied. Enter each key again before adding the model."
              description={['Name and aliases must be unique and are left empty.', ...notes].join(' ')}
            />
          )}
        </>
      }
      footer={
        <>
          <SaveBar>
            <Button onClick={handleSubmit} loading={isPending}>
              Add Model
            </Button>
            <Button variant="secondary" onClick={() => navigate('/models')} disabled={isPending}>
              Cancel
            </Button>
            {dirty && <span className="text-sm text-text-tertiary">Unsaved changes</span>}
          </SaveBar>
          <UnsavedChangesGuard guard={guard} />
        </>
      }
    >
      <ModelSections
        stored={false}
        values={values}
        set={set}
        errors={errors}
        nameError={errors.name ?? liveNameError(values.name)}
        isPattern={isPatternName(values.name.trim())}
        disabled={isPending}
        test={test}
        onPickTestModel={(id) => setValues((prev) => ({ ...prev, name: id }))}
        deployments={
          <DraftDeployments
            drafts={drafts}
            onChange={setDrafts}
            disabled={isPending}
            error={errors.deployments}
            markMissingKeys={source !== undefined}
          />
        }
      />
    </ModelPageLayout>
  )
}

/** Creates a copy of the model given by ?from. */
function DuplicateForm({ sourceId }: { sourceId: string }) {
  const { data, isError, refetch } = useModel(sourceId)
  // Taken once: a refetch of the source must not restart the form.
  const [source, setSource] = useState<ModelResponse>()
  if (!source && data?.id === sourceId) setSource(data)

  if (source) return <CreateForm initialMode="single" source={source} />
  return (
    <>
      <PageHeader title="Add Model" description="System model registry" />
      {isError ? (
        <div className="space-y-4">
          <LoadError message="Failed to load the model to copy." onRetry={() => void refetch()} />
          <Link to="/models/new" className="text-sm text-accent hover:underline">
            Start with an empty form
          </Link>
        </div>
      ) : (
        <div aria-label="Loading" className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
      )}
    </>
  )
}

export default function ModelCreatePage() {
  const [params] = useSearchParams()
  const { from, mode } = createTarget(params)
  if (from) return <DuplicateForm key={from} sourceId={from} />
  return <CreateForm key={`new-${mode}`} initialMode={mode} />
}
