import { describe, it, expect } from 'vitest'
import { applyListPrice, convertPrice, describePrices, listPriceParams, parseRate } from './listPrice'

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

  it('accepts only rates above 0 up to 1,000,000', () => {
    expect(parseRate('0')).toBeNull()
    expect(parseRate('-1')).toBeNull()
    expect(parseRate('abc')).toBeNull()
    expect(parseRate('1000000')).toBe(1000000)
    expect(parseRate('1000001')).toBeNull()
    expect(parseRate('Infinity')).toBeNull()
    expect(parseRate('0.92')).toBe(0.92)
  })

  it('rounds converted prices to 6 decimals', () => {
    expect(convertPrice(2.5, 0.923456789)).toBe(2.308642)
  })
})
