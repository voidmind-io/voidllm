// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

import { useState } from 'react'
import { Input } from '../ui/Input'
import { Button } from '../ui/Button'
import { Badge } from '../ui/Badge'
import { Toggle } from '../ui/Toggle'
import { Select } from '../ui/Select'
import { Table } from '../ui/Table'
import type { Column } from '../ui/Table'
import { Dialog, ConfirmDialog } from '../ui/Dialog'
import { CopyButton } from '../ui/CopyButton'
import { useToast } from '../../hooks/useToast'
import { useLicense } from '../../hooks/useLicense'
import { ApiError } from '../../api/client'
import { formatDate } from '../../lib/utils'
import {
  useBudgetAlerts,
  useBudgetAlertEvents,
  useCreateBudgetAlert,
  useUpdateBudgetAlert,
  useDeleteBudgetAlert,
  useTestBudgetAlert,
  type BudgetAlertChannel,
  type BudgetAlertEvent,
  type BudgetAlertKind,
} from '../../hooks/useBudgetAlerts'

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

const MAX_THRESHOLDS = 5
const THRESHOLD_PRESETS = [50, 80, 90, 100]
const SCOPE_OPTIONS = ['org', 'team', 'user', 'key'] as const
const DOCS_URL = 'https://github.com/voidmind-io/voidllm/blob/main/docs/guides/budget-alerts.md'

const KIND_OPTIONS = [
  { value: 'slack', label: 'Slack' },
  { value: 'teams', label: 'Microsoft Teams' },
  { value: 'webhook', label: 'Generic webhook' },
]

const KIND_LABEL: Record<BudgetAlertKind, string> = {
  slack: 'Slack',
  teams: 'Teams',
  webhook: 'Webhook',
}

const KIND_HELP: Record<BudgetAlertKind, string> = {
  slack: 'Paste an incoming webhook URL from your Slack app.',
  teams:
    'Paste the URL of a Teams Workflows webhook. The workflow must allow anyone to trigger it.',
  webhook: 'Receives a signed JSON POST. The signing secret is shown once after creation.',
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

function errorMessage(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback
}

/** True for the license gate of create, enable and test, not for plain permission errors. */
function isFeatureUnavailable(err: unknown): boolean {
  return err instanceof ApiError && err.status === 403 && err.code === 'feature_unavailable'
}

/** Message shown next to a row after a test delivery failed. */
function testFailureMessage(res: { status_code: number; error: string }): string {
  if (res.error === 'http_error') return `HTTP ${res.status_code}`
  if (res.error === 'unreachable') return 'Destination unreachable'
  return res.error || `HTTP ${res.status_code}`
}

function KindIcon({ kind }: { kind: BudgetAlertKind }) {
  const path =
    kind === 'webhook'
      ? 'M10 13a5 5 0 007.07 0l3-3a5 5 0 00-7.07-7.07l-1.5 1.5M14 11a5 5 0 00-7.07 0l-3 3a5 5 0 007.07 7.07l1.5-1.5'
      : 'M21 15a2 2 0 01-2 2H7l-4 4V5a2 2 0 012-2h14a2 2 0 012 2z'
  return (
    <svg
      aria-hidden="true"
      className="h-4 w-4 shrink-0 text-text-tertiary"
      fill="none"
      viewBox="0 0 24 24"
      stroke="currentColor"
      strokeWidth={2}
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d={path} />
    </svg>
  )
}

function eventStatusVariant(status: string): 'success' | 'error' | 'warning' | 'muted' {
  if (status === 'sent') return 'success'
  if (status === 'failed') return 'error'
  if (status === 'pending' || status === 'retrying') return 'warning'
  return 'muted'
}

// ---------------------------------------------------------------------------
// Threshold chips
// ---------------------------------------------------------------------------

interface ThresholdPickerProps {
  value: number[]
  onChange: (next: number[]) => void
  error?: string
  disabled?: boolean
}

function ThresholdPicker({ value, onChange, error, disabled }: ThresholdPickerProps) {
  const [custom, setCustom] = useState('')
  const [customError, setCustomError] = useState<string | undefined>()

  function add(n: number) {
    if (value.includes(n)) return
    if (value.length >= MAX_THRESHOLDS) {
      setCustomError(`At most ${MAX_THRESHOLDS} thresholds`)
      return
    }
    setCustomError(undefined)
    onChange([...value, n].sort((a, b) => a - b))
  }

  function remove(n: number) {
    setCustomError(undefined)
    onChange(value.filter((v) => v !== n))
  }

  function handleAddCustom() {
    const trimmed = custom.trim()
    const n = Number(trimmed)
    if (trimmed === '' || !Number.isInteger(n) || n < 1 || n > 100) {
      setCustomError('Enter a whole number between 1 and 100')
      return
    }
    if (value.includes(n)) {
      setCustomError(`${n}% is already added`)
      return
    }
    add(n)
    if (value.length < MAX_THRESHOLDS) setCustom('')
  }

  const shownError = customError ?? error

  return (
    <fieldset className="space-y-2" disabled={disabled}>
      <legend className="block text-sm font-medium text-text-secondary mb-1.5">
        Thresholds (% of budget)
      </legend>
      <div className="flex flex-wrap gap-2" aria-label="Selected thresholds">
        {value.length === 0 && <span className="text-xs text-text-tertiary">None selected</span>}
        {value.map((n) => (
          <span
            key={n}
            className="inline-flex items-center gap-1 rounded-md bg-accent/15 px-2 py-0.5 text-xs font-medium text-accent"
          >
            {n}%
            <button
              type="button"
              aria-label={`Remove ${n}%`}
              onClick={() => remove(n)}
              className="cursor-pointer hover:text-text-primary focus:outline-none focus:ring-2 focus:ring-accent rounded"
            >
              ×
            </button>
          </span>
        ))}
      </div>
      <div className="flex flex-wrap items-center gap-2">
        {THRESHOLD_PRESETS.filter((p) => !value.includes(p)).map((p) => (
          <Button key={p} type="button" variant="ghost" size="sm" onClick={() => add(p)}>
            + {p}%
          </Button>
        ))}
      </div>
      <div className="flex items-start gap-2">
        <div className="w-32">
          <Input
            aria-label="Custom threshold percent"
            type="number"
            min={1}
            max={100}
            value={custom}
            onChange={(e) => {
              setCustom(e.target.value)
              setCustomError(undefined)
            }}
            placeholder="Custom %"
          />
        </div>
        <Button type="button" variant="secondary" size="sm" onClick={handleAddCustom} className="mt-1">
          Add
        </Button>
      </div>
      {shownError && (
        <p role="alert" className="text-xs text-error">
          {shownError}
        </p>
      )}
    </fieldset>
  )
}

// ---------------------------------------------------------------------------
// Create / edit dialog
// ---------------------------------------------------------------------------

interface ChannelFormErrors {
  name?: string
  url?: string
  thresholds?: string
}

interface ChannelDialogProps {
  orgId: string
  channel: BudgetAlertChannel | null
  open: boolean
  onClose: () => void
  onSecret: (secret: string) => void
  /** Whether the license allows enabling channels; without it a channel can only be disabled. */
  licensed: boolean
  onUnlicensed: () => void
}

function ChannelDialog({ orgId, channel, open, onClose, onSecret, licensed, onUnlicensed }: ChannelDialogProps) {
  const isEdit = channel !== null
  const [name, setName] = useState(channel?.name ?? '')
  const [kind, setKind] = useState<BudgetAlertKind>(channel?.kind ?? 'slack')
  const [url, setUrl] = useState('')
  const [thresholds, setThresholds] = useState<number[]>(channel?.thresholds ?? [80, 100])
  const [scopes, setScopes] = useState<string[]>(channel?.scopes ?? [])
  const [enabled, setEnabled] = useState(channel?.enabled ?? true)
  const [rotate, setRotate] = useState(false)
  const [errors, setErrors] = useState<ChannelFormErrors>({})

  const create = useCreateBudgetAlert(orgId)
  const update = useUpdateBudgetAlert(orgId)
  const { toast } = useToast()
  const pending = create.isPending || update.isPending

  function validate(): ChannelFormErrors {
    const errs: ChannelFormErrors = {}
    if (!name.trim()) errs.name = 'Name is required'
    const trimmedUrl = url.trim()
    if (!isEdit && !trimmedUrl) errs.url = 'URL is required'
    else if (trimmedUrl && !/^https?:\/\/\S+$/i.test(trimmedUrl)) {
      errs.url = 'Enter a valid http(s) URL'
    }
    if (thresholds.length === 0) errs.thresholds = 'Add at least one threshold'
    else if (thresholds.length > MAX_THRESHOLDS) {
      errs.thresholds = `At most ${MAX_THRESHOLDS} thresholds`
    }
    return errs
  }

  function toggleScope(scope: string) {
    setScopes((prev) => (prev.includes(scope) ? prev.filter((s) => s !== scope) : [...prev, scope]))
  }

  function handleSave() {
    const errs = validate()
    setErrors(errs)
    if (Object.keys(errs).length > 0) return

    const onSuccess = (res: { signing_secret?: string }) => {
      toast({ variant: 'success', message: isEdit ? 'Alert channel updated' : 'Alert channel created' })
      onClose()
      if (res.signing_secret) onSecret(res.signing_secret)
    }
    const onError = (err: unknown) => {
      if (isFeatureUnavailable(err)) onUnlicensed()
      toast({ variant: 'error', message: errorMessage(err, 'Failed to save alert channel') })
    }

    if (isEdit) {
      update.mutate(
        {
          id: channel.id,
          name: name.trim(),
          ...(url.trim() ? { url: url.trim() } : {}),
          thresholds,
          scopes,
          enabled,
          ...(rotate ? { rotate_signing_secret: true } : {}),
        },
        { onSuccess, onError },
      )
    } else {
      create.mutate(
        { name: name.trim(), kind, url: url.trim(), thresholds, scopes, enabled },
        { onSuccess, onError },
      )
    }
  }

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={isEdit ? 'Edit alert channel' : 'Add alert channel'}
      closeDisabled={pending}
      footer={
        <div className="flex justify-end gap-3">
          <Button variant="secondary" onClick={onClose} disabled={pending}>
            Cancel
          </Button>
          <Button onClick={handleSave} loading={pending}>
            {isEdit ? 'Save changes' : 'Create channel'}
          </Button>
        </div>
      }
    >
      <div className="space-y-4">
        <Select
          label="Type"
          options={KIND_OPTIONS}
          value={kind}
          onChange={(v) => setKind(v as BudgetAlertKind)}
          disabled={isEdit || pending}
        />
        <p className="text-xs text-text-tertiary -mt-2">
          {KIND_HELP[kind]}{' '}
          <a href={DOCS_URL} target="_blank" rel="noopener noreferrer" className="text-accent hover:underline">
            Setup guide
          </a>
        </p>

        <Input
          label="Name"
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder="e.g. #finops-alerts"
          error={errors.name}
          disabled={pending}
        />

        <Input
          label="Webhook URL"
          type="password"
          autoComplete="off"
          value={url}
          onChange={(e) => setUrl(e.target.value)}
          placeholder={isEdit ? channel.url_hint : 'https://...'}
          description={
            isEdit
              ? 'Leave blank to keep the existing URL. HTTPS is required.'
              : 'HTTPS is required (plain http only if the server allows private destinations).'
          }
          error={errors.url}
          disabled={pending}
          className="font-mono"
        />

        <ThresholdPicker
          value={thresholds}
          onChange={setThresholds}
          error={errors.thresholds}
          disabled={pending}
        />

        <fieldset className="space-y-2" disabled={pending}>
          <legend className="block text-sm font-medium text-text-secondary mb-1.5">Scopes</legend>
          <div className="flex flex-wrap gap-4">
            {SCOPE_OPTIONS.map((s) => (
              <label key={s} className="inline-flex items-center gap-2 text-sm text-text-secondary cursor-pointer">
                <input
                  type="checkbox"
                  checked={scopes.includes(s)}
                  onChange={() => toggleScope(s)}
                  className="h-4 w-4 accent-accent"
                />
                {s}
              </label>
            ))}
          </div>
          <p className="text-xs text-text-tertiary">Select none to alert for all scopes.</p>
        </fieldset>

        {isEdit && channel.kind === 'webhook' && (
          <label className="inline-flex items-center gap-2 text-sm text-text-secondary cursor-pointer">
            <input
              type="checkbox"
              checked={rotate}
              onChange={() => setRotate((r) => !r)}
              disabled={pending}
              className="h-4 w-4 accent-accent"
            />
            Rotate signing secret on save
          </label>
        )}

        <Toggle
          label="Enabled"
          checked={enabled}
          onChange={setEnabled}
          disabled={pending || (!licensed && !channel?.enabled)}
        />
        {!licensed && (
          <p className="text-xs text-text-tertiary -mt-2">Enabling a channel requires a Pro or Enterprise license.</p>
        )}
      </div>
    </Dialog>
  )
}

// ---------------------------------------------------------------------------
// One-time signing secret dialog
// ---------------------------------------------------------------------------

function SigningSecretDialog({ secret, onClose }: { secret: string | null; onClose: () => void }) {
  return (
    <Dialog
      open={secret !== null}
      onClose={onClose}
      title="Signing secret"
      dismissible={false}
      footer={
        <div className="flex justify-end">
          <Button onClick={onClose}>Done</Button>
        </div>
      }
    >
      <div className="space-y-3">
        <p className="text-sm text-warning">
          This secret will not be shown again. Store it now; use it to verify the
          X-VoidLLM-Signature header on incoming requests.
        </p>
        <div className="flex items-center gap-2">
          <code
            aria-label="Signing secret"
            className="flex-1 break-all rounded-md bg-bg-tertiary px-3 py-2 font-mono text-xs text-text-primary"
          >
            {secret}
          </code>
          <CopyButton text={secret ?? ''} />
        </div>
      </div>
    </Dialog>
  )
}

// ---------------------------------------------------------------------------
// Channel row actions
// ---------------------------------------------------------------------------

type TestState = { status: 'loading' } | { status: 'ok'; code: number } | { status: 'error'; message: string }

function TestBadge({ state }: { state: TestState | undefined }) {
  if (!state) return null
  if (state.status === 'loading') return <Badge variant="muted">Testing…</Badge>
  if (state.status === 'ok') return <Badge variant="success">Delivered ({state.code})</Badge>
  return (
    <Badge variant="error" title={state.message}>
      Failed
    </Badge>
  )
}

// ---------------------------------------------------------------------------
// Main view
// ---------------------------------------------------------------------------

export interface BudgetAlertsViewProps {
  orgId: string
}

export function BudgetAlertsView({ orgId }: BudgetAlertsViewProps) {
  const { data: license } = useLicense()
  const licensed = !!license && Array.isArray(license.features) && license.features.includes('cost_reports')

  // History and the controls that only switch things off (disable, delete)
  // stay available without a license; create, enable and test need it.
  const channels = useBudgetAlerts(orgId)
  const events = useBudgetAlertEvents(orgId, 50)
  const update = useUpdateBudgetAlert(orgId)
  const remove = useDeleteBudgetAlert(orgId)
  const test = useTestBudgetAlert(orgId)
  const { toast } = useToast()

  const [dialog, setDialog] = useState<{ channel: BudgetAlertChannel | null } | null>(null)
  const [deleting, setDeleting] = useState<BudgetAlertChannel | null>(null)
  const [secret, setSecret] = useState<string | null>(null)
  const [tests, setTests] = useState<Record<string, TestState>>({})
  // Set when the server rejected an action with feature_unavailable. It only
  // counts while the license query does not report the feature, so a license
  // that becomes active again lifts the banner without a reload.
  const [serverGated, setServerGated] = useState(false)
  const gated = (!!license && !licensed) || (serverGated && !licensed)

  function handleToggle(ch: BudgetAlertChannel, enabled: boolean) {
    update.mutate(
      { id: ch.id, enabled },
      {
        onError: (err) => {
          if (isFeatureUnavailable(err)) setServerGated(true)
          toast({ variant: 'error', message: errorMessage(err, 'Failed to update channel') })
        },
      },
    )
  }

  async function handleTest(ch: BudgetAlertChannel) {
    setTests((prev) => ({ ...prev, [ch.id]: { status: 'loading' } }))
    try {
      // mutateAsync keeps every row's request independent; a shared mutate()
      // would only report the latest call.
      const res = await test.mutateAsync(ch.id)
      setTests((prev) => ({
        ...prev,
        [ch.id]: res.ok ? { status: 'ok', code: res.status_code } : { status: 'error', message: testFailureMessage(res) },
      }))
    } catch (err) {
      if (isFeatureUnavailable(err)) setServerGated(true)
      const message =
        err instanceof ApiError && err.status === 429
          ? 'Wait a few seconds before testing again'
          : errorMessage(err, 'Test failed')
      setTests((prev) => ({ ...prev, [ch.id]: { status: 'error', message } }))
    }
  }

  function handleDelete() {
    if (!deleting) return
    remove.mutate(deleting.id, {
      onSuccess: () => {
        toast({ variant: 'success', message: 'Alert channel deleted' })
        setDeleting(null)
      },
      onError: (err) => {
        toast({ variant: 'error', message: errorMessage(err, 'Failed to delete channel') })
        setDeleting(null)
      },
    })
  }

  const channelColumns: Column<BudgetAlertChannel>[] = [
    {
      key: 'name',
      header: 'Channel',
      render: (ch) => (
        <div className="flex items-center gap-2">
          <KindIcon kind={ch.kind} />
          <span className="font-medium text-text-primary">{ch.name}</span>
          <Badge variant="muted">{KIND_LABEL[ch.kind]}</Badge>
        </div>
      ),
    },
    {
      key: 'url',
      header: 'URL',
      render: (ch) => <span className="font-mono text-xs text-text-secondary">{ch.url_hint}</span>,
    },
    {
      key: 'thresholds',
      header: 'Thresholds',
      render: (ch) => (
        <div className="flex flex-wrap gap-1">
          {ch.thresholds.map((t) => (
            <Badge key={t} variant="default">
              {t}%
            </Badge>
          ))}
        </div>
      ),
    },
    {
      key: 'scopes',
      header: 'Scopes',
      render: (ch) =>
        ch.scopes.length === 0 ? (
          <span className="text-text-tertiary">All</span>
        ) : (
          <div className="flex flex-wrap gap-1">
            {ch.scopes.map((s) => (
              <Badge key={s} variant="muted">
                {s}
              </Badge>
            ))}
          </div>
        ),
    },
    {
      key: 'secret',
      header: 'Signing',
      render: (ch) =>
        ch.kind === 'webhook' ? (
          ch.has_signing_secret ? (
            <span className="text-xs text-text-secondary">Secret configured</span>
          ) : (
            <span className="text-xs text-text-tertiary">No secret</span>
          )
        ) : (
          <span className="text-text-tertiary">-</span>
        ),
    },
    {
      key: 'enabled',
      header: 'Enabled',
      render: (ch) => (
        <Toggle
          size="sm"
          aria-label={`Enable ${ch.name}`}
          checked={ch.enabled}
          onChange={(v) => handleToggle(ch, v)}
          disabled={update.isPending || (gated && !ch.enabled)}
        />
      ),
    },
    {
      key: 'actions',
      header: '',
      align: 'right',
      render: (ch) => (
        <div className="flex items-center justify-end gap-2">
          <TestBadge state={tests[ch.id]} />
          <Button
            variant="secondary"
            size="sm"
            aria-label={`Test ${ch.name}`}
            onClick={() => void handleTest(ch)}
            disabled={gated || tests[ch.id]?.status === 'loading'}
          >
            Test
          </Button>
          <Button
            variant="ghost"
            size="sm"
            aria-label={`Edit ${ch.name}`}
            onClick={() => setDialog({ channel: ch })}
          >
            Edit
          </Button>
          <Button
            variant="ghost"
            size="sm"
            aria-label={`Delete ${ch.name}`}
            className="text-error hover:text-error"
            onClick={() => setDeleting(ch)}
          >
            Delete
          </Button>
        </div>
      ),
    },
  ]

  const eventColumns: Column<BudgetAlertEvent>[] = [
    {
      key: 'time',
      header: 'Time',
      render: (e) => <span className="text-text-secondary">{formatDate(e.created_at)}</span>,
    },
    { key: 'channel', header: 'Channel', render: (e) => e.channel_name },
    {
      key: 'scope',
      header: 'Scope',
      render: (e) => (
        <span>
          <span className="text-text-tertiary">{e.scope}</span>{' '}
          <span className="text-text-primary">{e.scope_name || e.scope_id}</span>
        </span>
      ),
    },
    { key: 'metric', header: 'Metric', render: (e) => e.metric },
    { key: 'window', header: 'Window', render: (e) => e.window },
    { key: 'threshold', header: 'Threshold', render: (e) => `${e.threshold}%` },
    {
      key: 'status',
      header: 'Status',
      render: (e) => <Badge variant={eventStatusVariant(e.status)}>{e.status}</Badge>,
    },
    {
      key: 'error',
      header: 'Error',
      render: (e) =>
        e.last_error_code ? (
          <span className="font-mono text-xs text-error">{e.last_error_code}</span>
        ) : (
          <span className="text-text-tertiary">-</span>
        ),
    },
  ]

  return (
    <div className="space-y-6">
      {gated && (
        <div
          role="status"
          className="rounded-xl border border-warning/40 bg-warning/10 px-6 py-4 text-sm text-text-secondary"
        >
          <p className="font-medium text-text-primary">Budget alerts require a Pro or Enterprise license</p>
          <p className="mt-1">
            Creating, enabling and testing channels is unavailable. Existing channels can still be disabled
            or deleted, and the history stays visible.{' '}
            <a
              href="https://voidllm.ai"
              target="_blank"
              rel="noopener noreferrer"
              className="text-accent hover:underline"
            >
              Upgrade
            </a>
          </p>
        </div>
      )}
      <div className="rounded-xl border border-border bg-bg-secondary">
        <div className="px-6 py-4 border-b border-border flex items-center justify-between gap-4 max-lg:flex-wrap">
          <div>
            <h2 className="text-sm font-semibold text-text-primary">Alert channels</h2>
            <p className="text-xs text-text-tertiary mt-0.5">
              Get notified when spend crosses a share of a cost budget.
            </p>
          </div>
          <Button size="sm" onClick={() => setDialog({ channel: null })} disabled={gated}>
            Add channel
          </Button>
        </div>
        <div className="p-6">
          {channels.isError ? (
            <div className="text-center py-8">
              <p className="text-sm text-text-secondary mb-3">Failed to load alert channels.</p>
              <Button variant="secondary" size="sm" onClick={() => void channels.refetch()}>
                Retry
              </Button>
            </div>
          ) : (
            <Table
              columns={channelColumns}
              data={channels.data?.data ?? []}
              keyExtractor={(ch) => ch.id}
              loading={channels.isLoading}
              emptyMessage="No alert channels yet."
            />
          )}
        </div>
      </div>

      <div className="rounded-xl border border-border bg-bg-secondary">
        <div className="px-6 py-4 border-b border-border">
          <h2 className="text-sm font-semibold text-text-primary">Recent events</h2>
        </div>
        <div className="p-6">
          {events.isError ? (
            <div className="text-center py-8">
              <p className="text-sm text-text-secondary mb-3">Failed to load recent events.</p>
              <Button variant="secondary" size="sm" onClick={() => void events.refetch()}>
                Retry
              </Button>
            </div>
          ) : (
            <Table
              columns={eventColumns}
              data={events.data?.data ?? []}
              keyExtractor={(e) => e.id}
              loading={events.isLoading}
              emptyMessage="No alerts have fired yet."
              compact
            />
          )}
        </div>
      </div>

      {dialog && (
        <ChannelDialog
          key={dialog.channel?.id ?? 'new'}
          orgId={orgId}
          channel={dialog.channel}
          open
          onClose={() => setDialog(null)}
          onSecret={setSecret}
          licensed={!gated}
          onUnlicensed={() => setServerGated(true)}
        />
      )}

      <SigningSecretDialog secret={secret} onClose={() => setSecret(null)} />

      <ConfirmDialog
        open={deleting !== null}
        onClose={() => setDeleting(null)}
        onConfirm={handleDelete}
        title="Delete alert channel"
        description={`Delete "${deleting?.name ?? ''}"? Alerts will no longer be sent to it.`}
        confirmLabel="Delete"
        loading={remove.isPending}
      />
    </div>
  )
}
