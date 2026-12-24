import { useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { LoadError } from '../../components/features/privacy/LoadError'
import { UnsavedChangesGuard } from '../../components/features/UnsavedChangesGuard'
import { Anchor, SaveBar, SectionedPage } from '../../components/layout/SectionedPage'
import { Banner } from '../../components/ui/Banner'
import { Button } from '../../components/ui/Button'
import { Input } from '../../components/ui/Input'
import { PageHeader } from '../../components/ui/PageHeader'
import { Select } from '../../components/ui/Select'
import TabSwitcher from '../../components/ui/TabSwitcher'
import { Toggle } from '../../components/ui/Toggle'
import { outcomeUnknown, useCreateAPIKey } from '../../hooks/useAPIKeys'
import type { CreatedSecret } from '../../hooks/useAPIKeys'
import { useAvailableModels } from '../../hooks/useAvailableModels'
import { useCostLimitsAvailable } from '../../hooks/useCostLimitsAvailable'
import { useMe } from '../../hooks/useMe'
import type { MeResponse, MeTeam } from '../../hooks/useMe'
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
  EMPTY_LIMITS,
  KEY_TYPE_OPTIONS,
  limitErrorCount,
  parseLimits,
  userTeamLost,
  validateCreate,
  type CreateValues,
} from './keyForm'
import { LimitFields } from './LimitFields'
import { ModelChecklist } from './ModelChecklist'
import { keyPath } from './paths'
import { ReadOnlyValue } from './ReadOnlyValue'
import { KEY_PENDING_MESSAGE, LEAVE_WITHOUT_KEY, RESTRICTION_PENDING_MESSAGE, useStayForKey } from './useShowOnceKey'

function CreateForm({ me }: { me: MeResponse }) {
  const orgId = me.org_id ?? ''
  const orgAdmin = isOrgAdmin(me)
  const costOpen = useCostLimitsAvailable()
  const { data: teams } = useTeams(orgId)
  const { data: serviceAccounts } = useServiceAccounts(orgId)
  // A user key belongs to the caller, so only their own teams fit, not every
  // team they can see.
  const ownTeams = me.teams ?? []
  // Kept when the caller leaves the team, so that it is neither sent nor
  // swapped for another one unnoticed.
  const [userTeam, setUserTeam] = useState<MeTeam | null>(null)
  if (!userTeam && ownTeams.length === 1) setUserTeam(ownTeams[0])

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
  const queryClient = useQueryClient()

  // Filled in before the caller's role dropped. Creating without it would give a
  // key with less restriction than asked for, so it has to be removed first.
  const notAllowed = orgAdmin
    ? []
    : [
        values.keyType !== 'user_key' && 'Key type',
        (Object.keys(EMPTY_LIMITS) as (keyof typeof EMPTY_LIMITS)[]).some((f) => values[f] !== '') && 'Limits',
        values.restrictModels && 'Model restriction',
      ].filter((v): v is string => typeof v === 'string')

  const saving = createKey.isPending
  const dirty = !done && JSON.stringify(values) !== JSON.stringify(EMPTY_CREATE)
  const guard = useUnsavedChanges(secret !== null || dirty, saving)
  useStayForKey(secret, guard)

  const context = { orgAdmin, costOpen, userId: me.id, ownTeams, userTeam }
  const limits = parseLimits(values, costOpen)
  const limitErrors = orgAdmin ? limitErrorCount(limits) : 0
  const forUser = values.keyType === 'user_key'
  const teamLost = forUser && userTeamLost(context)
  const errors = attempted ? validateCreate(values, context) : {}
  // A lost membership is said at once, not only after the next attempt.
  const teamError = teamLost ? validateCreate(values, context).team : errors.team
  const disabled = saving || done || secret !== null

  function set<K extends keyof CreateValues>(field: K, value: CreateValues[K]) {
    setValues((v) => ({ ...v, [field]: value }))
  }

  function handleSubmit() {
    if (submittingRef.current || disabled) return
    setAttempted(true)
    if (notAllowed.length > 0) return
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
          if (created.restriction?.state === 'failed') {
            toast({
              variant: 'error',
              message: created.restriction.unknown
                ? 'Key created but model access may not be set. Check the key page.'
                : 'Key created but model access could not be set',
            })
          }
        },
        onError: (err) => {
          const message = err instanceof Error ? err.message : 'Failed to create API key'
          toast({
            variant: 'error',
            message: outcomeUnknown(err)
              ? `${message}. The key may have been created all the same. Check the key list before you try again.`
              : message,
          })
          // The refusal may mean the caller's role has changed.
          void queryClient.invalidateQueries({ queryKey: ['me'] })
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
    general: [errors.name, teamError, errors.serviceAccount].filter(Boolean).length || undefined,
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
  const showUserPicker = forUser && (ownTeams.length > 1 || (teamLost && ownTeams.length === 1))
  const fixedTeam = forUser && !teamLost && ownTeams.length === 1 ? ownTeams[0] : undefined
  const teamHint = <p className="text-xs text-text-tertiary">The model rules and limits of this team apply to the key.</p>

  return (
    <SectionedPage
      back={{ to: '/keys', label: 'API Keys' }}
      navLabel="Key sections"
      sections={sections}
      errors={errorCounts}
      jump={jump}
      header={
        <>
          <PageHeader title="Create API Key" />
          {notAllowed.length > 0 && (
            <div className="mb-4 space-y-2">
              <Banner
                variant="warning"
                title={`Your role no longer allows: ${notAllowed.join(', ')}. Remove these settings to create a key.`}
              />
              <Button
                variant="secondary"
                size="sm"
                onClick={() =>
                  setValues((v) => ({
                    ...v,
                    ...EMPTY_LIMITS,
                    keyType: 'user_key',
                    teamId: '',
                    serviceAccountId: '',
                    restrictModels: false,
                    models: [],
                  }))
                }
              >
                Remove these settings
              </Button>
            </div>
          )}
        </>
      }
      footer={
        <>
          <SaveBar>
            <Button onClick={handleSubmit} loading={saving} disabled={limitErrors > 0 || notAllowed.length > 0 || disabled}>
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
            savingMessage={secret ? RESTRICTION_PENDING_MESSAGE : KEY_PENDING_MESSAGE}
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
            tabs={KEY_TYPE_OPTIONS.filter((o) => orgAdmin || o.value === 'user_key').map((o) => ({ key: o.value, label: o.label }))}
            activeKey={values.keyType}
            onChange={(keyType) => {
              if (!disabled) setValues((v) => ({ ...v, keyType, teamId: '', serviceAccountId: '' }))
            }}
            className="mb-0"
          />
        </div>
        {values.keyType === 'team_key' && (
          <Select
            label="Team"
            options={teams?.data?.map((t) => ({ value: t.id, label: t.name })) ?? []}
            value={values.teamId}
            onChange={(teamId) => set('teamId', teamId)}
            placeholder="Select a team..."
            searchable
            error={errors.team}
            disabled={disabled}
          />
        )}
        {showUserPicker && (
          <div className="space-y-1.5">
            <Select
              label="Team"
              options={ownTeams.map((t) => ({ value: t.team_id, label: t.name }))}
              value={userTeam?.team_id ?? ''}
              onChange={(teamId) => {
                setUserTeam(ownTeams.find((t) => t.team_id === teamId) ?? null)
                set('teamId', teamId)
              }}
              placeholder="Select a team..."
              searchable
              error={teamError}
              disabled={disabled}
            />
            {teamHint}
          </div>
        )}
        {fixedTeam && (
          <div className="space-y-1.5">
            <ReadOnlyValue label="Team" value={fixedTeam.name} />
            {teamHint}
          </div>
        )}
        {teamLost && ownTeams.length === 0 && (
          <div className="space-y-2">
            <p role="alert" tabIndex={-1} data-invalid className="text-xs text-error">
              {teamError}
            </p>
            <Button variant="secondary" size="sm" onClick={() => setUserTeam(null)} disabled={disabled}>
              Continue without a team
            </Button>
          </div>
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
          <LimitFields values={values} results={limits} onChange={set} disabled={disabled} costOpen={costOpen} />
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
              : 'The key follows the model access of the organization and, if it has one, of its team.'}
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
