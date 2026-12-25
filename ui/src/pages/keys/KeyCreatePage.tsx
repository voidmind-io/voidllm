import { useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { ApiError } from '../../api/client'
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
import { fetchMe, meReadCount, useMe, useMeReadCount } from '../../hooks/useMe'
import type { MeResponse, MeTeam } from '../../hooks/useMe'
import { useAllServiceAccounts } from '../../hooks/useServiceAccounts'
import { useAllTeams } from '../../hooks/useTeams'
import { useToast } from '../../hooks/useToast'
import { useUnsavedChanges } from '../../hooks/useUnsavedChanges'
import { isOrgAdmin } from '../../lib/roles'
import { loadFailure } from '../../lib/utils'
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

const CHECKING = 'Checking your account'

interface CreateFormProps {
  /** The account as last read in the organization the form was started in. */
  me: MeResponse
  /** The account has since moved to another organization, or to none. */
  accountChanged: boolean
}

function CreateForm({ me, accountChanged }: CreateFormProps) {
  const orgId = me.org_id ?? ''
  const orgAdmin = isOrgAdmin(me)
  const costOpen = useCostLimitsAvailable()
  // Only a team key needs every team, and only org admins create those.
  const teamList = useAllTeams(orgAdmin ? orgId : '')
  const teams = teamList.data
  const serviceAccountList = useAllServiceAccounts(orgId)
  const serviceAccounts = serviceAccountList.data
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
  // The read of the account that follows a refusal.
  const [reading, setReading] = useState(false)
  const [readError, setReadError] = useState('')
  // Set by a refusal: Create waits for a read of the account newer than this.
  const [refusedAt, setRefusedAt] = useState<number | null>(null)
  // Raised to move the focus on after a request has locked the form.
  const [refocus, setRefocus] = useState(0)
  const [teamsChanged, setTeamsChanged] = useState(false)
  const submittingRef = useRef(false)
  const messageRef = useRef<HTMLDivElement>(null)
  const createRef = useRef<HTMLButtonElement>(null)
  const declinedRef = useRef<HTMLParagraphElement>(null)
  const meReads = useMeReadCount()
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
  const checkingAccount = checking && !createKey.isPending
  const awaitingRead = refusedAt !== null && meReads <= refusedAt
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
  const disabled = saving || reading || done || secret !== null

  useEffect(() => {
    if (refocus === 0) return
    const create = createRef.current
    ;(messageRef.current ?? (create?.disabled ? null : create))?.focus()
  }, [refocus])
  useEffect(() => {
    if (accountChanged) messageRef.current?.focus()
  }, [accountChanged])
  useEffect(() => {
    if (noTeam) declinedRef.current?.focus()
  }, [noTeam])

  function set<K extends keyof CreateValues>(field: K, value: CreateValues[K]) {
    setValues((v) => ({ ...v, [field]: value }))
  }

  function release() {
    submittingRef.current = false
    setChecking(false)
    setRefocus((n) => n + 1)
  }

  async function readAccount() {
    setReading(true)
    setReadError('')
    try {
      await fetchMe(queryClient)
    } catch (err) {
      setReadError(err instanceof Error ? err.message : 'Unknown error')
    }
    setReading(false)
    setRefocus((n) => n + 1)
  }

  /**
   * Whether a refusal may come from an account that is not what the form shows.
   * A user key depends on the caller's teams, the others only on their rights.
   */
  function concernsAccount(err: unknown): boolean {
    if (!(err instanceof ApiError)) return false
    return err.status === 403 || (forUser && err.status >= 400 && err.status < 500)
  }

  /**
   * Whether the account still is what the form shows. A team joined or left
   * since then changes which team the key gets, so the caller confirms first.
   * A team joined between this check and the creation goes unnoticed.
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
    // The page says so itself.
    if (fresh.org_id !== orgId) return false
    if (isOrgAdmin(fresh) !== orgAdmin) {
      toast({
        variant: 'error',
        message: 'The key was not created: your role has changed. Check the form and try again.',
      })
      return false
    }
    if (sameTeams(ownTeams, fresh.teams ?? [])) return true
    setTeamsChanged(true)
    setJump((n) => n + 1)
    return false
  }

  async function handleSubmit() {
    if (submittingRef.current || disabled || awaitingRead || accountChanged) return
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
      // The page may have been left since the answer arrived.
      if (!mounted.current) return
    }
    createKey.mutate(
      {
        params: buildCreate(values, context),
        models: orgAdmin && values.restrictModels ? values.models : undefined,
      },
      {
        onSuccess: (created) => {
          submittingRef.current = false
          setChecking(false)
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
          // The refusal may mean the caller's role or teams have changed.
          if (concernsAccount(err)) {
            submittingRef.current = false
            setChecking(false)
            setRefusedAt(meReadCount(queryClient))
            void readAccount()
          } else {
            release()
            void queryClient.invalidateQueries({ queryKey: ['me'] })
          }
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
    // The page of the key belongs to the organization the caller has left.
    navigate(accountChanged ? '/keys' : keyPath(id), { replace: true })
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
  const teamsChangedMessage = !(noTeam && !userTeam)
    ? 'Your teams have changed. Check the team and click Create Key again.'
    : `Your teams have changed. The key will be created without a team${
        ownTeams.length > 0 ? ' unless you choose one' : ''
      }. Click Create Key again.`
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
          {accountChanged && (
            <div ref={messageRef} tabIndex={-1} role="alert" className="mb-4">
              <Banner
                variant="warning"
                title="Your account has changed and is no longer in the organization this key was started in. It cannot be created. Copy what you need and open this page again."
              />
            </div>
          )}
          {!accountChanged && awaitingRead && !reading && (
            <div ref={messageRef} tabIndex={-1} role="alert" className="mb-4 space-y-2">
              <Banner
                variant="warning"
                title={`Your account could not be read${readError ? `: ${readError}` : ''}. Create Key stays blocked until it can.`}
              />
              <Button variant="secondary" size="sm" onClick={() => void readAccount()}>
                Try again
              </Button>
            </div>
          )}
          {notAllowed.length > 0 && !accountChanged && (
            <div className="mb-4 space-y-2">
              <Banner
                variant="warning"
                title={`Your role no longer allows: ${notAllowed.join(', ')}. Remove these settings to create a key.`}
              />
              <Button
                variant="secondary"
                size="sm"
                disabled={disabled}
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
              ref={createRef}
              onClick={() => void handleSubmit()}
              loading={saving || reading}
              loadingLabel={checkingAccount || reading ? CHECKING : undefined}
              disabled={limitErrors > 0 || notAllowed.length > 0 || awaitingRead || accountChanged || disabled}
            >
              Create Key
            </Button>
            <Button variant="secondary" onClick={() => navigate('/keys')} disabled={saving}>
              Cancel
            </Button>
            <span role="status" className="text-sm text-text-tertiary">
              {checkingAccount || reading ? `${CHECKING}...` : ''}
            </span>
          </SaveBar>
          <KeyCreatedDialog secret={secret} onClose={handleClose} />
          <UnsavedChangesGuard
            guard={guard}
            question={secret ? LEAVE_WITHOUT_KEY : undefined}
            savingTitle={checkingAccount ? CHECKING : undefined}
            savingMessage={
              checkingAccount
                ? 'Your account is being checked before the key is created. Stay on this page.'
                : secret
                  ? RESTRICTION_PENDING_MESSAGE
                  : KEY_PENDING_MESSAGE
            }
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
            disabled={disabled}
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
            error={loadFailure(teamList, 'Teams') ?? errors.team}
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
        {forUser && (
          <p
            ref={declinedRef}
            role="status"
            tabIndex={-1}
            className={noTeam && !userTeam ? 'text-xs text-text-tertiary' : 'sr-only'}
          >
            {noTeam && !userTeam ? 'The key will be created without a team.' : ''}
          </p>
        )}
        {forUser && teamsChanged && !teamLost && (
          <p role="alert" tabIndex={-1} data-invalid className="text-xs text-warning">
            {teamsChangedMessage}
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
            error={loadFailure(serviceAccountList, 'Service accounts') ?? errors.serviceAccount}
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
  // Teams may have changed or been renamed since the account was last read. The
  // form shows what is cached meanwhile, and checks again before it sends.
  const { data: me, isError, refetch } = useMe({ refetchOnMount: 'always' })
  // The form stays in the organization it was started in, with its draft and a
  // key that is being shown, even when the account moves.
  const [formMe, setFormMe] = useState<MeResponse>()
  if (me?.org_id && me !== formMe && (!formMe || me.org_id === formMe.org_id)) setFormMe(me)
  if (formMe) return <CreateForm me={formMe} accountChanged={me !== undefined && me.org_id !== formMe.org_id} />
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
