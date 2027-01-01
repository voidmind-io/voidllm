import type { ModelResponse } from '../../hooks/useModels'

export const IN_CONFIG_FILE_REASON =
  'This model is in voidllm.yaml. Switch it off here, or remove it from the file and restart.'

/**
 * Why the model cannot be deleted here, or null when it can. A model from the
 * file that is still listed there would be created again at the next start. A
 * server that does not say (during an upgrade) counts as listing it.
 */
export function deleteBlockedReason(model: Pick<ModelResponse, 'source' | 'in_config_file'>): string | null {
  if (model.source === 'api' || model.in_config_file === false) return null
  return IN_CONFIG_FILE_REASON
}
