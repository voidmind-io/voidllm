import { useCallback, useEffect, useRef, useState } from 'react'
import type { KeyboardEvent } from 'react'
import type { PIIPolicyResponse, PIIScope, PIITermType } from '../../../hooks/usePIIPolicy'
import { useDeletePIIPolicy, useSavePIIPolicy } from '../../../hooks/usePIIPolicy'
import { useToast } from '../../../hooks/useToast'
import { ApiError } from '../../../api/client'
import { isSessionCurrent, sessionToken } from '../../../lib/session'
import { Button } from '../../ui/Button'
import { Input } from '../../ui/Input'
import { Select } from '../../ui/Select'
import { Banner } from '../../ui/Banner'
import { ConfirmDialog } from '../../ui/Dialog'
import { Section } from './Section'
import { TriStateField } from './TriStateField'
import { TermList } from './TermList'
import { NoModelNotice } from './NoModelNotice'
import {
  MAX_MERGED_NEVER_MASK,
  MAX_TERMS,
  MAX_TERM_LENGTH,
  RULES,
  TERM_TYPES,
  draftFromPolicy,
  NOT_IN_FORCE_MESSAGE,
  removalTexts,
  describeChanges,
  draftToPolicy,
  droppedChanges,
  lockLabel,
  overLimit,
  policyErrorMessage,
  rebaseDraft,
  sameTerm,
  sameWord,
  termError,
  validateScores,
  type Draft,
  type TheirChanges,
} from './policyForm'

export interface PrivacyPolicyFormProps {
  scope: PIIScope
  id: string
  data: PIIPolicyResponse
  /** The form is kept mounted but out of sight, so menus must close. */
  hidden: boolean
  /** Org admins may loosen a stored team policy and remove a policy. */
  isOrgAdmin: boolean
  /** Fetches the latest stored policy. */
  reload: () => Promise<PIIPolicyResponse | undefined>
  /** Reports after each write whether the instance has put it in force. */
  onApplied: (applied: boolean) => void
  /** Called when the server refuses a write for lack of the license. */
  onUnlicensed: () => void
  onDirtyChange: (dirty: boolean) => void
}

const KEPT_REASON = 'Only an organization admin can turn this off.'

export function PrivacyPolicyForm({
  scope,
  id,
  data,
  hidden,
  isOrgAdmin,
  reload,
  onApplied,
  onUnlicensed,
  onDirtyChange,
}: PrivacyPolicyFormProps) {
  const { toast, dismiss } = useToast()
  const save = useSavePIIPolicy(scope, id)
  const remove = useDeletePIIPolicy(scope, id)

  // base is the stored policy the edits started from; draft holds the edits.
  const [base, setBase] = useState(data)
  const [draft, setDraft] = useState<Draft>(() => draftFromPolicy(data.policy))
  const [alwaysInput, setAlwaysInput] = useState('')
  const [alwaysType, setAlwaysType] = useState<PIITermType>('NAME')
  const [alwaysError, setAlwaysError] = useState<string>()
  const [neverInput, setNeverInput] = useState('')
  const [neverError, setNeverError] = useState<string>()
  const [conflict, setConflict] = useState(false)
  const [theirChanges, setTheirChanges] = useState<TheirChanges>()
  const [reloading, setReloading] = useState(false)
  const [confirmRemove, setConfirmRemove] = useState(false)
  const [notRemoved, setNotRemoved] = useState(false)
  // Counts refused writes, to bring the notice into view each time.
  const [conflicts, setConflicts] = useState(0)
  const noticeRef = useRef<HTMLDivElement>(null)
  const errorToasts = useRef<string[]>([])

  const showError = (message: string) => {
    errorToasts.current.push(toast({ variant: 'error', message }))
  }
  // Error toasts stay until closed and may cover the buttons, so the next
  // action of the user takes them away.
  const dismissErrors = useCallback(() => {
    errorToasts.current.forEach(dismiss)
    errorToasts.current = []
  }, [dismiss])
  useEffect(() => dismissErrors(), [draft, alwaysInput, neverInput, alwaysType, dismissErrors])

  useEffect(() => {
    if (conflicts > 0) noticeRef.current?.scrollIntoView?.({ block: 'nearest' })
  }, [conflicts])

  function noteConflict() {
    setConflict(true)
    setTheirChanges(undefined)
    setConflicts((n) => n + 1)
  }

  // A confirmation must not come back by itself when the form is shown again.
  if (hidden && confirmRemove) setConfirmRemove(false)

  const lockedBy = data.locked_by
  const toPolicy = (d: Draft) => draftToPolicy(d, scope, lockedBy, base.policy)
  const serialize = (d: Draft) => JSON.stringify(toPolicy(d))
  const edited = serialize(draft) !== serialize(draftFromPolicy(base.policy))
  const pending = alwaysInput.trim() !== '' || neverInput.trim() !== ''
  const dropped = droppedChanges(draft, lockedBy, base.policy)
  // A dropped switch is still an edit: it must not be replaced or lost unseen.
  const dirty = edited || pending || dropped.length > 0

  function adopt(next: PIIPolicyResponse) {
    setBase(next)
    setDraft(draftFromPolicy(next.policy))
    setAlwaysInput('')
    setNeverInput('')
    setAlwaysError(undefined)
    setNeverError(undefined)
    setConflict(false)
  }

  // A newer stored policy replaces an untouched form. With edits the base, and
  // with it the revision sent on save, stays until the user reloads.
  useEffect(() => {
    onDirtyChange(dirty)
  }, [dirty, onDirtyChange])
  useEffect(() => () => onDirtyChange(false), [onDirtyChange])

  const newer = data.revision !== base.revision
  if (newer && !dirty) adopt(data)
  const stale = conflict || (newer && dirty && !save.isPending && !remove.isPending)

  // The session the edits belong to. Once it is over, leaving must not be held
  // up, or the data would stay on screen.
  const [session] = useState(sessionToken)
  useEffect(() => {
    if (!dirty) return
    const warn = (e: BeforeUnloadEvent) => {
      if (isSessionCurrent() && sessionToken() === session) e.preventDefault()
    }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [dirty, session])

  const scoreErrors = validateScores(draft, data, base.policy, isOrgAdmin)
  const alwaysOver = overLimit(draft.alwaysMask.length)
  const neverOver = scope === 'org' ? overLimit(draft.neverMask.length) : undefined
  const hasErrors = Boolean(
    scoreErrors.minScore || scoreErrors.commonWordMinScore || alwaysOver || neverOver,
  )
  // Below org admin, what the stored team policy turns on or lists stays.
  const locksStored = scope === 'team' && !isOrgAdmin
  const stored = base.policy
  const allowOff = scope === 'org'
  const busy = save.isPending || remove.isPending
  const texts = removalTexts(scope, { unreadable: false, licensed: true })
  const inheritedNever = data.inherited.never_mask_count
  const mergedNeverHigh =
    scope === 'org' && inheritedNever + draft.neverMask.length > MAX_MERGED_NEVER_MASK
  const overridden = (theirChanges?.overridden ?? []).filter(
    (label) => !dropped.some((d) => d.label === label),
  )

  async function reloadKeepingEdits() {
    dismissErrors()
    setReloading(true)
    const latest = await reload()
    setReloading(false)
    if (!latest) {
      showError('Failed to load the latest policy. Your changes are kept.')
      return
    }
    const before = draftFromPolicy(base.policy)
    const theirs = draftFromPolicy(latest.policy)
    // The form is disabled while reloading, so draft is current.
    setTheirChanges(describeChanges(before, draft, theirs))
    setDraft(rebaseDraft(before, draft, theirs))
    setBase(latest)
    setConflict(false)
  }

  function handleSave() {
    dismissErrors()
    setNotRemoved(false)
    save.mutate(
      { policy: toPolicy(draft), revision: base.revision },
      {
        onSuccess: (saved) => {
          adopt(saved)
          setTheirChanges(undefined)
          onApplied(saved.active)
          toast(
            saved.active
              ? { variant: 'success', message: 'Privacy policy saved' }
              : { variant: 'info', message: NOT_IN_FORCE_MESSAGE },
          )
        },
        onError: (err) => {
          if (err instanceof ApiError && err.code === 'pii_policy_conflict') {
            // The notice in the form says it; a toast would cover the buttons.
            noteConflict()
            // Refreshes the cache for Discard; the base of the edits stays.
            void reload()
            return
          }
          // The refetched license switches the tab.
          if (err instanceof ApiError && err.code === 'feature_unavailable') onUnlicensed()
          showError(policyErrorMessage(err))
        },
      },
    )
  }

  function handleDiscard() {
    dismissErrors()
    setNotRemoved(false)
    adopt(data)
    setTheirChanges(undefined)
  }

  function handleRemove() {
    dismissErrors()
    setNotRemoved(false)
    remove.mutate(base.revision, {
      onSuccess: async ({ applied }) => {
        setConfirmRemove(false)
        const latest = await reload()
        if (latest) adopt(latest)
        setTheirChanges(undefined)
        onApplied(applied)
        toast(
          applied
            ? { variant: 'success', message: texts.removed }
            : { variant: 'info', message: NOT_IN_FORCE_MESSAGE },
        )
      },
      onError: (err) => {
        setConfirmRemove(false)
        if (err instanceof ApiError && err.code === 'pii_policy_conflict') {
          noteConflict()
          setNotRemoved(true)
          void reloadKeepingEdits()
          return
        }
        showError(policyErrorMessage(err))
      },
    })
  }

  function addAlways() {
    const term = alwaysInput.trim()
    const entry = { term, type: alwaysType }
    const error = termError(
      term,
      draft.alwaysMask.length,
      draft.alwaysMask.some((t) => sameTerm(t, entry)),
    )
    setAlwaysError(error)
    if (error) return
    setDraft((d) => ({ ...d, alwaysMask: [...d.alwaysMask, entry] }))
    setAlwaysInput('')
  }

  function addNever() {
    const term = neverInput.trim()
    const error = termError(
      term,
      draft.neverMask.length,
      draft.neverMask.some((t) => sameWord(t, term)),
    )
    setNeverError(error)
    if (error) return
    setDraft((d) => ({ ...d, neverMask: [...d.neverMask, term] }))
    setNeverInput('')
  }

  const onEnter = (add: () => void) => (e: KeyboardEvent) => {
    if (e.key !== 'Enter' || e.nativeEvent.isComposing) return
    e.preventDefault()
    add()
  }

  const inheritedFrom = scope === 'org' ? 'global configuration' : 'organization'

  return (
    <fieldset disabled={busy || reloading} className="min-w-0 space-y-6">
      {(stale || theirChanges) && (
        <div key={conflicts} ref={noticeRef} role="alert" className="space-y-3">
          {stale && (
            <div className="space-y-3">
              <Banner
                variant="warning"
                title="Someone else saved this policy"
                description="Your changes are still here and have not been saved. Reload to apply them on top of the latest version, then review and save."
              />
              <Button variant="secondary" size="sm" loading={reloading} onClick={() => void reloadKeepingEdits()}>
                Reload and keep my changes
              </Button>
            </div>
          )}
          {!stale && theirChanges && (
            <Banner
              variant="info"
              title={
                notRemoved
                  ? texts.notRemoved
                  : 'Latest version loaded. Review before you save.'
              }
              description={
                theirChanges.changed.length === 0
                  ? 'No setting differs from the version you started with.'
                  : `Changed by someone else: ${theirChanges.changed.join(', ')}.${
                      overridden.length > 0
                        ? ` Your value is kept for: ${overridden.join(', ')}.`
                        : ''
                    }${
                      theirChanges.combined.length > 0
                        ? ` Combined with your changes: ${theirChanges.combined.join(', ')}.`
                        : ''
                    }`
              }
            />
          )}
        </div>
      )}

      <Section title="Protection">
        <TriStateField
          label="PII filter"
          help="Replaces personal identifiers with pseudonyms before a request leaves for the provider."
          value={draft.enabled}
          inherited={data.inherited.enabled}
          lockedBy={lockedBy.enabled}
          allowOff={allowOff}
          keptReason={locksStored && stored.enabled === true ? KEPT_REASON : undefined}
          canResetLocked={isOrgAdmin}
          storedValue={stored.enabled}
          dropped={dropped.some((d) => d.field === 'enabled')}
          onChange={(enabled) => setDraft((d) => ({ ...d, enabled }))}
        />
      </Section>

      <Section title="Rule families" description="Email addresses, phone numbers and German IBANs are always detected while protection is on.">
        {RULES.map(({ key, label, help }) => (
          <TriStateField
            key={key}
            label={label}
            help={help}
            value={draft.rules[key]}
            inherited={data.inherited.rules[key]}
            lockedBy={lockedBy[`rules.${key}`]}
            allowOff={allowOff}
            keptReason={locksStored && stored.rules?.[key] === true ? KEPT_REASON : undefined}
            canResetLocked={isOrgAdmin}
            storedValue={stored.rules?.[key]}
            dropped={dropped.some((d) => d.field === `rules.${key}`)}
            onChange={(value) => setDraft((d) => ({ ...d, rules: { ...d.rules, [key]: value } }))}
          />
        ))}
      </Section>

      <Section
        title="Always mask"
        description={`Words or phrases that are always replaced, matched as whole words regardless of case. Up to ${MAX_TERMS} entries of ${MAX_TERM_LENGTH} characters each.`}
      >
        <p className="text-xs text-text-tertiary">
          {data.inherited.always_mask_count} inherited from the {inheritedFrom}. {draft.alwaysMask.length} of {MAX_TERMS} set here.
        </p>
        <div className="flex flex-wrap items-start gap-3">
          <div className="min-w-0 flex-1 basis-56">
            <Input
              label="Term to always mask"
              value={alwaysInput}
              onChange={(e) => {
                setAlwaysInput(e.target.value)
                setAlwaysError(undefined)
              }}
              onKeyDown={onEnter(addAlways)}
              error={alwaysError}
              autoComplete="off"
              spellCheck={false}
            />
          </div>
          <div className="w-44">
            <Select
              label="Type"
              value={alwaysType}
              onChange={(v) => setAlwaysType(v as PIITermType)}
              disabled={hidden || busy || reloading}
              options={TERM_TYPES}
            />
          </div>
          <Button variant="secondary" className="mt-7" onClick={addAlways}>
            Add term
          </Button>
        </div>
        {alwaysOver && (
          <p role="alert" className="text-sm text-error">{alwaysOver}</p>
        )}
        <TermList
          label="Always-mask terms"
          empty="No terms set here."
          items={draft.alwaysMask.map((t) => ({
            key: `${t.type}:${t.term}`,
            term: t.term,
            type: t.type,
            removable: !(locksStored && (stored.always_mask ?? []).some((s) => sameTerm(s, t))),
          }))}
          onRemove={(index) =>
            setDraft((d) => ({ ...d, alwaysMask: d.alwaysMask.filter((_, i) => i !== index) }))
          }
        />
        {locksStored && (stored.always_mask?.length ?? 0) > 0 && (
          <p className="text-xs text-text-tertiary">Only an organization admin can remove saved terms.</p>
        )}
      </Section>

      <Section
        title="Never mask"
        description="Words that name recognition and name rules leave untouched. Checksum and structured identifiers are masked regardless."
      >
        {scope === 'team' ? (
          <p className="text-sm text-text-tertiary">
            {lockLabel('org')}. {data.inherited.never_mask_count} words apply to this team.
          </p>
        ) : (
          <>
            <p className="text-xs text-text-tertiary">
              {data.inherited.never_mask_count} inherited from the {inheritedFrom}. {draft.neverMask.length} of {MAX_TERMS} set here.
            </p>
            <div className="flex flex-wrap items-start gap-3">
              <div className="min-w-0 flex-1 basis-56">
                <Input
                  label="Word to never mask"
                  value={neverInput}
                  onChange={(e) => {
                    setNeverInput(e.target.value)
                    setNeverError(undefined)
                  }}
                  onKeyDown={onEnter(addNever)}
                  error={neverError}
                  autoComplete="off"
                  spellCheck={false}
                />
              </div>
              <Button variant="secondary" className="sm:mt-7" onClick={addNever}>
                Add word
              </Button>
            </div>
            {mergedNeverHigh && (
              <p role="status" className="text-sm text-warning">
                Together with the {inheritedNever} inherited words this list may exceed the limit of{' '}
                {MAX_MERGED_NEVER_MASK}. Words in both lists count once, so the server decides when you save.
              </p>
            )}
            {neverOver && (
              <p role="alert" className="text-sm text-error">{neverOver}</p>
            )}
            <TermList
              label="Never-mask words"
              empty="No words set here."
              items={draft.neverMask.map((term) => ({ key: term, term, removable: true }))}
              onRemove={(index) =>
                setDraft((d) => ({ ...d, neverMask: d.neverMask.filter((_, i) => i !== index) }))
              }
            />
          </>
        )}
      </Section>

      <Section
        title="Name recognition"
        description="Tunes the model that finds names, organizations and places. Leave a field empty to inherit."
      >
        {!data.model_detection && <NoModelNotice />}
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <Input
            label="Minimum confidence (min_score)"
            inputMode="decimal"
            value={draft.minScore}
            onChange={(e) => setDraft((d) => ({ ...d, minScore: e.target.value }))}
            placeholder={`Inherited: ${data.inherited.ner.min_score}`}
            description={`How sure the model must be, above 0 up to 1. Lower masks more. ${scoreErrors.minScoreHint ?? (draft.minScore.trim() === '' ? 'Inherited.' : 'Set here.')}`}
            error={scoreErrors.minScore}
          />
          <Input
            label="Confidence for everyday words (common_word_min_score)"
            inputMode="decimal"
            value={draft.commonWordMinScore}
            onChange={(e) => setDraft((d) => ({ ...d, commonWordMinScore: e.target.value }))}
            placeholder={`Inherited: ${data.inherited.ner.common_word_min_score}`}
            description={`Names that are also ordinary words are masked only from this confidence. Lower masks more. ${scoreErrors.commonWordMinScoreHint ?? (draft.commonWordMinScore.trim() === '' ? 'Inherited.' : 'Set here.')}`}
            error={scoreErrors.commonWordMinScore}
          />
        </div>
        <TriStateField
          label="Context rule"
          help='Keeps occupation words after an article, such as "the senior Baker", from being masked as names.'
          value={draft.contextRule}
          inherited={data.inherited.ner.context_rule}
          lockedBy={lockedBy['ner.context_rule']}
          allowOff
          canResetLocked={isOrgAdmin}
          storedValue={stored.ner?.context_rule}
          dropped={false}
          onChange={(contextRule) => setDraft((d) => ({ ...d, contextRule }))}
        />
      </Section>

      <div className="flex flex-wrap items-center justify-end gap-3">
        {/* An unreadable policy is removed from the notice above the form. */}
        {isOrgAdmin && data.configured && !data.unreadable && (
          <Button variant="destructive" className="mr-auto" disabled={busy} onClick={() => setConfirmRemove(true)}>
            {texts.title}
          </Button>
        )}
        <p role="status" className="text-sm text-warning">
          {pending
            ? 'A typed term is not added yet. Add it or clear the field.'
            : dropped.length > 0
              ? `Cannot be saved: ${dropped.map((d) => d.label).join(', ')}.`
              : dirty
                ? 'Unsaved changes'
                : ''}
        </p>
        <Button variant="secondary" disabled={!dirty || busy} onClick={handleDiscard}>
          Discard
        </Button>
        <Button loading={save.isPending} disabled={!edited || pending || hasErrors || busy} onClick={handleSave}>
          Save policy
        </Button>
      </div>

      <ConfirmDialog
        open={confirmRemove}
        onClose={() => setConfirmRemove(false)}
        title={texts.title}
        description={`${texts.description}${dirty ? ' Unsaved changes are discarded.' : ''}`}
        confirmLabel="Remove policy"
        loading={remove.isPending}
        onConfirm={handleRemove}
      />
    </fieldset>
  )
}
