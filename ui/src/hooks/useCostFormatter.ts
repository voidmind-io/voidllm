import { useCallback } from 'react'
import { useMe } from './useMe'
import { formatCost, formatCostAmount } from '../lib/utils'

/**
 * Returns a formatter for costs in the instance currency, which /me tells. While
 * the first answer is awaited it yields a placeholder, and once /me has failed
 * the bare amount, so that no amount is ever shown in a wrong currency.
 */
export function useCostFormatter(): (amount: number) => string {
  const { data: me, errorUpdateCount } = useMe()
  const currency = me === undefined ? undefined : me.currency || 'USD'
  // Not isError: a refetch after a failure is pending again, and the amounts would blink.
  const failed = errorUpdateCount > 0
  return useCallback(
    (amount: number) => {
      if (currency !== undefined) return formatCost(amount, currency)
      return failed ? formatCostAmount(amount) : '...'
    },
    [currency, failed],
  )
}
