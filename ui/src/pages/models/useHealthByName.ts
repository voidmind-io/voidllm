import { useMemo } from 'react'
import { useModelHealth, type ModelHealthInfo } from '../../hooks/useModelHealth'

/** Health entries by model or "model/deployment" name. */
export function useHealthByName(): Map<string, ModelHealthInfo> {
  const { data } = useModelHealth()
  return useMemo(() => {
    const map = new Map<string, ModelHealthInfo>()
    for (const h of data?.models ?? []) {
      map.set(h.name, h)
    }
    return map
  }, [data])
}
