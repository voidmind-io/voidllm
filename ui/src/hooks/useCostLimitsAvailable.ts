import { useLicense } from './useLicense'

/** Whether cost budgets are available. Treats a loading license as available to avoid flicker. */
export function useCostLimitsAvailable(): boolean {
  const { data: license } = useLicense()
  if (!license || !Array.isArray(license.features)) return true
  return license.features.includes('cost_reports')
}
