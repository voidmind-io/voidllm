import { useLayoutEffect, useRef, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { ApiError } from '../../api/client'
import { LoadError } from '../../components/features/privacy/LoadError'
import { UnsavedChangesGuard } from '../../components/features/UnsavedChangesGuard'
import { Anchor, SaveBar, SectionedPage } from '../../components/layout/SectionedPage'
import { Badge } from '../../components/ui/Badge'
import { Banner } from '../../components/ui/Banner'
import { Button } from '../../components/ui/Button'
import { Input } from '../../components/ui/Input'
import { KeyHint } from '../../components/ui/KeyHint'
import { PageHeader } from '../../components/ui/PageHeader'
import { Select } from '../../components/ui/Select'
import { TimeAgo } from '../../components/ui/TimeAgo'
import {
  apiKeyQueryKey,
  useAPIKey,
  useUpdateAPIKey,
  type APIKeyResponse,
} from '../../hooks/useAPIKeys'
import { useAvailableModels } from '../../hooks/useAvailableModels'
import { useCostLimitsAvailable } from '../../hooks/useCostLimitsAvailable'
import { useMe, type MeResponse } from '../../hooks/useMe'
import { useNow } from '../../hooks/useNow'
import { useToast } from '../../hooks/useToast'
import { useUnsavedChanges } from '../../hooks/useUnsavedChanges'
import { canEditKey } from '../../lib/keyPermissions'
import { isOrgAdmin } from '../../lib/roles'
import { captureSession } from '../../lib/session'
import { formatDate } from '../../lib/utils'
import {
  buildPatch,
  changedFields,
  editExpiryOptions,
  expiresAtFromOption,
  isLimitField,
  LIMIT_LABELS,
  limitErrorCount,
  mergeValues,
  parseLimits,
  validateEdit,
  valuesFromKey,
  type EditErrors,
  type EditValues,
} from './keyForm'
import { keyTypeBadgeVariant, keyTypeLabels } from './labels'
import { LimitFields } from './LimitFields'
import { ModelAccessSection } from './ModelAccessSection'
import { useModelAccessEdit } from './useModelAccessEdit'

/** Why the server no longer lets this page save, or null. */
type Lost = 'deleted' | 'forbidden' | null

/** What a failed fetch says about the key itself; other errors say nothing. */
function lostBy(error: unknown): Lost {
  const status = error instanceof ApiError ? error.status : undefined
  return status === 404 ? 'deleted' : status === 403 ? 'forbidden' : null
}

function ReadOnlyValue({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <p className="mb-1.5 text-xs font-medium text-text-secondary">{label}</p>
      <div className="break-all rounded-md border border-border bg-bg-tertiary px-3 py-2 text-sm text-text-primary">
        {value}
      </div>
    </div>
  )
}

function readOnlyLimit(value: number): string {
  return value > 0 ? value.toLocaleString() : 'Unlimited'
}

interface Draft {
  /** The query result last taken over. */
  seen: APIKeyResponse
  /** The key the form's changes are computed against. */
  base: APIKeyResponse
  values: EditValues
  /** A chosen expiry was dropped because it no longer applies. */
  expiryReset?: boolean
}

/** Follows the server with every field the user has not touched. */
function follow(draft: Draft, next: APIKeyResponse): Draft {
  const values = mergeValues(draft.values, valuesFromKey(draft.base), valuesFromKey(next))
  // A choice made against another expiry may now mean something else.
  const expiryReset = values.expiresIn !== 'keep' && next.expires_at !== draft.base.expires_at
  if (expiryReset) values.expiresIn = 'keep'
  return { seen: next, base: next, values, expiryReset: expiryReset || draft.expiryReset }
}

interface KeyEditorProps {
  me: MeResponse
  apiKey: APIKeyResponse
  lost: Lost
  /** Fetches the key again. No key when that fails, and lost when the failure is about the key. */
  reload: () => Promise<{ fresh?: APIKeyResponse; lost: Lost }>
}

function KeyEditor({ me, apiKey, lost: keyLost, reload }: KeyEditorProps) {
  const orgId = me.org_id ?? ''
  const orgAdmin = isOrgAdmin(me)
  const canEdit = canEditKey(me, apiKey)
  // The form stays, with its input, when the right to edit is lost while it is open.
  const [editable, setEditable] = useState(canEdit)
  if (canEdit && !editable) setEditable(true)
  const lost: Lost = keyLost ?? (editable && !canEdit ? 'forbidden' : null)

  const [draft, setDraft] = useState<Draft>(() => ({ seen: apiKey, base: apiKey, values: valuesFromKey(apiKey) }))
  if (apiKey !== draft.seen) setDraft(follow(draft, apiKey))
  const { base, values } = draft

  // One save at a time, details or model access. The ref also stops a double
  // click that arrives before anything is disabled.
  const [saving, setSaving] = useState<'details' | 'access' | null>(null)
  const savingRef = useRef(false)
  const access = useModelAccessEdit(orgId, apiKey.id, orgAdmin, saving === 'access')
  const available = useAvailableModels(orgAdmin)

  const [errors, setErrors] = useState<EditErrors>({})
  const [jump, setJump] = useState(0)

  const costOpen = useCostLimitsAvailable()
  const now = useNow()
  const updateKey = useUpdateAPIKey(orgId)
  const expiryOptions = editExpiryOptions(base.expires_at, orgAdmin, now)
  // Time passing can take away the chosen duration, which must not stay chosen unseen.
  if (!expiryOptions.some((o) => o.value === values.expiresIn)) {
    setDraft((d) => ({ ...d, values: { ...d.values, expiresIn: 'keep' }, expiryReset: true }))
  }
  const queryClient = useQueryClient()
  const { toast } = useToast()

  const changed = editable ? changedFields(values, base, costOpen) : []
  // What was edited before the caller's role dropped: kept and named, never sent.
  const notAllowed = orgAdmin ? [] : changed.filter(isLimitField)
  const changes = changed.length - notAllowed.length
  const blocked = [...notAllowed.map((f) => LIMIT_LABELS[f]), ...(!orgAdmin && access.dirty ? ['Model access'] : [])]
  const guard = useUnsavedChanges(changes > 0 || blocked.length > 0 || access.dirty, saving !== null)
  // What a save that ends finds unsaved, which may differ from when it started.
  const unsaved = { details: changes > 0, limits: notAllowed.length > 0, access: access.dirty }
  const latest = useRef(unsaved)
  useLayoutEffect(() => {
    latest.current = unsaved
  })
  // Whether leaving has to be asked about again once the running save ends.
  const otherUnsaved =
    saving === 'details' ? unsaved.access || unsaved.limits : unsaved.details || unsaved.limits

  const limits = parseLimits(values, costOpen, base)
  const limitErrors = orgAdmin ? limitErrorCount(limits) : 0
  const disabled = saving !== null || lost !== null

  function set(field: keyof EditValues, value: string) {
    setDraft((d) => ({ ...d, values: { ...d.values, [field]: value }, expiryReset: field !== 'expiresIn' && d.expiryReset }))
    setErrors((e) => ({ ...e, [field]: undefined }))
  }

  /** The draft of a saved key, still holding what the caller may not save. */
  function savedDraft(saved: APIKeyResponse): Draft {
    const next = valuesFromKey(saved)
    for (const field of notAllowed) next[field] = values[field]
    return { seen: saved, base: saved, values: next }
  }

  async function saveDetails(expiresAt: string | undefined) {
    const patch = buildPatch(values, base, { orgAdmin, costOpen, expiresAt })
    if (Object.keys(patch).length === 0) {
      setDraft(savedDraft(base))
      return
    }
    const sessionEnded = captureSession()
    let updated: APIKeyResponse
    try {
      updated = await updateKey.mutateAsync({ keyId: base.id, params: patch })
    } catch (err) {
      toast({ variant: 'error', message: `The key was not saved: ${err instanceof Error ? err.message : 'Unknown error'}` })
      // The refusal may mean the key or the caller's role has changed.
      void queryClient.invalidateQueries({ queryKey: ['me'] })
      await reload()
      return
    }
    if (sessionEnded()) return

    // Form and cache take the same state: a fresh read, or else the response.
    const { fresh, lost: gone } = await reload()
    if (sessionEnded()) return
    const saved = fresh ?? { ...updated, last_used_at: base.last_used_at }
    // Writing to the cache clears the query's error, which must stay when the
    // key is revoked or out of reach.
    if (!fresh && !gone) queryClient.setQueryData(apiKeyQueryKey(orgId, saved.id), saved)
    setDraft(savedDraft(saved))
    if (!latest.current.access && !latest.current.limits) guard.saved()
    toast({ variant: 'success', message: 'API key updated' })
  }

  async function saveAccess() {
    // The other part keeps the page from being left while it has changes.
    if ((await access.save()) && !latest.current.details && !latest.current.limits) guard.saved()
  }

  async function runLocked(owner: 'details' | 'access', save: () => Promise<void>) {
    if (savingRef.current) return
    savingRef.current = true
    setSaving(owner)
    try {
      await save()
    } finally {
      savingRef.current = false
      setSaving(null)
    }
  }

  function handleSave() {
    // Computed once, so that what is checked is what is sent.
    const expiresAt = expiresAtFromOption(values.expiresIn)
    const found = validateEdit(values, base, orgAdmin, expiresAt)
    setErrors(found)
    if (Object.keys(found).length > 0 || limitErrors > 0) {
      setJump((n) => n + 1)
      return
    }
    void runLocked('details', () => saveDetails(expiresAt))
  }

  function handleDiscard() {
    setDraft((d) => ({ seen: d.seen, base: d.base, values: valuesFromKey(d.base) }))
    // Without the section there is no other place to drop these.
    if (!orgAdmin) access.discard()
    setErrors({})
  }

  const sections = [
    { id: 'general', label: editable ? 'General' : 'Details' },
    { id: 'limits', label: 'Limits' },
    ...(orgAdmin ? [{ id: 'model-access', label: 'Model access' }] : []),
  ]
  const expiry = base.expires_at ? formatDate(base.expires_at) : 'Never'

  return (
    <SectionedPage
      back={{ to: '/keys', label: 'API Keys' }}
      navLabel="Key sections"
      sections={sections}
      errors={{
        general: Object.values(errors).filter(Boolean).length || undefined,
        limits: limitErrors || undefined,
      }}
      jump={jump}
      header={
        <>
          <PageHeader title={base.name} />
          <div className="-mt-3 mb-5 flex flex-wrap items-center gap-x-4 gap-y-2 text-sm text-text-tertiary">
            <Badge variant={keyTypeBadgeVariant[base.key_type] ?? 'muted'}>
              {keyTypeLabels[base.key_type] ?? base.key_type}
            </Badge>
            <KeyHint hint={base.key_hint} />
            <span>
              Created <TimeAgo date={base.created_at} />
            </span>
            <span>
              Last used <TimeAgo date={base.last_used_at ?? ''} fallback="never" />
            </span>
          </div>
          {blocked.length > 0 && (
            <Banner
              className="mb-4"
              variant="warning"
              title={`Your role no longer allows changing: ${blocked.join(', ')}. These changes are not saved.`}
            />
          )}
          {lost && (
            <Banner
              className="mb-4"
              variant="error"
              title={
                lost === 'deleted'
                  ? 'This key was revoked or is no longer visible to you. Nothing can be saved.'
                  : 'You no longer have permission to manage this key.'
              }
            />
          )}
        </>
      }
      footer={
        <>
          {(changes > 0 || blocked.length > 0) && (
            <SaveBar>
              <Button
                onClick={handleSave}
                loading={saving === 'details'}
                disabled={disabled || changes === 0 || limitErrors > 0}
              >
                Save Changes
              </Button>
              <Button variant="secondary" onClick={handleDiscard} disabled={saving !== null}>
                Discard
              </Button>
              <span className="text-sm text-text-tertiary">Unsaved changes ({changes + blocked.length})</span>
            </SaveBar>
          )}
          <UnsavedChangesGuard
            guard={guard}
            savingMessage={
              otherUnsaved
                ? 'Your changes are still being saved. Other changes on this page are not saved, so you will be asked again once the save ends.'
                : undefined
            }
          />
        </>
      }
    >
      <Anchor id="general" title={editable ? 'General' : 'Details'}>
        {editable ? (
          <>
            <Input
              label="Name"
              value={values.name}
              onChange={(e) => set('name', e.target.value)}
              placeholder="e.g. Production backend"
              error={errors.name}
              disabled={disabled}
            />
            <ReadOnlyValue label="Current expiry" value={expiry} />
            <Select
              label="Expires At"
              options={expiryOptions}
              value={values.expiresIn}
              onChange={(v) => set('expiresIn', v)}
              error={errors.expiresIn}
              disabled={disabled}
            />
            {draft.expiryReset && (
              <p role="status" className="text-xs text-warning">
                The expiry of this key changed elsewhere, so your choice was reset. Choose again.
              </p>
            )}
            {base.expires_at && !orgAdmin && (
              <p className="text-xs text-text-tertiary">Only organization admins can extend a key&apos;s expiry.</p>
            )}
          </>
        ) : (
          <>
            <ReadOnlyValue label="Name" value={base.name} />
            <ReadOnlyValue label="Current expiry" value={expiry} />
          </>
        )}
      </Anchor>
      <Anchor id="limits" title="Rate & Token Limits">
        {orgAdmin ? (
          <LimitFields
            values={values}
            results={limits}
            onChange={set}
            disabled={disabled}
            costOpen={costOpen}
            storedDaily={base.daily_cost_limit}
            storedMonthly={base.monthly_cost_limit}
          />
        ) : (
          <>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
              <ReadOnlyValue label="Daily Token Limit" value={readOnlyLimit(base.daily_token_limit)} />
              <ReadOnlyValue label="Monthly Token Limit" value={readOnlyLimit(base.monthly_token_limit)} />
              <ReadOnlyValue label="Requests per Minute" value={readOnlyLimit(base.requests_per_minute)} />
              <ReadOnlyValue label="Tokens / minute" value={readOnlyLimit(base.tokens_per_minute)} />
              <ReadOnlyValue label="Requests per Day" value={readOnlyLimit(base.requests_per_day)} />
            </div>
            <p className="text-xs text-text-tertiary">Only organization admins can change key limits.</p>
          </>
        )}
      </Anchor>
      {orgAdmin && (
        <Anchor id="model-access" title="Model Access">
          <ModelAccessSection
            access={access}
            available={available}
            saving={saving === 'access'}
            disabled={disabled}
            onSave={() => void runLocked('access', saveAccess)}
          />
        </Anchor>
      )}
    </SectionedPage>
  )
}

function Unavailable({ message }: { message: string }) {
  return (
    <>
      <PageHeader title="API Key" />
      <div className="rounded-lg border border-border bg-bg-secondary p-12 text-center">
        <p className="mb-4 text-sm text-text-tertiary">{message}</p>
        <Link to="/keys" className="text-sm text-accent hover:underline">
          Back to API keys
        </Link>
      </div>
    </>
  )
}

const NOT_FOUND = 'API key not found. It may have been revoked.'

function KeyLoader({ keyId }: { keyId: string }) {
  const { data: me, isError: meError, refetch: refetchMe } = useMe()
  const { data, error, isError, refetch } = useAPIKey(me?.org_id ?? '', keyId)
  // An id that leads to another endpoint answers with something else.
  const apiKey = data?.id === keyId ? data : undefined

  if (me && apiKey) {
    // Session keys have no page: the list offers nothing for them.
    if (apiKey.key_type === 'session_key') return <Unavailable message={NOT_FOUND} />
    const reload = async () => {
      const result = await refetch()
      return { fresh: result.isError ? undefined : result.data, lost: lostBy(result.error) }
    }
    return <KeyEditor me={me} apiKey={apiKey} lost={lostBy(error)} reload={reload} />
  }
  if (me && !me.org_id) return <Unavailable message="Your account does not belong to an organization." />
  const lost = lostBy(error)
  if (lost === 'forbidden') return <Unavailable message="You do not have permission to view this key." />
  if (lost === 'deleted' || data) return <Unavailable message={NOT_FOUND} />
  return (
    <>
      <PageHeader title="API Key" />
      {meError || isError ? (
        <LoadError
          message="Failed to load the API key."
          onRetry={() => {
            void refetchMe()
            if (me) void refetch()
          }}
        />
      ) : (
        <div aria-label="Loading" className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
      )}
    </>
  )
}

export default function KeyPage() {
  const { keyId = '' } = useParams<{ keyId: string }>()
  return <KeyLoader key={keyId} keyId={keyId} />
}
