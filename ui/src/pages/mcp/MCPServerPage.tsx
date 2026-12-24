import { useRef, useState, type ReactNode } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { useIsMutating, useQueryClient } from '@tanstack/react-query'
import { ApiError } from '../../api/client'
import { LoadError } from '../../components/features/privacy/LoadError'
import { UnsavedChangesGuard } from '../../components/features/UnsavedChangesGuard'
import { Anchor, SaveBar, SectionedPage } from '../../components/layout/SectionedPage'
import { Badge } from '../../components/ui/Badge'
import { Banner } from '../../components/ui/Banner'
import { Button } from '../../components/ui/Button'
import { ConfirmDialog } from '../../components/ui/Dialog'
import { PageHeader } from '../../components/ui/PageHeader'
import { Toggle } from '../../components/ui/Toggle'
import {
  describeOAuthApiError,
  MCP_CONNECTION_MUTATION_KEY,
  OAUTH_LONG_TIMEOUT_MS,
  useDiscoverMCPServerOAuth,
} from '../../hooks/useMCPOAuth'
import { useMCPServerHealth } from '../../hooks/useMCPServerHealth'
import {
  CODE_MODE_OFF_MESSAGE,
  mcpServerQueryKey,
  useCodeModeState,
  useDeleteMCPServer,
  useMCPServer,
  useUpdateMCPServer,
} from '../../hooks/useMCPServers'
import type { MCPServerResponse } from '../../hooks/useMCPServers'
import { useToast } from '../../hooks/useToast'
import { useUnsavedChanges } from '../../hooks/useUnsavedChanges'
import { ClientConfig } from './ClientConfig'
import { HealthIndicator } from './HealthIndicator'
import { authBadgeVariant, authLabel, scopeBadgeVariant, scopeLabel, sourceBadgeVariant, sourceLabel } from './labels'
import { AuthFields, GeneralFields } from './ServerFields'
import {
  buildPatch,
  changeCount,
  checkSecrets,
  errorCounts,
  mergeValues,
  validateEdit,
  valuesFromServer,
  withAuthType,
  withValue,
  type SecretNote,
  type ServerErrors,
  type ServerValues,
  type SetServerValue,
} from './serverForm'
import { ServerTools } from './ServerTools'
import { OAuthUserDetails, OAuthUserRowStatus } from './SignIn'
import { Unavailable } from './Unavailable'
import { useFocusSecret } from './useFocusSecret'
import { isStoredThroughApi, useMCPServerRights, useVisibleMCPServers } from './useMCPServerAccess'
import { useServerActions } from './useServerActions'

/** Why the server no longer lets this page save, or null. */
type Lost = 'deleted' | 'forbidden' | null

/** The read after a save. */
interface Reload {
  /** The server as read; absent when the read failed. */
  fresh?: MCPServerResponse
  /** What a failed read says about the server; other errors say nothing. */
  lost: Lost
  /** The server comes from the list, because reading it by id is refused. */
  fromList?: boolean
}

const CHANGED_NOTE = 'The server changed while you were editing, so the secret you typed was removed. Enter it again.'
const URL_NOTE = 'The URL changed, so the secret you typed was removed. Enter it again.'

interface Draft {
  /** The query result last taken over. */
  seen: MCPServerResponse
  /** The server the form's changes are computed against. */
  base: MCPServerResponse
  values: ServerValues
  secretNote?: SecretNote
}

function Detail({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <dt className="text-[10px] font-medium tracking-widest uppercase text-text-tertiary">{label}</dt>
      <dd className="text-sm text-text-primary break-all">{children}</dd>
    </div>
  )
}

function ServerEditor({
  server,
  lost: serverLost,
  reload,
}: {
  server: MCPServerResponse
  lost: Lost
  /** Reads the server again. */
  reload: () => Promise<Reload>
}) {
  const [draft, setDraft] = useState<Draft>(() => ({ seen: server, base: server, values: valuesFromServer(server) }))
  // A refetch updates every field the user has not touched and leaves the others.
  if (server !== draft.seen) {
    const merged = mergeValues(draft.values, draft.base, server)
    setDraft({
      seen: server,
      base: server,
      values: merged.values,
      secretNote: merged.secretDropped ? { text: CHANGED_NOTE, stop: true } : draft.secretNote,
    })
  }
  const { base, values } = draft

  const { manages, isSystemAdmin } = useMCPServerRights()
  const canManage = manages(server)
  const canModify = isStoredThroughApi(server) && canManage
  // The form stays, with its input, when the right to edit is lost while it is open.
  const [editable, setEditable] = useState(canModify)
  if (canModify && !editable) setEditable(true)
  const lost: Lost = serverLost ?? (editable && !canModify ? 'forbidden' : null)

  const [attempted, setAttempted] = useState(false)
  const [jump, setJump] = useState(0)
  const [confirmDelete, setConfirmDelete] = useState(false)

  const updateServer = useUpdateMCPServer({ networkMode: 'always' })
  const deleteServer = useDeleteMCPServer({ networkMode: 'always' })
  const discover = useDiscoverMCPServerOAuth()
  const actions = useServerActions()
  const codeModeState = useCodeModeState()
  const codeModeOff = codeModeState === 'off'
  const { data: healthData } = useMCPServerHealth()
  const health = healthData?.find((h) => h.server_id === server.id)
  const queryClient = useQueryClient()
  const { toast } = useToast()
  const navigate = useNavigate()

  // Covers the request and the read that follows it. The ref also stops a
  // double click that arrives before the button is disabled.
  const [saving, setSaving] = useState(false)
  const savingRef = useRef(false)
  const changes = editable ? changeCount(values, base) : 0
  const dirty = editable && Object.keys(buildPatch(values, base)).length > 0
  const guard = useUnsavedChanges(dirty, saving)
  const connecting =
    useIsMutating({ mutationKey: MCP_CONNECTION_MUTATION_KEY, predicate: (m) => m.state.variables === server.id }) > 0

  const errors: ServerErrors = attempted ? validateEdit(values, base) : {}
  // Nothing is edited while a sign-in starts, which leaves the page.
  const disabled = saving || lost !== null || connecting
  const focusSecret = useFocusSecret()
  const secretNote = values.authType === 'none' ? undefined : draft.secretNote
  if (lost && confirmDelete) setConfirmDelete(false)

  const set: SetServerValue = (field, value) => {
    const secret = field === 'authToken' || field === 'clientSecret'
    setDraft((d) => ({
      ...d,
      values: withValue(d.values, field, value),
      secretNote: secret ? undefined : d.secretNote,
    }))
  }

  function dropMovedSecret() {
    const checked = checkSecrets(values)
    setDraft((d) => ({
      ...d,
      values: checked.values,
      secretNote: checked.dropped ? { text: URL_NOTE, stop: true } : d.secretNote,
    }))
  }

  async function save() {
    let updated: MCPServerResponse
    try {
      updated = await updateServer.mutateAsync({
        serverId: base.id,
        params: buildPatch(values, base),
        timeoutMs: values.authType === 'oauth_user' ? OAUTH_LONG_TIMEOUT_MS : undefined,
      })
    } catch (err) {
      toast({ variant: 'error', message: err instanceof Error ? err.message : 'Failed to update MCP server' })
      // The refusal may mean the server or the caller's role has changed.
      void queryClient.invalidateQueries({ queryKey: ['me'] })
      void reload()
      return
    }
    // Form and cache take the same state: a fresh read, or else the response.
    const { fresh, lost: gone, fromList } = await reload()
    const saved = fresh ?? updated
    // Writing to the cache clears the query's error, which must stay when the
    // server is deleted or out of reach.
    if (!fresh && !gone && !fromList) queryClient.setQueryData(mcpServerQueryKey(updated.id), updated)
    setDraft((d) => ({ seen: d.seen, base: saved, values: valuesFromServer(saved) }))
    setAttempted(false)
    guard.saved()
    toast({ variant: 'success', message: 'MCP server updated' })
  }

  async function handleSave() {
    // Nothing is sent the first time after a secret was removed: the user has to see that.
    const checked = checkSecrets(values)
    const text = checked.dropped ? URL_NOTE : secretNote?.stop ? secretNote.text : undefined
    if (text) {
      setDraft((d) => ({ ...d, values: checked.values, secretNote: { text, stop: false } }))
      focusSecret()
      return
    }
    setAttempted(true)
    if (Object.keys(validateEdit(values, base)).length > 0) {
      setJump((n) => n + 1)
      return
    }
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

  function handleDiscard() {
    setDraft((d) => ({ ...d, values: valuesFromServer(d.base), secretNote: undefined }))
    setAttempted(false)
  }

  function handleDelete() {
    deleteServer.mutate(base.id, {
      onSuccess: () => {
        toast({ variant: 'success', message: 'MCP server deleted' })
        guard.saved()
        navigate('/mcp-servers')
      },
      onError: (err) => {
        toast({ variant: 'error', message: err instanceof Error ? err.message : 'Failed to delete MCP server' })
        setConfirmDelete(false)
      },
    })
  }

  const reset =
    server.auth_type === 'oauth_user' && server.oauth_client_mode === 'manual'
      ? {
          run: () =>
            discover.mutate(
              { serverId: server.id, resetClient: true },
              {
                onSuccess: () => {
                  toast({ variant: 'success', message: 'Automatic client registration enabled' })
                },
                onError: (err) => {
                  toast({ variant: 'error', message: describeOAuthApiError(err, 'Failed to reset the client') })
                },
              },
            ),
          pending: discover.isPending,
          disabled: dirty,
        }
      : undefined

  const oauthUser = server.auth_type === 'oauth_user'
  const sections = [
    { id: 'general', label: editable ? 'General' : 'Details' },
    ...(editable ? [{ id: 'authentication', label: 'Authentication' }] : []),
    ...(oauthUser ? [{ id: 'sign-in', label: 'Sign-in' }] : []),
    { id: 'tools', label: 'Tools' },
    { id: 'client-config', label: 'Client config' },
  ]

  return (
    <SectionedPage
      back={{ to: '/mcp-servers', label: 'MCP Servers' }}
      navLabel="Server sections"
      sections={sections}
      errors={errorCounts(errors)}
      jump={jump}
      header={
        <>
          <PageHeader
            title={server.name}
            actions={
              <>
                <Toggle
                  aria-label={`Toggle ${server.name} active`}
                  checked={server.is_active}
                  disabled={!canModify || lost !== null || actions.togglePending(server.id)}
                  size="sm"
                  onChange={(activate) => actions.setActive(server, activate)}
                />
                <span className="text-sm text-text-secondary">{server.is_active ? 'Active' : 'Inactive'}</span>
                <span className="inline-flex items-center gap-2" title={codeModeOff ? CODE_MODE_OFF_MESSAGE : undefined}>
                  <Toggle
                    aria-label={`Toggle ${server.name} Code Mode`}
                    checked={server.code_mode_enabled}
                    disabled={
                      !canManage || codeModeState !== 'on' || lost !== null || actions.codeModePending(server.id)
                    }
                    size="sm"
                    onChange={(enabled) => actions.setCodeMode(server, enabled)}
                  />
                  <span className="text-sm text-text-secondary">Code Mode</span>
                </span>
                {canManage && (
                  <Button
                    variant="secondary"
                    size="sm"
                    onClick={() => actions.test(server)}
                    disabled={actions.testPending(server.id) || lost !== null}
                  >
                    Test connection
                  </Button>
                )}
                {canModify && (
                  <Button variant="destructive" size="sm" onClick={() => setConfirmDelete(true)} disabled={lost !== null}>
                    Delete
                  </Button>
                )}
              </>
            }
          />
          <div className="-mt-3 mb-5 flex flex-wrap items-center gap-2">
            <Badge variant="muted">{server.alias}</Badge>
            <Badge variant={scopeBadgeVariant(server.scope)}>{scopeLabel(server.scope)}</Badge>
            <Badge variant={sourceBadgeVariant(server.source)}>{sourceLabel(server.source)}</Badge>
            <Badge variant={authBadgeVariant(server.auth_type)}>{authLabel(server.auth_type)}</Badge>
            <HealthIndicator health={health} />
          </div>
          {codeModeOff && <p className="mb-4 text-sm text-text-secondary">{CODE_MODE_OFF_MESSAGE}</p>}
          {lost && (
            <Banner
              className="mb-4"
              variant="error"
              title={
                lost === 'deleted'
                  ? 'This server no longer exists or is no longer visible to you. Nothing can be saved.'
                  : 'You no longer have permission to manage this server.'
              }
            />
          )}
          {!isStoredThroughApi(server) && (
            <Banner
              className="mb-4"
              variant="info"
              title={
                server.source === 'yaml'
                  ? 'This server comes from the configuration file and cannot be edited here.'
                  : 'This server is built into VoidLLM and cannot be edited here.'
              }
            />
          )}
          {health?.status === 'unhealthy' && health.last_error && (
            <div className="mb-4 flex items-start gap-2.5 px-3.5 py-2.5 rounded-lg bg-error/10 border border-error/20">
              <span className="w-2 h-2 rounded-full bg-error shrink-0 mt-1" aria-hidden="true" />
              <div className="min-w-0">
                <p className="text-xs font-medium text-error">Last error</p>
                <p className="text-xs text-error/80 mt-0.5 break-words">{health.last_error}</p>
              </div>
            </div>
          )}
        </>
      }
      footer={
        <>
          {dirty && (
            <SaveBar>
              <Button
                onClick={() => void handleSave()}
                loading={saving}
                disabled={lost !== null || discover.isPending || connecting}
              >
                Save Changes
              </Button>
              <Button variant="secondary" onClick={handleDiscard} disabled={saving}>
                Discard
              </Button>
              <span className="text-sm text-text-tertiary">Unsaved changes ({changes})</span>
            </SaveBar>
          )}
          <ConfirmDialog
            open={confirmDelete}
            onClose={() => setConfirmDelete(false)}
            onConfirm={handleDelete}
            title="Delete MCP Server"
            description="This MCP server will be permanently removed. Any integrations using this server will stop working."
            confirmLabel="Delete"
            loading={deleteServer.isPending}
          />
          <UnsavedChangesGuard guard={guard} />
        </>
      }
    >
      {editable ? (
        <>
          <Anchor id="general" title="General">
            <GeneralFields
              values={values}
              set={set}
              errors={errors}
              disabled={disabled}
              onDestinationBlur={dropMovedSecret}
            />
          </Anchor>
          <Anchor id="authentication" title="Authentication">
            {secretNote && (
              <p role="status" className="text-xs text-warning">
                {secretNote.text}
              </p>
            )}
            <AuthFields
              values={values}
              set={set}
              errors={errors}
              disabled={disabled}
              server={base}
              reset={reset}
              onDestinationBlur={dropMovedSecret}
              secretDropped={!!secretNote}
              onAuthTypeChange={(authType) =>
                setDraft((d) => ({
                  ...d,
                  values: withAuthType(d.values, authType, false),
                  secretNote: authType === 'none' ? undefined : d.secretNote,
                }))
              }
            />
          </Anchor>
        </>
      ) : (
        <Anchor id="general" title="Details">
          <dl className="space-y-3">
            <Detail label="Alias">{server.alias}</Detail>
            <Detail label="URL">{server.url}</Detail>
            <Detail label="Auth">{authLabel(server.auth_type)}</Detail>
          </dl>
        </Anchor>
      )}
      {oauthUser && (
        <Anchor id="sign-in" title="Sign-in">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-sm text-text-secondary">Your account</span>
            <OAuthUserRowStatus server={server} disabled={dirty || saving || lost !== null} />
            {(dirty || saving) && (
              <span className="text-xs text-text-tertiary">Save or discard your changes first.</span>
            )}
          </div>
          <OAuthUserDetails server={server} canModify={canManage && lost === null} />
        </Anchor>
      )}
      <Anchor id="tools">
        <ServerTools
          server={server}
          canModify={canManage && lost === null}
          // Refreshing needs read access, which only system admins have on a global server.
          canRefresh={server.scope !== 'global' || isSystemAdmin}
          disabled={lost !== null}
        />
      </Anchor>
      <Anchor id="client-config">
        <ClientConfig server={server} />
      </Anchor>
    </SectionedPage>
  )
}

/**
 * The server is read by its id. The list is the fallback for those the id
 * endpoint refuses although they see the server there, such as a global server
 * to anyone but a system admin.
 */
function ServerLoader({ serverId }: { serverId: string }) {
  const detail = useMCPServer(serverId)
  const list = useVisibleMCPServers()
  const { me, meError, refetchMe } = useMCPServerRights()
  const status = detail.error instanceof ApiError ? detail.error.status : undefined
  // Another endpoint under /mcp-servers, such as /mcp-servers/health, is not a
  // server, and another user's personal server is answered without its scope.
  const read = detail.data?.id === serverId && detail.data.scope !== undefined ? detail.data : undefined
  const [kept, setKept] = useState<{ server: MCPServerResponse; fromList: boolean }>()
  // A refetch of a refused read forgets the refusal until it is answered, so a
  // server once taken from the list keeps coming from there.
  const listed =
    !read && (status === 403 || kept?.fromList) ? list.servers?.find((s) => s.id === serverId) : undefined
  const current = read ?? listed
  if (current && current !== kept?.server) setKept({ server: current, fromList: !read })
  const server = current ?? kept?.server

  const refetch = () => {
    void detail.refetch()
    void list.refetch()
  }

  const reload = async (): Promise<Reload> => {
    const result = await detail.refetch()
    if (!result.isError) return { fresh: result.data, lost: null }
    const failed = result.error instanceof ApiError ? result.error.status : undefined
    // A server taken from the list is refused by id; that says nothing about it.
    if (failed === 403 && !read) return { lost: null, fromList: true }
    return { lost: failed === 404 ? 'deleted' : failed === 403 ? 'forbidden' : null }
  }

  if (server && me) {
    let lost: Lost = null
    if (read) {
      if (status === 404) lost = 'deleted'
      else if (status === 403) lost = 'forbidden'
    } else if (!listed || status === 404) {
      lost = kept?.fromList || status === 404 ? 'deleted' : 'forbidden'
    }
    return <ServerEditor server={server} lost={lost} reload={reload} />
  }

  const listPending = status === 403 && (list.isLoading || (!listed && list.isFetching))
  if (me && status === 403 && !listPending && !list.isError) {
    return <Unavailable title="MCP Server" message="You do not have permission to view this server." />
  }
  if (me && status === 404) {
    return <Unavailable title="MCP Server" message="MCP server not found. It may have been deleted." />
  }
  if (me && detail.data && !read && !detail.isFetching) {
    return (
      <Unavailable
        title="MCP Server"
        message={
          detail.data.id === serverId
            ? 'You do not have permission to view this server.'
            : 'MCP server not found. It may have been deleted.'
        }
      />
    )
  }
  const failed = meError || (detail.isError && !listPending)
  return (
    <>
      <PageHeader title="MCP Server" />
      {failed ? (
        <LoadError
          message="Failed to load the MCP server."
          onRetry={() => {
            void refetchMe()
            refetch()
          }}
        />
      ) : (
        <div aria-label="Loading" className="h-48 animate-pulse rounded-xl bg-bg-tertiary" />
      )}
    </>
  )
}

export default function MCPServerPage() {
  const { serverId = '' } = useParams<{ serverId: string }>()
  return <ServerLoader key={serverId} serverId={serverId} />
}
