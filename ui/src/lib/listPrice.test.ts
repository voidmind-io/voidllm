import { describe, it, expect } from 'vitest'
import { applyListPrice, describePrices, listPriceParams } from './listPrice'

describe('listPrice', () => {
  it('applies an explicit 0 output price and leaves absent prices alone', () => {
    const list = { input_price_per_1m: 1, output_price_per_1m: 0, cached_input_price_per_1m: null, cache_write_price_per_1m: null }
    expect(listPriceParams(list)).toEqual({ input_price_per_1m: 1, output_price_per_1m: 0 })
    const merged = applyListPrice({ input: '', output: '5', cachedInput: '0.3', cacheWrite: '2' }, list)
    expect(merged).toEqual({ input: '1', output: '0', cachedInput: '0.3', cacheWrite: '2' })
  })

  it('leaves the output alone when it is absent', () => {
    const list = { input_price_per_1m: 1, output_price_per_1m: null }
    expect(listPriceParams(list)).toEqual({ input_price_per_1m: 1 })
  })

  it('shows n/a for an absent output price', () => {
    expect(describePrices({ input_price_per_1m: 1, output_price_per_1m: null })).toBe('in $1 · out n/a')
  })

  it('rounds prices to 6 decimals', () => {
    const list = { input_price_per_1m: 2.30864197, output_price_per_1m: 9.23456789 }
    expect(listPriceParams(list)).toEqual({ input_price_per_1m: 2.308642, output_price_per_1m: 9.234568 })
  })
})
