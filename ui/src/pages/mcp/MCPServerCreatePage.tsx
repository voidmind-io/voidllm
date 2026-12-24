import { useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { LoadError } from '../../components/features/privacy/LoadError'
import { UnsavedChangesGuard } from '../../components/features/UnsavedChangesGuard'
import { Anchor, SaveBar, SectionedPage } from '../../components/layout/SectionedPage'
import { Button } from '../../components/ui/Button'
import { PageHeader } from '../../components/ui/PageHeader'
import { Select } from '../../components/ui/Select'
import { useSharedOAuthUserAllowed } from '../../hooks/useLicense'
import { useMe } from '../../hooks/useMe'
import { describeOAuthApiError, OAUTH_LONG_TIMEOUT_MS, useCreatePersonalMCPServer } from '../../hooks/useMCPOAuth'
import { mcpServerQueryKey, useCreateMCPServer } from '../../hooks/useMCPServers'
import type { MCPServerResponse } from '../../hooks/useMCPServers'
import { useTeams } from '../../hooks/useTeams'
import { useToast } from '../../hooks/useToast'
import { useUnsavedChanges } from '../../hooks/useUnsavedChanges'
import { isTeamAdminOf } from '../../lib/roles'
import { serverPath } from './paths'
import { AuthFields, GeneralFields } from './ServerFields'
import {
  buildCreate,
  checkSecrets,
  emptyServer,
  errorCounts,
  validateCreate,
  withAuthType,
  withoutSecrets,
  withScope,
  withValue,
  hasSecret,
  type ServerValues,
  type SetServerValue,
} from './serverForm'
import { Unavailable } from './Unavailable'
import { useMCPServerRights } from './useMCPServerAccess'

const URL_NOTE = 'The URL changed, so the secret you typed was removed. Enter it again.'

/** The note for a secret removed because of who the server is for. */
const audienceNote = (what: 'scope' | 'team') => `The ${what} changed, so the secret you typed was removed. Enter it again.`

const SECTIONS = [
  { id: 'general', label: 'General' },
  { id: 'authentication', label: 'Authentication' },
]

interface Rights {
  orgId: string
  isSystemAdmin: boolean
  isOrgAdmin: boolean
  isTeamAdmin: boolean
  personalEnabled: boolean
}

function CreateForm({ orgId, isSystemAdmin, isOrgAdmin, isTeamAdmin, personalEnabled }: Rights) {
  // Determine which scope options this user can choose
  const scopeOptions = [
    ...(isSystemAdmin ? [{ value: 'global', label: 'Global' }] : []),
    ...(isOrgAdmin ? [{ value: 'org', label: 'Organization' }] : []),
    ...(isTeamAdmin ? [{ value: 'team', label: 'Team' }] : []),
    ...(personalEnabled && orgId ? [{ value: 'user', label: 'Only me' }] : []),
  ]

  const [initial, setInitial] = useState(() => emptyServer(scopeOptions[0]?.value ?? 'user'))
  const [values, setValues] = useState<ServerValues>(initial)
  /** Why a typed secret is gone. */
  const [secretNote, setSecretNote] = useState<string | null>(null)
  /** Why the scope or team is not the one the user chose. */
  const [rightsNote, setRightsNote] = useState<string | null>(null)
  const [attempted, setAttempted] = useState(false)
  const [jump, setJump] = useState(0)
  const submittingRef = useRef(false)

  const { data: me } = useMe()
  const { data: teams } = useTeams(orgId)
  const teamOptions =
    teams?.data?.filter((t) => isTeamAdminOf(me, t.id)).map((t) => ({ value: t.id, label: t.name })) ?? []
  const sharedOAuthUserAllowed = useSharedOAuthUserAllowed()
  const createShared = useCreateMCPServer({ networkMode: 'always' })
  const createPersonal = useCreatePersonalMCPServer({ networkMode: 'always' })
  const queryClient = useQueryClient()
  const { toast } = useToast()
  const navigate = useNavigate()

  const isPending = createShared.isPending || createPersonal.isPending
  const dirty = (Object.keys(values) as (keyof ServerValues)[]).some((key) => values[key] !== initial[key])
  const guard = useUnsavedChanges(dirty, isPending)
  // Read when a save ends: whether the user has asked to go elsewhere meanwhile.
  const blockedRef = useRef(false)
  useEffect(() => {
    blockedRef.current = guard.blocked
  }, [guard.blocked])
  // A save can end after the form has been left. It must not move the user then.
  const mountedRef = useRef(true)
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const errors = attempted ? validateCreate(values) : {}

  const set: SetServerValue = (field, value) => {
    setValues((v) => withValue(v, field, value))
    if (field === 'authToken' || field === 'clientSecret') setSecretNote(null)
  }

  function changeScope(scope: string) {
    if (hasSecret(values)) setSecretNote(audienceNote('scope'))
    setValues(withoutSecrets(withScope(values, scope, sharedOAuthUserAllowed)))
    setRightsNote(null)
  }

  function changeTeam(teamId: string) {
    // The first choice of a team changes no audience.
    const moved = values.teamId !== '' && values.teamId !== teamId
    if (moved && hasSecret(values)) setSecretNote(audienceNote('team'))
    setValues({ ...(moved ? withoutSecrets(values) : values), teamId })
    setRightsNote(null)
  }

  // The caller's rights can change while the form is open: what is no longer
  // offered must not be submitted.
  const fallback = scopeOptions[0]
  if (fallback && !scopeOptions.some((o) => o.value === values.scope)) {
    changeScope(fallback.value)
    setInitial({ ...initial, scope: fallback.value })
    setRightsNote(`You can no longer add servers with the chosen scope. The scope is now "${fallback.label}".`)
  } else if (
    values.scope === 'team' &&
    values.teamId &&
    teams?.data &&
    !teamOptions.some((t) => t.value === values.teamId)
  ) {
    if (hasSecret(values)) setSecretNote(audienceNote('team'))
    setValues({ ...withoutSecrets(values), teamId: '' })
    setRightsNote('You can no longer add servers to the chosen team. Choose another one.')
  }

  function dropMovedSecret(): boolean {
    const checked = checkSecrets(values)
    setValues(checked.values)
    if (checked.dropped) setSecretNote(URL_NOTE)
    return checked.dropped
  }

  function finish(created: MCPServerResponse) {
    toast({ variant: 'success', message: 'MCP server added' })
    if (!mountedRef.current) return
    const leaving = blockedRef.current
    guard.saved()
    if (leaving) return
    if (!created.id) {
      navigate('/mcp-servers', { replace: true })
      return
    }
    queryClient.setQueryData(mcpServerQueryKey(created.id), created)
    navigate(serverPath(created.id), { replace: true })
  }

  const callbacks = {
    onSuccess: finish,
    onError: (err: Error) => {
      toast({ variant: 'error', message: describeOAuthApiError(err, 'Failed to add MCP server') })
    },
    onSettled: () => {
      submittingRef.current = false
    },
  }

  function handleSubmit() {
    if (submittingRef.current) return
    // Nothing is sent when the check removes a secret: the user has to see that first.
    if (dropMovedSecret()) return
    setAttempted(true)
    if (Object.keys(validateCreate(values)).length > 0) {
      setJump((n) => n + 1)
      return
    }

    const params = buildCreate(values)
    const timeoutMs = values.authType === 'oauth_user' ? OAUTH_LONG_TIMEOUT_MS : undefined

    if (values.scope === 'user') {
      submittingRef.current = true
      createPersonal.mutate({ params, timeoutMs }, callbacks)
      return
    }

    let endpoint: string
    if (values.scope === 'global') {
      endpoint = '/mcp-servers'
    } else if (values.scope === 'org') {
      if (!orgId) {
        toast({ variant: 'error', message: 'Organization context required' })
        return
      }
      endpoint = `/orgs/${orgId}/mcp-servers`
    } else {
      if (!orgId || !values.teamId) {
        toast({ variant: 'error', message: 'Organization and team required' })
        return
      }
      endpoint = `/orgs/${orgId}/teams/${values.teamId}/mcp-servers`
    }
    submittingRef.current = true
    createShared.mutate({ endpoint, params, timeoutMs }, callbacks)
  }

  return (
    <SectionedPage
      back={{ to: '/mcp-servers', label: 'MCP Servers' }}
      navLabel="Server sections"
      sections={SECTIONS}
      errors={errorCounts(errors)}
      jump={jump}
      header={<PageHeader title="Add MCP Server" />}
      footer={
        <>
          <SaveBar>
            {/* Keeps the focus where it is, so that handleSubmit sees a secret the blur would remove. */}
            <Button onClick={handleSubmit} onMouseDown={(e) => e.preventDefault()} loading={isPending}>
              Add Server
            </Button>
            <Button variant="secondary" onClick={() => navigate('/mcp-servers')} disabled={isPending}>
              Cancel
            </Button>
            {dirty && <span className="text-sm text-text-tertiary">Unsaved changes</span>}
          </SaveBar>
          <UnsavedChangesGuard guard={guard} />
        </>
      }
    >
      <Anchor id="general" title="General">
        <GeneralFields
          creating
          values={values}
          set={set}
          errors={errors}
          disabled={isPending}
          onDestinationBlur={dropMovedSecret}
          scopeFields={
            <>
              {rightsNote && (
                <p role="status" className="text-xs text-warning">
                  {rightsNote}
                </p>
              )}
              {scopeOptions.length > 1 && (
                <Select
                  label="Scope"
                  options={scopeOptions}
                  value={values.scope}
                  onChange={changeScope}
                  disabled={isPending}
                />
              )}
              {values.scope === 'team' && (
                <Select
                  label="Team"
                  options={teamOptions}
                  value={values.teamId}
                  onChange={changeTeam}
                  placeholder="Select a team..."
                  error={errors.team}
                  disabled={isPending}
                />
              )}
              {values.scope === 'team' && teamOptions.length === 0 && (
                <p className="text-xs text-text-tertiary -mt-2">
                  No teams found. Create a team first before adding a team-scoped server.
                </p>
              )}
            </>
          }
        />
      </Anchor>
      <Anchor id="authentication" title="Authentication">
        {secretNote && (
          <p role="status" className="text-xs text-warning">
            {secretNote}
          </p>
        )}
        <AuthFields
          onDestinationBlur={dropMovedSecret}
          values={values}
          set={set}
          errors={errors}
          disabled={isPending}
          onAuthTypeChange={(authType) => setValues((v) => withAuthType(v, authType, true))}
        />
      </Anchor>
    </SectionedPage>
  )
}

export default function MCPServerCreatePage() {
  const { me, meError, refetchMe, canCreate, ...rights } = useMCPServerRights()
  if (canCreate) return <CreateForm {...rights} />
  if (me) {
    return <Unavailable title="Add MCP Server" message="You do not have permission to add MCP servers." />
  }
  return (
    <>
      <PageHeader title="Add MCP Server" />
      {meError ? (
        <LoadError message="Failed to load your account." onRetry={() => void refetchMe()} />
      ) : (
        <div aria-label="Loading" className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
      )}
    </>
  )
}
