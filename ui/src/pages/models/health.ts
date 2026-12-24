import type { ModelResponse } from '../../hooks/useModels'
import type { ModelHealthInfo } from '../../hooks/useModelHealth'

/**
 * Health of a model as one entry. A model with deployments is healthy or
 * unhealthy when all of them are, unknown when none was checked, and degraded
 * otherwise. Deployment entries are named "model/deployment".
 */
export function modelHealth(
  model: ModelResponse,
  healthByName: Map<string, ModelHealthInfo>,
): ModelHealthInfo | undefined {
  if (!model.deployments?.length) return healthByName.get(model.name)
  const depHealths = model.deployments
    .map((d) => healthByName.get(`${model.name}/${d.name}`))
    .filter((h): h is ModelHealthInfo => h != null)
  if (depHealths.length === 0) return undefined
  const allUnhealthy = depHealths.every((h) => h.status === 'unhealthy')
  const allHealthy = depHealths.every((h) => h.status === 'healthy')
  const allUnknown = depHealths.every((h) => h.status === 'unknown')
  const status = allUnknown ? 'unknown' : allUnhealthy ? 'unhealthy' : allHealthy ? 'healthy' : 'degraded'
  const avgLatency = Math.round(
    depHealths.reduce((sum, h) => sum + (h.latency_ms ?? 0), 0) / depHealths.length,
  )
  return {
    name: model.name,
    status,
    latency_ms: avgLatency,
    last_check: '',
    health_ok: null,
    models_ok: null,
    functional_ok: null,
  }
}
