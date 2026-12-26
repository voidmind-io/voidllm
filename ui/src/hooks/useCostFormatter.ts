import { useCallback } from 'react'
import { useMe } from './useMe'
import { formatCost } from '../lib/utils'

/**
 * Returns a formatter for costs in the instance currency. Until /me has told the
 * currency it yields a placeholder, so no amount is ever shown in a wrong one.
 */
export function useCostFormatter(): (amount: number) => string {
  const { data: me } = useMe()
  const currency = me === undefined ? undefined : me.currency || 'USD'
  return useCallback(
    (amount: number) => (currency === undefined ? '...' : formatCost(amount, currency)),
    [currency],
  )
}
