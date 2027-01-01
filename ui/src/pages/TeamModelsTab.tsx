import { useState, useMemo } from 'react'
import { useParams } from 'react-router-dom'
import { ModelAllowlistRows } from '../components/features/ModelAllowlistRows'
import { ModelsLoadError } from '../components/features/ModelsLoadError'
import { LoadError } from '../components/features/privacy/LoadError'
import { useMe } from '../hooks/useMe'
import { isTeamAdminOf } from '../lib/roles'
import { useTeamModelOptions } from '../hooks/useModelOptions'
import { useTeamModelAccess, useSetTeamModelAccess } from '../hooks/useTeamModelAccess'
import { Button } from '../components/ui/Button'
import { ConfirmDialog } from '../components/ui/Dialog'
import { StatCard } from '../components/ui/StatCard'
import { useToast } from '../hooks/useToast'

export default function TeamModelsTab() {
  const { teamId = '' } = useParams<{ teamId: string }>()
  const { data: me } = useMe()
  const orgId = me?.org_id ?? ''
  const canEdit = isTeamAdminOf(me, teamId)

  const { data: options, isError: optionsFailed, error: optionsError, refetch: refetchOptions } = useTeamModelOptions(orgId, teamId)
  const { data: access, isError: accessFailedNow, refetch: refetchAccess } = useTeamModelAccess(orgId, teamId)
  const setAccess = useSetTeamModelAccess()
  const { toast } = useToast()

  // null means "no unsaved edits — derive from server data".
  // Once the user makes a change this is populated with a copy of the server
  // set and subsequent toggles update it. On save success it resets to null.
  // The edits belong to one allowlist and are never shown for another.
  const scope = `${orgId}/${teamId}`
  const [pending, setPending] = useState<{ scope: string; models: Set<string> } | null>(null)
  const pendingModels = pending?.scope === scope ? pending.models : null

  // The allowlist whose emptying waits for a confirmation.
  const [confirmScope, setConfirmScope] = useState<string | null>(null)
  if (confirmScope !== null && confirmScope !== scope) setConfirmScope(null)

  // The displayed selection: pending edits take priority over server data.
  const serverSet = useMemo(() => new Set(access?.models ?? []), [access?.models])
  const selectedModels = pendingModels ?? serverSet
  const isDirty = pendingModels !== null

  function toggleModel(name: string) {
    setPending((prev) => {
      // First toggle: copy server baseline into local state
      const next = new Set(prev?.scope === scope ? prev.models : access?.models)
      if (next.has(name)) {
        next.delete(name)
      } else {
        next.add(name)
      }
      return { scope, models: next }
    })
  }

  function handleSave() {
    if (!pendingModels) return
    // An empty list lifts the restriction, which unchecking alone does not say.
    if (pendingModels.size === 0 && serverSet.size > 0) {
      setConfirmScope(scope)
      return
    }
    save()
  }

  function save() {
    setConfirmScope(null)
    if (!pendingModels) return
    const sent = pending
    setAccess.mutate({ orgId, teamId, models: Array.from(pendingModels) }, {
      onSuccess: () => {
        toast({ variant: 'success', message: 'Team model access updated' })
        // An edit accepted before the checkboxes were disabled was not sent: it stays.
        setPending((prev) => (prev === sent ? null : prev))
      },
      onError: (err) => {
        toast({
          variant: 'error',
          message: err instanceof Error ? err.message : 'Failed to update model access',
        })
      },
    })
  }

  // Until the stored list was read, nothing is said about it and nothing can be
  // selected: a save would replace restrictions nobody has seen.
  const accessFailed = accessFailedNow && !access
  const listFailed = optionsFailed && !options
  const isLoading = (!options && !listFailed) || (!access && !accessFailed)
  const allModels = options?.models ?? []
  // Every checked name counts: a pattern that is no longer offered can still grant models.
  const allowedValue = selectedModels.size === 0 ? 'All' : selectedModels.size
  const hasRows = allModels.length > 0 || serverSet.size > 0 || selectedModels.size > 0

  return (
    <div className="space-y-4">
      {/* Stat cards */}
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4 mb-6">
        <StatCard
          label="Allowed Models"
          value={accessFailed || isLoading ? '-' : allowedValue}
          iconColor="purple"
          icon={
            <svg
              className="w-4 h-4"
              fill="none"
              stroke="currentColor"
              strokeWidth={1.75}
              viewBox="0 0 24 24"
              aria-hidden="true"
            >
              <path
                strokeLinecap="round"
                strokeLinejoin="round"
                d="M6.429 9.75 2.25 12l4.179 2.25m0-4.5 5.571 3 5.571-3m-11.142 0L2.25 7.5 12 2.25l9.75 5.25-4.179 2.25m0 0L21.75 12l-4.179 2.25m0 0 4.179 2.25L12 21.75 2.25 16.5l4.179-2.25m11.142 0-5.571 3-5.571-3"
              />
            </svg>
          }
        />
        <StatCard
          label="Available Models"
          value={isLoading || listFailed ? '-' : allModels.length}
          iconColor="blue"
          icon={
            <svg
              className="w-4 h-4"
              fill="none"
              stroke="currentColor"
              strokeWidth={1.75}
              viewBox="0 0 24 24"
              aria-hidden="true"
            >
              <path
                strokeLinecap="round"
                strokeLinejoin="round"
                d="M3.75 6A2.25 2.25 0 0 1 6 3.75h2.25A2.25 2.25 0 0 1 10.5 6v2.25a2.25 2.25 0 0 1-2.25 2.25H6a2.25 2.25 0 0 1-2.25-2.25V6ZM3.75 15.75A2.25 2.25 0 0 1 6 13.5h2.25a2.25 2.25 0 0 1 2.25 2.25V18a2.25 2.25 0 0 1-2.25 2.25H6A2.25 2.25 0 0 1 3.75 18v-2.25ZM13.5 6a2.25 2.25 0 0 1 2.25-2.25H18A2.25 2.25 0 0 1 20.25 6v2.25A2.25 2.25 0 0 1 18 10.5h-2.25a2.25 2.25 0 0 1-2.25-2.25V6ZM13.5 15.75a2.25 2.25 0 0 1 2.25-2.25H18a2.25 2.25 0 0 1 2.25 2.25V18A2.25 2.25 0 0 1 18 20.25h-2.25A2.25 2.25 0 0 1 13.5 18v-2.25Z"
              />
            </svg>
          }
        />
      </div>

      {/* Section header */}
      <p className="text-[10px] font-medium tracking-widest uppercase text-text-tertiary">
        Model Allowlist
      </p>

      <p className="text-sm text-text-secondary">
        Model access for this team. An empty allowlist means all org-accessible models are available.
      </p>

      {selectedModels.size === 0 && !isLoading && !accessFailed && (
        <div className="rounded-lg border border-border bg-bg-secondary px-4 py-3">
          <p className="text-sm text-text-tertiary">
            {serverSet.size === 0
              ? 'All org-accessible models are available (no team restrictions).'
              : 'After saving, all org-accessible models will be available (no team restrictions).'}
          </p>
        </div>
      )}

      <div className="rounded-lg border border-border bg-bg-secondary divide-y divide-border">
        {isLoading
          ? Array.from({ length: 4 }).map((_, i) => (
              <div key={i} className="flex items-center gap-3 py-3 px-4">
                <div className="h-4 w-4 rounded bg-bg-tertiary animate-pulse shrink-0" />
                <div className="h-4 w-40 rounded bg-bg-tertiary animate-pulse" />
              </div>
            ))
          : accessFailed
            ? <LoadError message="Failed to load the model access." onRetry={() => void refetchAccess()} />
            : listFailed
            ? <ModelsLoadError
                error={optionsError}
                forbiddenMessage="You are not allowed to read the list of models."
                onRetry={() => void refetchOptions()}
              />
            : !hasRows
            ? (
              <div className="py-12 flex flex-col items-center justify-center gap-3">
                <div className="w-10 h-10 rounded-full bg-bg-tertiary flex items-center justify-center">
                  <svg
                    className="w-5 h-5 text-text-tertiary"
                    fill="none"
                    stroke="currentColor"
                    strokeWidth={1.5}
                    viewBox="0 0 24 24"
                    aria-hidden="true"
                  >
                    <path
                      strokeLinecap="round"
                      strokeLinejoin="round"
                      d="M6.429 9.75 2.25 12l4.179 2.25m0-4.5 5.571 3 5.571-3m-11.142 0L2.25 7.5 12 2.25l9.75 5.25-4.179 2.25m0 0L21.75 12l-4.179 2.25m0 0 4.179 2.25L12 21.75 2.25 16.5l4.179-2.25m11.142 0-5.571 3-5.571-3"
                    />
                  </svg>
                </div>
                <p className="text-sm text-text-tertiary">No models configured.</p>
              </div>
            )
            : (
              <ModelAllowlistRows
                options={allModels}
                stored={serverSet}
                selected={selectedModels}
                onToggle={toggleModel}
                // A change made during the save would be dropped when it succeeds.
                disabled={!canEdit || setAccess.isPending}
                className="first:rounded-t-lg last:rounded-b-lg"
              />
            )}
      </div>

      <div className="flex justify-end">
        <Button
          onClick={handleSave}
          loading={setAccess.isPending}
          disabled={!canEdit || !isDirty || !orgId || !teamId}
        >
          Save Changes
        </Button>
      </div>

      <ConfirmDialog
        open={confirmScope === scope}
        onClose={() => setConfirmScope(null)}
        onConfirm={save}
        title="Allow all models?"
        description="The list is empty, so this team can use every model its organization allows, including models added later."
        confirmLabel="Allow all"
      />
    </div>
  )
}
