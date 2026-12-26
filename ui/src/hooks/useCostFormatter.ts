import { formatCost } from '../lib/utils'

/** Returns the formatter for costs, which are always in US dollars. */
export function useCostFormatter(): (amount: number) => string {
  return formatCost
}
