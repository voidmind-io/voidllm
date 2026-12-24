import { useRef, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { ApiError } from '../../api/client'
import { LoadError } from '../../components/features/privacy/LoadError'
import { UnsavedChangesGuard } from '../../components/features/UnsavedChangesGuard'
import { Anchor, SaveBar, SectionedPage } from '../../components/layout/SectionedPage'
import { Badge } from '../../components/ui/Badge'
import { Banner } from '../../components/ui/Banner'
import { Button } from '../../components/ui/Button'
import { ConfirmDialog } from '../../components/ui/Dialog'
import { Input } from '../../components/ui/Input'
import { KeyHint } from '../../components/ui/KeyHint'
import { PageHeader } from '../../components/ui/PageHeader'
import { Select } from '../../components/ui/Select'
import { TimeAgo } from '../../components/ui/TimeAgo'
import {
  apiKeyQueryKey,
  useAPIKey,
  useKeyModelAccess,
  useSetKeyModelAccess,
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
import { formatDate } from '../../lib/utils'
import {
  buildPatch,
  changedFields,
  editExpiryOptions,
  limitErrorCount,
  mergeValues,
  parseLimits,
  validateEdit,
  valuesFromKey,
  type EditValues,
} from './keyForm'
import { keyTypeBadgeVariant, keyTypeLabels } from './labels'
import { LimitFields } from './LimitFields'
import { ModelChecklist } from './ModelChecklist'

/** Why the server no longer lets this page save, or null. */
type Lost = 'deleted' | 'forbidden' | null

/** What a failed fetch says about the key itself; other errors say nothing. */
function lostBy(error: unknown): Lost {
  const status = error instanceof ApiError ? error.status : undefined
  return status === 404 ? 'deleted' : status === 403 ? 'forbidden' : null
}

function sameModels(a: string[], b: string[]): boolean {
  return a.length === b.length && a.every((m) => b.includes(m))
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
  // A refetch updates every field the user has not touched and leaves the others.
  if (apiKey !== draft.seen) {
    setDraft({
      seen: apiKey,
      base: apiKey,
      values: mergeValues(draft.values, valuesFromKey(draft.base), valuesFromKey(apiKey)),
    })
  }
  const { base, values } = draft

  const access = useKeyModelAccess(orgId, apiKey.id, orgAdmin)
  const available = useAvailableModels(orgAdmin)
  const stored = access.data?.models
  // Null until the user touches the list, so that it follows the server.
  const [selection, setSelection] = useState<string[] | null>(null)
  const selected = selection ?? stored ?? []
  const accessChanged = orgAdmin && stored !== undefined && selection !== null && !sameModels(selection, stored)

  const [attempted, setAttempted] = useState(false)
  const [jump, setJump] = useState(0)
  const [confirmOpen, setConfirmOpen] = useState(false)

  const costOpen = useCostLimitsAvailable()
  const now = useNow()
  const updateKey = useUpdateAPIKey(orgId)
  const setAccess = useSetKeyModelAccess(orgId)
  const queryClient = useQueryClient()
  const { toast } = useToast()

  const [saving, setSaving] = useState(false)
  const savingRef = useRef(false)
  const changes = editable ? changedFields(values, base) + (accessChanged ? 1 : 0) : 0
  const guard = useUnsavedChanges(changes > 0, saving)

  const limits = parseLimits(values, costOpen, base)
  const limitErrors = orgAdmin ? limitErrorCount(limits) : 0
  const errors = attempted ? validateEdit(values, base, orgAdmin) : {}
  const disabled = saving || lost !== null

  function set(field: keyof EditValues, value: string) {
    setDraft((d) => ({ ...d, values: { ...d.values, [field]: value } }))
  }

  async function save() {
    const patch = buildPatch(values, base, { orgAdmin, costOpen })
    const failures: string[] = []
    let accessSaved = false
    let updated: APIKeyResponse | undefined

    if (accessChanged && selection) {
      try {
        await setAccess.mutateAsync({ keyId: base.id, models: selection })
        accessSaved = true
        setSelection(null)
      } catch (err) {
        failures.push(`Model access was not saved: ${err instanceof Error ? err.message : 'Unknown error'}`)
      }
    }
    if (Object.keys(patch).length > 0) {
      try {
        updated = await updateKey.mutateAsync({ keyId: base.id, params: patch })
      } catch (err) {
        failures.push(`The key was not saved: ${err instanceof Error ? err.message : 'Unknown error'}`)
      }
    }

    // Form and cache take the same state: a fresh read, or else the response.
    const { fresh, lost: gone } = await reload()
    if (orgAdmin) void access.refetch()
    const patchFailed = Object.keys(patch).length > 0 && updated === undefined
    if (!patchFailed) {
      const saved = fresh ?? (updated ? { ...updated, last_used_at: base.last_used_at } : base)
      // Writing to the cache clears the query's error, which must stay when
      // the key is revoked or out of reach.
      if (!fresh && !gone && updated) queryClient.setQueryData(apiKeyQueryKey(orgId, saved.id), saved)
      setDraft({ seen: saved, base: saved, values: valuesFromKey(saved) })
      setAttempted(false)
    }

    if (failures.length > 0) {
      // The refusal may mean the key or the caller's role has changed.
      void queryClient.invalidateQueries({ queryKey: ['me'] })
      if (accessSaved) failures.push('The model access change was saved.')
      else if (updated) failures.push('The other changes were saved.')
      toast({ variant: 'error', message: failures.join(' ') })
      return
    }
    guard.saved()
    if (accessSaved || updated) toast({ variant: 'success', message: 'API key updated' })
  }

  async function run() {
    if (savingRef.current) return
    savingRef.current = true
    setSaving(true)
    try {
      await save()
    } finally {
      savingRef.current = false
      setSaving(false)
    }
  }

  function handleSave() {
    setAttempted(true)
    if (Object.keys(validateEdit(values, base, orgAdmin)).length > 0 || limitErrors > 0) {
      setJump((n) => n + 1)
      return
    }
    // An empty list is no restriction at all, which removing models must not
    // turn into unnoticed.
    if (accessChanged && selected.length === 0) {
      setConfirmOpen(true)
      return
    }
    void run()
  }

  function handleDiscard() {
    setDraft((d) => ({ ...d, values: valuesFromKey(d.base) }))
    setSelection(null)
    setAttempted(false)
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
        general: Object.keys(errors).length || undefined,
        limits: (attempted && limitErrors) || undefined,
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
          {changes > 0 && (
            <SaveBar>
              <Button onClick={handleSave} loading={saving} disabled={lost !== null || limitErrors > 0}>
                Save Changes
              </Button>
              <Button variant="secondary" onClick={handleDiscard} disabled={saving}>
                Discard
              </Button>
              <span className="text-sm text-text-tertiary">Unsaved changes ({changes})</span>
            </SaveBar>
          )}
          <ConfirmDialog
            open={confirmOpen}
            onClose={() => setConfirmOpen(false)}
            onConfirm={() => {
              setConfirmOpen(false)
              void run()
            }}
            title="Allow all models?"
            description="No model is selected. An empty list does not block the key: it can then use every model its team and organization allow."
            confirmLabel="Allow all models"
          />
          <UnsavedChangesGuard guard={guard} />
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
              options={editExpiryOptions(base.expires_at, orgAdmin, now)}
              value={values.expiresIn}
              onChange={(v) => set('expiresIn', v)}
              error={errors.expiresIn}
              disabled={disabled}
            />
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
          {stored === undefined ? (
            access.isError ? (
              <LoadError message="Failed to load the model access." onRetry={() => void access.refetch()} />
            ) : (
              <div aria-label="Loading model access" className="h-24 animate-pulse rounded-lg bg-bg-tertiary" />
            )
          ) : (
            <>
              <p className="text-sm text-text-secondary">
                {selected.length === 0
                  ? 'No model is selected, so this key can use every model its team and organization allow.'
                  : 'This key can use only the selected models.'}
              </p>
              <ModelChecklist
                available={available}
                selected={selected}
                stored={stored}
                // Back at the stored list counts as untouched again, so that it
                // does not undo a later change made elsewhere.
                onChange={(next) => setSelection(sameModels(next, stored) ? null : next)}
                disabled={disabled}
              />
            </>
          )}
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
