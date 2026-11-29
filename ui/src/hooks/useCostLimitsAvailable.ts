import { useLicense } from './useLicense'

/**
 * Whether cost budgets are available. A loading, failed or malformed license is
 * treated as locked so the fields never flicker unlocked.
 */
export function useCostLimitsAvailable(): boolean {
  const { data: license } = useLicense()
  if (!license || !Array.isArray(license.features)) return false
  return license.features.includes('cost_reports')
}
