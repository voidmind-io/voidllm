import { useState, useMemo } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import apiClient from '../api/client'
import { ModelAllowlistRows } from '../components/features/ModelAllowlistRows'
import { ModelsLoadError } from '../components/features/ModelsLoadError'
import { LoadError } from '../components/features/privacy/LoadError'
import { useMe } from '../hooks/useMe'
import { useOrgModelOptions } from '../hooks/useModelOptions'
import { Button } from '../components/ui/Button'
import { ConfirmDialog } from '../components/ui/Dialog'
import { StatCard } from '../components/ui/StatCard'
import { useToast } from '../hooks/useToast'

// ---------------------------------------------------------------------------
// Hooks
// ---------------------------------------------------------------------------

function useOrgModelAccess(orgId: string) {
  return useQuery({
    queryKey: ['model-access', orgId],
    queryFn: ({ signal }) => apiClient<{ models: string[] }>(`/orgs/${orgId}/model-access`, { signal }),
    enabled: !!orgId,
  })
}

// The organization travels with the variables: a save that was paused offline runs
// with the newest options of the hook, which may show another one by then.
function useSetOrgModelAccess() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: ({ orgId, models }: { orgId: string; models: string[] }) =>
      apiClient<{ models: string[] }>(`/orgs/${orgId}/model-access`, {
        method: 'PUT',
        body: JSON.stringify({ models }),
      }),
    onSuccess: (saved, { orgId }) => {
      // Shown also when the refresh fails: the next save starts from this list.
      queryClient.setQueryData(['model-access', orgId], saved)
      queryClient.invalidateQueries({ queryKey: ['model-access', orgId] })
      // The team lists offer only what the organization allows.
      queryClient.invalidateQueries({ queryKey: ['model-options', 'org', orgId] })
      queryClient.invalidateQueries({ queryKey: ['model-options', 'team', orgId] })
      // The key editor offers what the caller can use.
      queryClient.invalidateQueries({ queryKey: ['available-models'] })
    },
  })
}

// ---------------------------------------------------------------------------
// ModelsAccessTab
// ---------------------------------------------------------------------------

export default function ModelsAccessTab() {
  const { data: me } = useMe()
  const orgId = me?.org_id ?? ''

  const { data: options, isError: optionsFailed, error: optionsError, refetch: refetchOptions } = useOrgModelOptions(orgId)
  const { data: access, isError: accessFailedNow, refetch: refetchAccess } = useOrgModelAccess(orgId)
  const setAccess = useSetOrgModelAccess()
  const { toast } = useToast()

  // null means "no unsaved edits — derive from server data".
  // Once the user makes a change this is populated with a copy of the server
  // set and subsequent toggles update it. On save success it resets to null.
  // The edits belong to one allowlist and are never shown for another.
  const scope = orgId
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
    setAccess.mutate({ orgId, models: Array.from(pendingModels) }, {
      onSuccess: () => {
        toast({ variant: 'success', message: 'Access control updated' })
        // Reset to null so UI re-derives from the freshly invalidated query
        // An edit accepted before the checkboxes were disabled was not sent: it stays.
        setPending((prev) => (prev === sent ? null : prev))
      },
      onError: (err) => {
        toast({
          variant: 'error',
          message: err instanceof Error ? err.message : 'Failed to update access control',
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
    <div className="space-y-6">
      {/* Stat cards */}
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <StatCard
          label="Allowed Models"
          value={accessFailed || isLoading ? '-' : allowedValue}
          iconColor="purple"
          icon={<svg className="w-4 h-4" fill="none" stroke="currentColor" strokeWidth={1.75} viewBox="0 0 24 24"><path strokeLinecap="round" strokeLinejoin="round" d="M6.429 9.75 2.25 12l4.179 2.25m0-4.5 5.571 3 5.571-3m-11.142 0L2.25 7.5 12 2.25l9.75 5.25-4.179 2.25m0 0L21.75 12l-4.179 2.25m0 0L12 16.5l-5.571-2.25m11.142 0L21.75 16.5 12 21.75 2.25 16.5l4.179-2.25" /></svg>}
        />
        <StatCard
          label="Available Models"
          value={isLoading || listFailed ? '-' : allModels.length}
          iconColor="blue"
          icon={<svg className="w-4 h-4" fill="none" stroke="currentColor" strokeWidth={1.75} viewBox="0 0 24 24"><path strokeLinecap="round" strokeLinejoin="round" d="M3.75 6A2.25 2.25 0 0 1 6 3.75h2.25A2.25 2.25 0 0 1 10.5 6v2.25a2.25 2.25 0 0 1-2.25 2.25H6a2.25 2.25 0 0 1-2.25-2.25V6ZM3.75 15.75A2.25 2.25 0 0 1 6 13.5h2.25a2.25 2.25 0 0 1 2.25 2.25V18a2.25 2.25 0 0 1-2.25 2.25H6A2.25 2.25 0 0 1 3.75 18v-2.25ZM13.5 6a2.25 2.25 0 0 1 2.25-2.25H18A2.25 2.25 0 0 1 20.25 6v2.25A2.25 2.25 0 0 1 18 10.5h-2.25a2.25 2.25 0 0 1-2.25-2.25V6ZM13.5 15.75a2.25 2.25 0 0 1 2.25-2.25H18a2.25 2.25 0 0 1 2.25 2.25V18A2.25 2.25 0 0 1 18 20.25h-2.25a2.25 2.25 0 0 1-2.25-2.25v-2.25Z" /></svg>}
        />
      </div>

      {/* Section header */}
      <div>
        <h3 className="text-[10px] font-medium tracking-widest uppercase text-text-tertiary mb-1">Model Allowlist</h3>
        <p className="text-sm text-text-secondary">
          Select which models this organization can access. An empty list means all models are available.
        </p>
      </div>

      {/* Info box when no restrictions */}
      {selectedModels.size === 0 && !isLoading && !accessFailed && (
        <div className="rounded-xl border border-accent/20 bg-accent/5 px-4 py-3">
          <p className="text-sm text-accent">
            {serverSet.size === 0
              ? 'All models are accessible. No restrictions applied.'
              : 'After saving, all models will be accessible, with no restrictions.'}
          </p>
        </div>
      )}

      {/* Model checklist */}
      <div className="rounded-xl border border-border bg-bg-secondary divide-y divide-border/50">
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
              <div className="py-12 text-center">
                <svg className="w-8 h-8 text-text-tertiary mx-auto mb-3" fill="none" stroke="currentColor" strokeWidth={1.5} viewBox="0 0 24 24"><path strokeLinecap="round" strokeLinejoin="round" d="M6.429 9.75 2.25 12l4.179 2.25m0-4.5 5.571 3 5.571-3m-11.142 0L2.25 7.5 12 2.25l9.75 5.25-4.179 2.25m0 0L21.75 12l-4.179 2.25m0 0L12 16.5l-5.571-2.25m11.142 0L21.75 16.5 12 21.75 2.25 16.5l4.179-2.25" /></svg>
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
                disabled={setAccess.isPending}
                className="first:rounded-t-xl last:rounded-b-xl"
              />
            )}
      </div>

      <div className="flex justify-end">
        <Button
          onClick={handleSave}
          loading={setAccess.isPending}
          disabled={!isDirty || !orgId}
        >
          Save Changes
        </Button>
      </div>

      <ConfirmDialog
        open={confirmScope === scope}
        onClose={() => setConfirmScope(null)}
        onConfirm={save}
        title="Allow all models?"
        description="The list is empty, so this organization can use every model, including models added later."
        confirmLabel="Allow all"
      />
    </div>
  )
}
