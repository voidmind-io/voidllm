import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ApiError } from '../../api/client'
import { apiKeyQueryKey, useKeyModelAccess, useSetKeyModelAccess } from '../../hooks/useAPIKeys'
import { useToast } from '../../hooks/useToast'
import { sameModels } from '../../lib/utils'

interface Edit {
  /** The stored list the edit started from. */
  from: string[]
  selected: string[]
}

/**
 * The model allowlist of a key and the unsaved selection. A selection made
 * against a list that has changed meanwhile is dropped and the user told, so
 * that nobody overwrites a change they have not seen.
 */
export function useModelAccessEdit(orgId: string, keyId: string, enabled: boolean, saving: boolean) {
  const query = useKeyModelAccess(orgId, keyId, enabled)
  const setAccess = useSetKeyModelAccess(orgId)
  const queryClient = useQueryClient()
  const { toast } = useToast()
  const stored = query.data?.models
  const [edit, setEdit] = useState<Edit | null>(null)
  const [changedElsewhere, setChangedElsewhere] = useState(false)
  if (edit && !saving && stored && !sameModels(stored, edit.from)) {
    setEdit(null)
    setChangedElsewhere(true)
  }

  function change(selected: string[]) {
    const from = edit?.from ?? stored
    if (!from) return
    setChangedElsewhere(false)
    setEdit(sameModels(selected, from) ? null : { from, selected })
  }

  function discard() {
    setEdit(null)
    setChangedElsewhere(false)
  }

  /** True once the selection is stored. */
  async function save(): Promise<boolean> {
    if (!edit) return false
    try {
      const result = await setAccess.mutateAsync({ keyId, from: edit.from, models: edit.selected })
      setEdit(null)
      setChangedElsewhere(result.changedElsewhere)
      if (result.changedElsewhere) return false
      toast({ variant: 'success', message: 'Model access saved' })
      return true
    } catch (err) {
      toast({
        variant: 'error',
        message: `Model access was not saved: ${err instanceof Error ? err.message : 'Unknown error'}`,
      })
      // The refusal may mean the key or the caller's role has changed.
      void queryClient.invalidateQueries({ queryKey: ['me'] })
      if (err instanceof ApiError && (err.status === 404 || err.status === 403)) {
        void queryClient.invalidateQueries({ queryKey: apiKeyQueryKey(orgId, keyId) })
      }
      return false
    }
  }

  return { query, stored, selected: edit?.selected ?? stored ?? [], dirty: edit !== null, changedElsewhere, change, discard, save }
}

export type ModelAccessEdit = ReturnType<typeof useModelAccessEdit>
