import { useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { LoadError } from '../../components/features/privacy/LoadError'
import { UnsavedChangesGuard } from '../../components/features/UnsavedChangesGuard'
import { Anchor, SaveBar, SectionedPage } from '../../components/layout/SectionedPage'
import { Button } from '../../components/ui/Button'
import { Input } from '../../components/ui/Input'
import { PageHeader } from '../../components/ui/PageHeader'
import { Select } from '../../components/ui/Select'
import TabSwitcher from '../../components/ui/TabSwitcher'
import { Toggle } from '../../components/ui/Toggle'
import { useCreateAPIKey } from '../../hooks/useAPIKeys'
import type { CreatedSecret } from '../../hooks/useAPIKeys'
import { useAvailableModels } from '../../hooks/useAvailableModels'
import { useCostLimitsAvailable } from '../../hooks/useCostLimitsAvailable'
import { useMe } from '../../hooks/useMe'
import type { MeResponse } from '../../hooks/useMe'
import { useServiceAccounts } from '../../hooks/useServiceAccounts'
import { useTeams } from '../../hooks/useTeams'
import { useToast } from '../../hooks/useToast'
import { useUnsavedChanges } from '../../hooks/useUnsavedChanges'
import { isOrgAdmin } from '../../lib/roles'
import { KeyCreatedDialog } from './KeyCreatedDialog'
import {
  buildCreate,
  CREATE_EXPIRY_OPTIONS,
  EMPTY_CREATE,
  KEY_TYPE_OPTIONS,
  limitErrorCount,
  parseLimits,
  validateCreate,
  type CreateValues,
} from './keyForm'
import { LimitFields } from './LimitFields'
import { ModelChecklist } from './ModelChecklist'
import { keyPath } from './paths'
import { KEY_PENDING_MESSAGE, LEAVE_WITHOUT_KEY, useStayForKey } from './useShowOnceKey'

function CreateForm({ me }: { me: MeResponse }) {
  const orgId = me.org_id ?? ''
  const orgAdmin = isOrgAdmin(me)
  const costOpen = useCostLimitsAvailable()
  const { data: teams } = useTeams(orgId)
  const { data: serviceAccounts } = useServiceAccounts(orgId)
  const userTeams = teams?.data ?? []

  const [values, setValues] = useState<CreateValues>(EMPTY_CREATE)
  const [attempted, setAttempted] = useState(false)
  const [jump, setJump] = useState(0)
  const [secret, setSecret] = useState<CreatedSecret | null>(null)
  const [done, setDone] = useState(false)
  const submittingRef = useRef(false)

  const available = useAvailableModels(orgAdmin && values.restrictModels)
  const createKey = useCreateAPIKey(orgId, setSecret)
  const { toast } = useToast()
  const navigate = useNavigate()

  const saving = createKey.isPending
  const dirty = !done && JSON.stringify(values) !== JSON.stringify(EMPTY_CREATE)
  const guard = useUnsavedChanges(secret !== null || dirty, saving)
  useStayForKey(secret, guard)

  const context = { orgAdmin, costOpen, userId: me.id, teamCount: userTeams.length }
  const limits = parseLimits(values, costOpen)
  const limitErrors = orgAdmin ? limitErrorCount(limits) : 0
  const errors = attempted ? validateCreate(values, context) : {}
  const disabled = saving || done || secret !== null

  function set<K extends keyof CreateValues>(field: K, value: CreateValues[K]) {
    setValues((v) => ({ ...v, [field]: value }))
  }

  function handleSubmit() {
    if (submittingRef.current || disabled) return
    setAttempted(true)
    if (Object.keys(validateCreate(values, context)).length > 0 || limitErrors > 0) {
      setJump((n) => n + 1)
      return
    }
    submittingRef.current = true
    createKey.mutate(
      {
        params: buildCreate(values, context),
        models: orgAdmin && values.restrictModels ? values.models : undefined,
      },
      {
        onSuccess: (created) => {
          if (created.restrictError !== undefined) {
            toast({ variant: 'error', message: 'Key created but model access could not be set' })
          }
        },
        onError: (err) => {
          toast({ variant: 'error', message: err instanceof Error ? err.message : 'Failed to create API key' })
        },
        onSettled: () => {
          submittingRef.current = false
        },
      },
    )
  }

  function handleClose() {
    if (!secret) return
    const { id } = secret
    setSecret(null)
    setDone(true)
    guard.saved()
    navigate(keyPath(id), { replace: true })
  }

  const errorCounts = {
    general: [errors.name, errors.team, errors.serviceAccount].filter(Boolean).length || undefined,
    limits: (attempted && limitErrors) || undefined,
    'model-access': errors.models ? 1 : undefined,
  }
  const sections = [
    { id: 'general', label: 'General' },
    ...(orgAdmin
      ? [
          { id: 'limits', label: 'Limits' },
          { id: 'model-access', label: 'Model access' },
        ]
      : []),
  ]
  const showTeamPicker = values.keyType === 'team_key' || (values.keyType === 'user_key' && userTeams.length > 1)

  return (
    <SectionedPage
      back={{ to: '/keys', label: 'API Keys' }}
      navLabel="Key sections"
      sections={sections}
      errors={errorCounts}
      jump={jump}
      header={<PageHeader title="Create API Key" />}
      footer={
        <>
          <SaveBar>
            <Button onClick={handleSubmit} loading={saving} disabled={limitErrors > 0 || done}>
              Create Key
            </Button>
            <Button variant="secondary" onClick={() => navigate('/keys')} disabled={saving}>
              Cancel
            </Button>
          </SaveBar>
          <KeyCreatedDialog secret={secret} onClose={handleClose} />
          <UnsavedChangesGuard
            guard={guard}
            question={secret ? LEAVE_WITHOUT_KEY : undefined}
            savingMessage={KEY_PENDING_MESSAGE}
          />
        </>
      }
    >
      <Anchor id="general" title="General">
        <Input
          label="Name"
          value={values.name}
          onChange={(e) => set('name', e.target.value)}
          placeholder="e.g. Production backend"
          error={errors.name}
          disabled={disabled}
        />
        <div>
          <p className="block text-xs font-medium tracking-wider uppercase text-text-tertiary mb-2">Key Type</p>
          <TabSwitcher
            tabs={KEY_TYPE_OPTIONS.map((o) => ({ key: o.value, label: o.label }))}
            activeKey={values.keyType}
            onChange={(keyType) => {
              if (!disabled) setValues((v) => ({ ...v, keyType, teamId: '', serviceAccountId: '' }))
            }}
            className="mb-0"
          />
        </div>
        {showTeamPicker && (
          <Select
            label="Team"
            options={userTeams.map((t) => ({ value: t.id, label: t.name }))}
            value={values.teamId}
            onChange={(teamId) => set('teamId', teamId)}
            placeholder="Select a team..."
            searchable
            error={errors.team}
            disabled={disabled}
          />
        )}
        {values.keyType === 'sa_key' && (
          <Select
            label="Service Account"
            options={serviceAccounts?.data?.map((sa) => ({ value: sa.id, label: sa.name })) ?? []}
            value={values.serviceAccountId}
            onChange={(id) => set('serviceAccountId', id)}
            placeholder="Select a service account..."
            searchable
            error={errors.serviceAccount}
            disabled={disabled}
          />
        )}
        <Select
          label="Expires In"
          options={CREATE_EXPIRY_OPTIONS}
          value={values.expiresIn}
          onChange={(expiresIn) => set('expiresIn', expiresIn)}
          disabled={disabled}
        />
      </Anchor>
      {orgAdmin && (
        <Anchor id="limits" title="Rate & Token Limits">
          <LimitFields values={values} results={limits} onChange={set} disabled={disabled} />
        </Anchor>
      )}
      {orgAdmin && (
        <Anchor id="model-access" title="Model Access">
          <Toggle
            checked={values.restrictModels}
            onChange={(restrict) => set('restrictModels', restrict)}
            label="Restrict models"
            size="sm"
            disabled={disabled}
          />
          <p className="text-xs text-text-tertiary">
            {values.restrictModels
              ? 'Only selected models will be accessible with this key.'
              : 'Key inherits model access from team and organization scope.'}
          </p>
          {values.restrictModels && (
            <ModelChecklist
              available={available}
              selected={values.models}
              onChange={(models) => set('models', models)}
              disabled={disabled}
            />
          )}
          {errors.models && (
            <p role="alert" tabIndex={-1} data-invalid className="text-xs text-error">
              {errors.models}
            </p>
          )}
        </Anchor>
      )}
    </SectionedPage>
  )
}

export default function KeyCreatePage() {
  const { data: me, isError, refetch } = useMe()
  if (me?.org_id) return <CreateForm me={me} />
  return (
    <>
      <PageHeader title="Create API Key" />
      {isError ? (
        <LoadError message="Failed to load your account." onRetry={() => void refetch()} />
      ) : me ? (
        <p className="text-sm text-text-secondary">Your account does not belong to an organization.</p>
      ) : (
        <div aria-label="Loading" className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
      )}
    </>
  )
}
