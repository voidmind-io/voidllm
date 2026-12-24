import { useEffect, useRef, useState } from 'react'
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
import { fetchMe, useMe } from '../../hooks/useMe'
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
  sameTeams,
  userTeamLost,
  validateCreate,
  type CreateValues,
} from './keyForm'
import { LimitFields } from './LimitFields'
import { ModelChecklist } from './ModelChecklist'
import { keyPath } from './paths'
import { ReadOnlyValue } from './ReadOnlyValue'
import { KEY_PENDING_MESSAGE, LEAVE_WITHOUT_KEY, RESTRICTION_PENDING_MESSAGE, useStayForKey } from './useShowOnceKey'

/** The picker's value for a user key without a team; no team id looks like it. */
const NO_TEAM = 'none'

function CreateForm({ me }: { me: MeResponse }) {
  const orgId = me.org_id ?? ''
  const orgAdmin = isOrgAdmin(me)
  const costOpen = useCostLimitsAvailable()
  // Only a team key needs every team, and only org admins create those.
  const { data: teams } = useTeams(orgAdmin ? orgId : '')
  const { data: serviceAccounts } = useServiceAccounts(orgId)
  // A user key belongs to the caller, so only their own teams fit, not every
  // team they can see.
  const ownTeams = me.teams ?? []
  // Kept when the caller leaves the team, so that it is neither sent nor
  // swapped for another one unnoticed.
  const [userTeam, setUserTeam] = useState<MeTeam | null>(null)
  // Chosen with "Continue without a team". No team is set unasked after that.
  const [noTeam, setNoTeam] = useState(false)

  const [values, setValues] = useState<CreateValues>(EMPTY_CREATE)
  const [attempted, setAttempted] = useState(false)
  const [jump, setJump] = useState(0)
  const [secret, setSecret] = useState<CreatedSecret | null>(null)
  const [done, setDone] = useState(false)
  // The account is being checked, or the key that follows is being created.
  const [checking, setChecking] = useState(false)
  // The account is read again after a refusal.
  const [refreshing, setRefreshing] = useState(false)
  const [teamsChanged, setTeamsChanged] = useState(false)
  const submittingRef = useRef(false)
  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  const forUser = values.keyType === 'user_key'
  const currentTeam = ownTeams.find((t) => t.team_id === userTeam?.team_id)
  // A team is recorded only while its field is shown.
  if (forUser && !noTeam && !userTeam && ownTeams.length === 1) setUserTeam(ownTeams[0])
  // Messages use the name the team has now.
  if (userTeam && currentTeam && currentTeam.name !== userTeam.name) setUserTeam(currentTeam)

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

  const saving = createKey.isPending || checking
  const dirty = !done && JSON.stringify(values) !== JSON.stringify(EMPTY_CREATE)
  const guard = useUnsavedChanges(secret !== null || dirty, saving)
  useStayForKey(secret, guard)

  const context = { orgAdmin, costOpen, userId: me.id, ownTeams, userTeam, noTeam }
  const limits = parseLimits(values, costOpen)
  const limitErrors = orgAdmin ? limitErrorCount(limits) : 0
  const teamLost = forUser && userTeamLost(context)
  const errors = attempted ? validateCreate(values, context) : {}
  // A lost membership is said at once, not only after the next attempt.
  const teamError = teamLost ? validateCreate(values, context).team : errors.team
  const disabled = saving || refreshing || done || secret !== null

  function set<K extends keyof CreateValues>(field: K, value: CreateValues[K]) {
    setValues((v) => ({ ...v, [field]: value }))
  }

  function release() {
    submittingRef.current = false
    setChecking(false)
    setRefreshing(false)
  }

  /**
   * Whether the account still is what the form shows. A team joined or left
   * since then changes which team the key gets, so the caller confirms first.
   */
  async function accountUnchanged(): Promise<boolean> {
    let fresh: MeResponse
    try {
      fresh = await fetchMe(queryClient)
    } catch (err) {
      if (mounted.current) {
        const reason = err instanceof Error ? err.message : 'Unknown error'
        toast({ variant: 'error', message: `The key was not created: your account could not be checked. ${reason}` })
      }
      return false
    }
    // Nothing is created for a page that was left meanwhile.
    if (!mounted.current) return false
    if (fresh.org_id !== me.org_id || isOrgAdmin(fresh) !== orgAdmin) {
      toast({
        variant: 'error',
        message: 'The key was not created: your role or organization has changed. Check the form and try again.',
      })
      return false
    }
    if (sameTeams(ownTeams, fresh.teams ?? [])) return true
    setTeamsChanged(true)
    setJump((n) => n + 1)
    return false
  }

  async function handleSubmit() {
    if (submittingRef.current || disabled) return
    setAttempted(true)
    setTeamsChanged(false)
    if (notAllowed.length > 0) return
    if (Object.keys(validateCreate(values, context)).length > 0 || limitErrors > 0) {
      setJump((n) => n + 1)
      return
    }
    submittingRef.current = true
    if (forUser) {
      setChecking(true)
      if (!(await accountUnchanged())) {
        release()
        return
      }
    }
    createKey.mutate(
      {
        params: buildCreate(values, context),
        models: orgAdmin && values.restrictModels ? values.models : undefined,
      },
      {
        onSuccess: (created) => {
          release()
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
          // The refusal may mean the caller's role or teams have changed. The
          // form stays locked until that is known.
          setChecking(false)
          setRefreshing(true)
          void queryClient.invalidateQueries({ queryKey: ['me'] }).finally(release)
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
  // Having declined a team, the caller keeps that choice in the picker.
  const showUserPicker =
    forUser && (ownTeams.length > 1 || (ownTeams.length === 1 && (teamLost || noTeam)))
  const fixedTeam = forUser && !teamLost && !noTeam && ownTeams.length === 1 ? ownTeams[0] : undefined
  const teamHint = (
    <p className="text-xs text-text-tertiary">
      The model rules and limits of this team apply to the key. The key stops working when you leave the team or the
      team is deleted.
    </p>
  )
  const hasTeam =
    (forUser && !teamLost && userTeam !== null) || (values.keyType === 'team_key' && values.teamId !== '')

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
            <Button
              onClick={() => void handleSubmit()}
              loading={saving || refreshing}
              disabled={limitErrors > 0 || notAllowed.length > 0 || disabled}
            >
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
              options={[
                ...(noTeam ? [{ value: NO_TEAM, label: 'No team' }] : []),
                ...ownTeams.map((t) => ({ value: t.team_id, label: t.name })),
              ]}
              value={userTeam?.team_id ?? (noTeam ? NO_TEAM : '')}
              onChange={(teamId) => {
                setUserTeam(ownTeams.find((t) => t.team_id === teamId) ?? null)
                set('teamId', teamId === NO_TEAM ? '' : teamId)
              }}
              placeholder="Select a team..."
              searchable
              error={teamError}
              disabled={disabled}
            />
            {(!noTeam || userTeam) && teamHint}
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
            <p className="text-xs text-text-tertiary">
              Without a team, its model rules and limits do not apply to the key.
            </p>
            <Button
              variant="secondary"
              size="sm"
              onClick={() => {
                setUserTeam(null)
                setNoTeam(true)
                set('teamId', '')
              }}
              disabled={disabled}
            >
              Continue without a team
            </Button>
          </div>
        )}
        {forUser && teamsChanged && !teamLost && (
          <p role="alert" tabIndex={-1} data-invalid className="text-xs text-warning">
            Your teams have changed. Check the team and click Create Key again.
          </p>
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
          {values.restrictModels && hasTeam && (
            <p className="text-xs text-text-tertiary">The team&apos;s model rules can block models selected here.</p>
          )}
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
  // Teams may have changed or been renamed since the account was last read.
  const { data: me, isError, isFetchedAfterMount, refetch } = useMe({ refetchOnMount: 'always' })
  if (me?.org_id && isFetchedAfterMount) return <CreateForm me={me} />
  return (
    <>
      <PageHeader title="Create API Key" />
      {isError ? (
        <LoadError message="Failed to load your account." onRetry={() => void refetch()} />
      ) : me && !me.org_id ? (
        <p className="text-sm text-text-secondary">Your account does not belong to an organization.</p>
      ) : (
        <div aria-label="Loading" className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
      )}
    </>
  )
}
